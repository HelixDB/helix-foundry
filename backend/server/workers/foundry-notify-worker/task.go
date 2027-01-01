// Package foundrynotifyworker emails people about Foundry's work: the
// requester of an ontology's first draft, asked to load when ready, once
// it has ended (loaded, loaded up to the month's budget, current but its
// load failed, not drafted, or drafted for review); and, once, a person who
// watched the sample draft an ontology a day earlier and has brought no
// data of their own since, to try Foundry on theirs. Each tick it finds the
// emails due in the store (foundry_notifications), beside those the host
// queued about a workspace's trial (QueueFoundryPlanEmail), then claims and sends
// each one through the host's mail (ports.Mail). Then it sends the
// reminders due that people asked for on the landing page, from a phone,
// to try Foundry on a computer (foundry_reminders), on their own topic
// (ports.TopicFoundryReminder), scheduling each address's next one
// (package reminder) until its schedule ends. It runs as a task of the
// foundry-sync-worker role where the host sends mail, and in a standalone or
// team install with SMTP (local.mail), and serves no HTTP of its own.
//
// A self-hosted install (Host.Local) sends only the emails a person asked
// for (asked): a first draft's, and an agent's runs and pauses. Never the
// sample's follow-up nor a reminder, which an install has no list to leave,
// and it signs as Foundry, not as a person at Helix.
package foundrynotifyworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.uber.org/dig"

	"github.com/helixdb/helix-foundry/backend/automation"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/onboarding/reminder"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/workers/kit"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const Name = "foundry-notify-worker"

// sendWait bounds what one email takes: its reads, its recipient and its
// send.
const sendWait = time.Minute

// lease is how long a claim holds an email, well past sendWait and
// finishWait, so another replica never claims an email while it is being
// sent. Only a worker killed between sending an email and recording it
// leaves one to be claimed, and sent, again.
const lease = 5 * time.Minute

// finishWait is how long recording an email's end may take, even while the
// worker stops.
const finishWait = 10 * time.Second

// discoverBatch is the most generations one tick reads of each kind; any
// more are found on the next.
const discoverBatch = 200

// maxRetryBackoff caps the wait before an email is tried again.
const maxRetryBackoff = time.Hour

type Deps struct {
	dig.In

	Cfg    *config.Config
	Logger *slog.Logger
	Health endpoint.Health `optional:"true"`
	DB     store.Store     `optional:"true"`
	// Mail sends the emails; without it the worker doesn't start.
	Mail ports.Mail `optional:"true"`
	// Plans says where a workspace stands with its trial, which a trial's
	// emails tell of; nil where no plan is sold, and there are none.
	Plans ports.PlanReader `optional:"true"`
}

// outbox is foundry_notifications and foundry_reminders, and what the emails
// read.
type outbox interface {
	DiscoverFoundryOntologyReady(ctx context.Context, since time.Time, limit int, newID func() string) (int, error)
	DiscoverFoundryOntologyQuestions(ctx context.Context, since time.Time, limit int, newID func() string) (int, error)
	DiscoverFoundrySampleFollowUps(ctx context.Context, from, to time.Time, limit int, newID func() string) (int, error)
	ClaimFoundryNotification(ctx context.Context, token string, lease time.Duration) (*model.FoundryNotification, error)
	FinishFoundryNotification(ctx context.Context, id, token string, outcome model.FoundryNotificationOutcome) error
	WorkspaceDeleting(ctx context.Context, id string) (bool, error)
	GetFoundryOntology(ctx context.Context, workspaceID, id string) (*model.FoundryOntology, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
	GetFoundryGraphJobByClientToken(ctx context.Context, ontologyID, clientToken string) (*model.FoundryGraphJob, error)
	GetFoundryLoad(ctx context.Context, ontologyID, id string) (*model.FoundryLoad, error)
	GetFoundryAutomationNotice(ctx context.Context, n *model.FoundryNotification) (*model.FoundryAutomationNotice, error)
	ClaimFoundryReminder(ctx context.Context, token string, lease time.Duration) (*model.FoundryReminder, error)
	FinishFoundryReminder(ctx context.Context, id, token string, outcome model.FoundryReminderOutcome) error
}

// Task finds the emails due and sends them one at a time.
type Task struct {
	deps Deps
	cfg  config.NotifyConfig
	// reminders is foundry.reminders: its gaps schedule each address's next
	// reminder.
	reminders config.RemindersConfig
	// answerWait is foundry.ontology.answer_days: when a first draft's
	// questions take the agent's defaults, which its email says.
	answerWait time.Duration
	box        outbox
	mail       ports.Mail
	plans      ports.PlanReader
	// selfHosted is Host.Local: only the emails a person asked for go, and
	// they are signed by Foundry.
	selfHosted bool
	site       site
	now        func() time.Time
	worker     kit.Worker
}

// New is the worker on d's store and mail, which it needs both of, and
// foundry.notify, whose site_url its links need.
func New(d Deps) (*Task, error) {
	switch {
	case d.DB == nil:
		return nil, errors.New("foundry-notify-worker: db not configured")
	case d.Mail == nil:
		return nil, errors.New("foundry-notify-worker: the host sends no mail (ports.Mail)")
	}
	// Config.Validate checks foundry.reminders wherever Foundry runs.
	cfg := d.Cfg.Foundry.Notify
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("foundry-notify-worker: %w", err)
	}
	return &Task{deps: d, cfg: cfg, reminders: d.Cfg.Foundry.Reminders, answerWait: d.Cfg.Foundry.Ontology.AnswerWait(), box: d.DB, mail: d.Mail,
		plans: d.Plans, selfHosted: d.Cfg.Host.Local, site: site(cfg.SiteURL), now: time.Now}, nil
}

func (t *Task) Name() string { return Name }

// Start sends until Stop. It serves no HTTP of its own: the pod's health
// and metrics are the sync worker's listener's.
func (t *Task) Start(ctx context.Context) error {
	return t.worker.Run(ctx, Name, "", t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		kit.Tick(ctx, t.cfg.PollInterval, t.tick)
		return nil
	})
}

func (t *Task) Stop(ctx context.Context) error { return t.worker.Stop(ctx) }

// tick finds the emails due, then sends every one due until none is left,
// then every reminder due. A first draft's email is found while it ended
// within follow_up_window, and its questions' while they were asked within
// it; a sample run's follow-up once it ended
// follow_up_after ago, and no longer past the window. A self-hosted install
// finds no follow-up and sends no reminder.
func (t *Task) tick(ctx context.Context) {
	t.sendNotifications(ctx)
	if !t.selfHosted {
		t.sendReminders(ctx)
	}
}

// asked reports whether kind is an email a person asked for: a first
// draft's, which its requester asked to be told of; an agent's notify
// step's, which its owner put there; and an agent's pause, which its owner
// is told as its runs stop. A self-hosted install sends only these.
func asked(kind model.FoundryNotificationKind) bool {
	switch kind {
	case model.FoundryNotifyOntologyReady, model.FoundryNotifyOntologyQuestions, model.FoundryNotifyAutomationRun, model.FoundryNotifyAutomationPaused:
		return true
	}
	return false
}

// sendNotifications finds the emails due, then sends them one at a time
// until none is left.
func (t *Task) sendNotifications(ctx context.Context) {
	now := t.now()
	window := now.Add(-t.cfg.FollowUpWindow)
	for _, d := range []struct {
		kind     model.FoundryNotificationKind
		discover func() (int, error)
	}{
		{model.FoundryNotifyOntologyReady, func() (int, error) {
			return t.box.DiscoverFoundryOntologyReady(ctx, window, discoverBatch, id.New)
		}},
		{model.FoundryNotifyOntologyQuestions, func() (int, error) {
			return t.box.DiscoverFoundryOntologyQuestions(ctx, window, discoverBatch, id.New)
		}},
		{model.FoundryNotifySampleFollowUp, func() (int, error) {
			return t.box.DiscoverFoundrySampleFollowUps(ctx, window, now.Add(-t.cfg.FollowUpAfter), discoverBatch, id.New)
		}},
	} {
		if t.selfHosted && !asked(d.kind) {
			continue
		}
		found, err := d.discover()
		notifications.WithLabelValues(string(d.kind), "found").Add(float64(found))
		if err != nil {
			log.From(ctx).Error("find emails to send failed", "kind", d.kind, "err", err)
		}
	}
	for ctx.Err() == nil {
		n, err := t.box.ClaimFoundryNotification(ctx, id.New(), lease)
		if err != nil {
			log.From(ctx).Error("claim an email failed", "err", err)
			return
		}
		if n == nil {
			return
		}
		t.deliver(ctx, n)
	}
}

// sendReminders sends the reminders due, one at a time, until none is
// left.
func (t *Task) sendReminders(ctx context.Context) {
	for ctx.Err() == nil {
		r, err := t.box.ClaimFoundryReminder(ctx, id.New(), lease)
		if err != nil {
			log.From(ctx).Error("claim a reminder failed", "err", err)
			return
		}
		if r == nil {
			return
		}
		t.deliverReminder(ctx, r)
	}
}

// deliverReminder sends one claimed reminder, then records how that went,
// as deliver does an email.
func (t *Task) deliverReminder(ctx context.Context, r *model.FoundryReminder) {
	t.claimed(ctx, reminderKind, func(ctx context.Context) (func(context.Context) error, string) {
		outcome, label := t.sendReminder(ctx, r)
		return func(ctx context.Context) error { return t.box.FinishFoundryReminder(ctx, r.ID, *r.ClaimToken, outcome) }, label
	}, "reminder", r.ID)
}

// reminderKind labels the reminders in the emails' metric.
const reminderKind = "reminder"

// sendReminder sends r's reminder due, the (r.Sent+1)th of its schedule of
// len(gap_days)+1, to its address, and says how it ended, with its metric's
// label: sent, with when the next goes (its gap after now, the first
// weekday 09:00 in the address's zone) or none after the last; or tried
// again, or failed, as send does an email. A schedule asked for under more
// gaps than foundry.reminders now has ends with the reminder due, as its
// last. The host doesn't deliver it to an address that unsubscribed from
// the topic. Nothing it logs quotes the address.
func (t *Task) sendReminder(ctx context.Context, r *model.FoundryReminder) (model.FoundryReminderOutcome, string) {
	retry := func(err error) (model.FoundryReminderOutcome, string) {
		log.From(ctx).Warn("send a reminder failed", "reminder", r.ID, "attempt", r.Attempts, "err", err)
		at, giveUp := t.retry(r.Attempts, err)
		if giveUp != "" {
			return model.FoundryReminderGiveUp{Error: giveUp}, "failed"
		}
		return model.FoundryReminderRetry{At: at, Error: err.Error()}, "retried"
	}
	if why := t.pastAttempts(r.Attempts); why != "" {
		return model.FoundryReminderGiveUp{Error: why}, "failed"
	}
	n, gaps := r.Sent+1, t.reminders.GapDays
	last := n > len(gaps)
	email, err := render("", reminderEmail(n, last, t.site.home()), t.signature())
	if err != nil {
		return retry(fmt.Errorf("render the reminder: %w", err))
	}
	if err := t.mail.Send(ctx, ports.Recipient{Email: r.Email}, email); err != nil {
		return retry(fmt.Errorf("send: %w", err))
	}
	if last {
		return model.FoundryReminderSent{}, "sent"
	}
	loc, _ := reminder.Zone(r.TimeZone)
	next := reminder.After(t.now(), gaps[n-1], loc)
	return model.FoundryReminderSent{Next: &next}, "sent"
}

// deliver sends one claimed email, then records how that went. A worker
// stopping lets the email it is sending finish, within sendWait, rather
// than cut a send the host may have made short and send it again later.
func (t *Task) deliver(ctx context.Context, n *model.FoundryNotification) {
	t.claimed(ctx, string(n.Kind), func(ctx context.Context) (func(context.Context) error, string) {
		outcome, label := t.send(ctx, n)
		return func(ctx context.Context) error {
			return t.box.FinishFoundryNotification(ctx, n.ID, *n.ClaimToken, outcome)
		}, label
	}, "notification", n.ID, "kind", n.Kind)
}

// claimed sends one claimed email or reminder with send, within sendWait,
// then ends its claim with the finish send returns, within finishWait, and
// counts it under kind with send's label: lost when the claim was (it
// lapsed, or its row moved on meanwhile), unrecorded when the store failed,
// which the claim's lapse then retries. A worker stopping lets the send
// finish rather than cut one the host may have made short. attrs name it
// in the logs.
func (t *Task) claimed(ctx context.Context, kind string, send func(context.Context) (func(context.Context) error, string), attrs ...any) {
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendWait)
	defer cancel()
	finish, label := send(sendCtx)
	finishCtx, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), finishWait)
	defer cancelFinish()
	switch err := finish(finishCtx); {
	case errors.Is(err, store.ErrNotFound):
		log.From(ctx).Warn("a claim lapsed, or its row moved on, before its send was recorded", append(attrs, "outcome", label)...)
		label = "lost"
	case err != nil:
		log.From(ctx).Warn("record a send failed; its claim lapses and it is tried again", append(attrs, "outcome", label, "err", err)...)
		label = "unrecorded"
	}
	notifications.WithLabelValues(kind, label).Inc()
}

// retry is when a send that failed with err on its claim's attempts-th try
// is due again: after a wait that doubles from a minute, up to
// maxRetryBackoff. Once max_attempts claims have tried it, it is given up
// instead, with giveUp saying why.
func (t *Task) retry(attempts int, err error) (at time.Time, giveUp string) {
	if attempts >= t.cfg.MaxAttempts {
		return time.Time{}, fmt.Sprintf("%v (gave up after %d attempts)", err, attempts)
	}
	return t.now().Add(min(time.Minute<<min(max(attempts-1, 0), 10), maxRetryBackoff)), ""
}

// pastAttempts says why a claim past max_attempts fails unsent (its workers
// stopped while sending it), or "" for one within them.
func (t *Task) pastAttempts(attempts int) string {
	if attempts > t.cfg.MaxAttempts {
		return fmt.Sprintf("claimed %d times, past max_attempts, without an end recorded", attempts)
	}
	return ""
}

// send writes and sends n, and says how it ended, with its metric's label.
// An email whose person, ontology or workspace is gone, or that has nothing
// to say, is skipped. One that couldn't be read or sent is tried again
// after a wait that doubles from a minute, up to maxRetryBackoff, and fails
// once max_attempts claims have tried it; a claim past them (its workers
// stopped while sending it) fails it unsent.
func (t *Task) send(ctx context.Context, n *model.FoundryNotification) (model.FoundryNotificationOutcome, string) {
	retry := func(err error) (model.FoundryNotificationOutcome, string) {
		log.From(ctx).Warn("send an email failed", "notification", n.ID, "kind", n.Kind, "attempt", n.Attempts, "err", err)
		at, giveUp := t.retry(n.Attempts, err)
		if giveUp != "" {
			return model.FoundryNotificationGiveUp{Error: giveUp}, "failed"
		}
		return model.FoundryNotificationRetry{At: at, Error: err.Error()}, "retried"
	}
	if why := t.pastAttempts(n.Attempts); why != "" {
		return model.FoundryNotificationGiveUp{Error: why}, "failed"
	}
	m, skip, err := t.compose(ctx, n)
	switch {
	case err != nil:
		return retry(err)
	case skip != "":
		return model.FoundryNotificationSkip{Reason: skip}, "skipped"
	}
	to, err := t.mail.Recipient(ctx, n.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return model.FoundryNotificationSkip{Reason: "the person is gone, or has no address"}, "skipped"
	case err != nil:
		return retry(fmt.Errorf("find the person's address: %w", err))
	}
	email, err := render(to.FirstName, m, t.signature())
	if err != nil {
		return retry(fmt.Errorf("render the email: %w", err))
	}
	if err := t.mail.Send(ctx, to, email); err != nil {
		return retry(fmt.Errorf("send: %w", err))
	}
	return model.FoundryNotificationDelivered{}, "sent"
}

// compose is n's message, or why n is skipped; an error is one of the
// reads, which a retry may get past.
func (t *Task) compose(ctx context.Context, n *model.FoundryNotification) (_ message, skip string, _ error) {
	if t.selfHosted && !asked(n.Kind) {
		return message{}, "this install sends only the emails a person asked for", nil
	}
	switch deleting, err := t.box.WorkspaceDeleting(ctx, n.WorkspaceID); {
	case errors.Is(err, store.ErrNotFound) || err == nil && deleting:
		return message{}, "the workspace is gone", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the workspace: %w", err)
	}
	switch n.Kind {
	case model.FoundryNotifyOntologyReady:
		return t.ontologyReady(ctx, n)
	case model.FoundryNotifyOntologyQuestions:
		return t.ontologyQuestions(ctx, n)
	case model.FoundryNotifySampleFollowUp:
		return sampleFollowUp(t.site.connect(n.WorkspaceID)), "", nil
	case model.FoundryNotifyAutomationRun, model.FoundryNotifyAutomationPaused:
		return t.automationNotice(ctx, n)
	case model.FoundryNotifyTrialLaunch, model.FoundryNotifyTrialEnding, model.FoundryNotifyTrialEnded:
		return t.trialNotice(ctx, n)
	}
	return message{}, fmt.Sprintf("Foundry sends no email of kind %q", n.Kind), nil
}

// endingSlack is how much earlier than model.TrialEndingBefore a trial_ending
// email may still be sent: the host's clock, which found it due, may run ahead
// of this one.
const endingSlack = time.Hour

// trialNotice is an email about the workspace's trial, as its plan stands now:
// one that has paid since it was queued, or whose trial moved, has nothing to
// be told.
func (t *Task) trialNotice(ctx context.Context, n *model.FoundryNotification) (_ message, skip string, _ error) {
	if t.plans == nil {
		return message{}, "no plan is sold here", nil
	}
	current, err := t.plans.Status(ctx, n.WorkspaceID)
	if err != nil {
		return message{}, "", fmt.Errorf("read the workspace's plan: %w", err)
	}
	page := t.site.plan(n.WorkspaceID)
	switch state := current.State.(type) {
	case foundryplan.Included:
		if n.Kind == model.FoundryNotifyTrialLaunch && state.Trial != nil {
			return trialLaunch(*state.Trial, page), "", nil
		}
	case foundryplan.Trialing:
		if n.Kind == model.FoundryNotifyTrialEnding && state.End.Sub(t.now()) <= model.TrialEndingBefore+endingSlack {
			return trialEnding(state, page), "", nil
		}
	case foundryplan.Ended:
		if _, trial := state.Why.(foundryplan.TrialOver); trial && n.Kind == model.FoundryNotifyTrialEnded {
			return trialEnded(page), "", nil
		}
	}
	return message{}, "the workspace's plan has changed since", nil
}

// ontologyQuestions is the email of a first draft whose agent asked
// questions it waits on, and when they take the agent's defaults. It says
// nothing of the questions, which are the model's words. One answered,
// cancelled or ended since has nothing left to ask.
func (t *Task) ontologyQuestions(ctx context.Context, n *model.FoundryNotification) (_ message, skip string, _ error) {
	if n.OntologyID == nil {
		return message{}, "the email names no ontology", nil
	}
	o, err := t.box.GetFoundryOntology(ctx, n.WorkspaceID, *n.OntologyID)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && o.DeletedAt != nil:
		return message{}, "the ontology is gone", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the ontology: %w", err)
	}
	gen, err := t.box.GetOntologyGeneration(ctx, o.ID, n.SubjectID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return message{}, "the generation is gone", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the generation: %w", err)
	case gen.Status != model.OntologyGenerationNeedsInput || gen.Questions == nil:
		return message{}, fmt.Sprintf("the generation is %s, no longer waiting for answers", gen.Status), nil
	}
	name, start := ontologyName(o.Name)
	return draftQuestions(name, start, gen.Questions.AskedAt.Add(t.answerWait), t.site.overview(o.WorkspaceID, o.ID)), "", nil
}

// ontologyReady is the email of how a first draft ended, which its
// generation, its load job (FirstDraftLoadTokenPrefix) and that job's load
// say. A load that is no longer ready, partial or failed (deleted since)
// has nothing left to tell.
func (t *Task) ontologyReady(ctx context.Context, n *model.FoundryNotification) (_ message, skip string, _ error) {
	if n.OntologyID == nil {
		return message{}, "the email names no ontology", nil
	}
	o, err := t.box.GetFoundryOntology(ctx, n.WorkspaceID, *n.OntologyID)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && o.DeletedAt != nil:
		return message{}, "the ontology is gone", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the ontology: %w", err)
	}
	gen, err := t.box.GetOntologyGeneration(ctx, o.ID, n.SubjectID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return message{}, "the generation is gone", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the generation: %w", err)
	}
	name, start := ontologyName(o.Name)
	overview := t.site.overview(o.WorkspaceID, o.ID)
	switch gen.Status {
	case model.OntologyGenerationFailed:
		failure := ""
		if gen.Error != nil {
			failure = *gen.Error
		}
		return draftFailed(name, start, failure, overview), "", nil
	case model.OntologyGenerationSucceeded:
	default:
		return message{}, fmt.Sprintf("the generation is %s, not ended", gen.Status), nil
	}
	job, err := t.box.GetFoundryGraphJobByClientToken(ctx, o.ID, model.FirstDraftLoadTokenPrefix+gen.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return draftOnly(name, start, overview), "", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the first draft's load job: %w", err)
	}
	load, err := t.box.GetFoundryLoad(ctx, o.ID, job.LoadID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return message{}, "the first draft's load is gone", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the first draft's load: %w", err)
	}
	ask := t.site.ask(o.WorkspaceID, o.ID)
	switch load.Status {
	case model.FoundryLoadReady:
		return loadReady(start, ask, overview), "", nil
	case model.FoundryLoadPartial:
		why := ""
		if job.Error != nil {
			why = *job.Error
		}
		return loadPartial(start, why, ask, overview), "", nil
	case model.FoundryLoadFailed:
		failure := ""
		if job.Error != nil {
			failure = *job.Error
		}
		return loadFailed(name, start, failure, overview), "", nil
	}
	return message{}, fmt.Sprintf("the first draft's load is %s", load.Status), nil
}

// automationNotice is an automation's email: a notify step's, telling what
// its run did, or the one that says it paused itself. An automation, run or
// step gone has nothing left to tell; nor has one its owner no longer owns.
func (t *Task) automationNotice(ctx context.Context, n *model.FoundryNotification) (_ message, skip string, _ error) {
	notice, err := t.box.GetFoundryAutomationNotice(ctx, n)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return message{}, "the agent is gone", nil
	case err != nil:
		return message{}, "", fmt.Errorf("read the agent: %w", err)
	case notice.Automation.OwnerUserID != n.UserID:
		return message{}, "the agent's owner changed", nil
	}
	a := notice.Automation
	name := automationNoticeName(a.Name)
	if n.Kind == model.FoundryNotifyAutomationPaused {
		why := ""
		if a.LastRun != nil && a.LastRun.Error != nil {
			why = *a.LastRun.Error
		}
		return automationPausedEmail(name, a.Failures, why, t.site.automation(a.WorkspaceID, a.ID)), "", nil
	}
	spec, err := automation.ParseSpec(notice.Run.Spec)
	if err != nil {
		return message{}, "the run's spec can't be read", nil
	}
	var note string
	if node, ok := spec.Node(notice.Node.NodeID); ok {
		if notify, ok := node.Config.(automation.NotifyNode); ok {
			note = notify.Message
		}
	}
	// What the Assistant steps before it said, in the order the spec runs them.
	ancestors := spec.Ancestors(notice.Node.NodeID)
	var said []string
	pending := 0
	for _, id := range ancestors {
		for _, earlier := range notice.Earlier {
			node, _ := spec.Node(id)
			if earlier.NodeID != id || earlier.Status != model.FoundryAutomationNodeSucceeded || node.Kind() != automation.KindAssistant {
				continue
			}
			var out automation.Output
			if json.Unmarshal(earlier.Output, &out) == nil {
				said = append(said, out.Summary)
				pending += out.Pending
			}
		}
	}
	m := automationRunEmail(name, note, said, pending, t.site.automationRun(a.WorkspaceID, a.ID, notice.Run.ID))
	reviews, err := t.reviewsWaiting(ctx, a.WorkspaceID, spec, notice.Earlier)
	if err != nil {
		return message{}, "", err
	}
	if reviews != nil {
		m.paragraphs = append([]paragraph{*reviews}, m.paragraphs...)
	}
	return m, "", nil
}

// reviewsWaiting is the paragraph a reviews_waiting run's email opens with:
// how many cards wait in the ontology, and a link to start reviewing them.
// nil for any other trigger, a run by hand (its trigger gave no count), and
// an ontology since deleted.
func (t *Task) reviewsWaiting(ctx context.Context, workspaceID string, spec automation.Spec, earlier []*model.FoundryAutomationRunNode) (*paragraph, error) {
	trigger, ok := spec.Trigger().(automation.ReviewsWaiting)
	if !ok {
		return nil, nil
	}
	i := slices.IndexFunc(earlier, func(n *model.FoundryAutomationRunNode) bool {
		return n.NodeID == spec.TriggerID() && n.Status == model.FoundryAutomationNodeSucceeded
	})
	if i < 0 {
		return nil, nil
	}
	var out automation.Output
	if json.Unmarshal(earlier[i].Output, &out) != nil || out.Count == nil {
		return nil, nil
	}
	o, err := t.box.GetFoundryOntology(ctx, workspaceID, trigger.OntologyID)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && o.DeletedAt != nil:
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the ontology: %w", err)
	}
	name, _ := ontologyName(o.Name)
	return &paragraph{Text: automation.CardsToReview(*out.Count) + " to review in “" + name + "”. Start reviewing:",
		Link: t.site.review(workspaceID, o.ID)}, nil
}
