package foundrynotifyworker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// standing is the host's plans: where every workspace stands.
type standing struct {
	state foundryplan.State
	err   error
}

func (s standing) Status(context.Context, string) (foundryplan.Status, error) {
	return foundryplan.Status{Plan: &foundryplan.Plan{Code: "pro"}, State: s.state}, s.err
}

// trialOf is a 14-day trial with left of it to go.
func trialOf(left time.Duration) foundryplan.Trialing {
	end := now.Add(left)
	return foundryplan.Trialing{Start: end.AddDate(0, 0, -14), End: end}
}

var (
	scheduled = foundryplan.Included{Trial: &foundryplan.Trialing{Start: now.AddDate(0, 0, 7), End: now.AddDate(0, 0, 21)}}
	over      = foundryplan.Ended{Start: now.AddDate(0, 0, -14), End: now, Why: foundryplan.TrialOver{}}
	paid      = foundryplan.Paid{Start: now, End: now.AddDate(0, 1, 0)}
)

// tellTrial sends kind's email about ws-1, whose plan stands at state.
func tellTrial(t *testing.T, kind model.FoundryNotificationKind, plans standing, change func(*Task)) (*mailbox, model.FoundryNotificationOutcome) {
	t.Helper()
	box := newOutbox(&model.FoundryNotification{ID: "n-1", Kind: kind, SubjectID: "notice-1", WorkspaceID: "ws-1", UserID: "user-ada",
		Status: model.FoundryNotificationPending})
	mail := ada()
	task := newTask(box, mail)
	task.plans = plans
	if change != nil {
		change(task)
	}
	task.tick(context.Background())
	return mail, box.ended["n-1"]
}

// Each of a trial's emails says what happens and when, by the plan as it
// stands, links the plan page and has no topic: it is about the owner's own
// work.
func TestTrialEmails(t *testing.T) {
	const page = siteURL + "/settings/billing?workspace=ws-1"
	for name, c := range map[string]struct {
		kind    model.FoundryNotificationKind
		state   foundryplan.State
		subject string
		body    string
	}{
		"a trial to come": {model.FoundryNotifyTrialLaunch, scheduled, "Your workspace gets 14 days of Foundry Pro",
			"From 5 November your workspace has 14 days of Foundry Pro. After that it needs a card to keep syncing and answering.\n\n" +
				"Everything you've built stays readable, and we keep your data for at least 60 days.\n\nSee your plan: " + page},
		"a trial ending": {model.FoundryNotifyTrialEnding, trialOf(model.TrialEndingBefore), "Your Foundry trial ends on 1 November",
			"Your 14 days of Pro end on 1 November. Add a card to keep going: " + page},
		"one the host's clock found due a little early": {model.FoundryNotifyTrialEnding, trialOf(model.TrialEndingBefore + time.Minute),
			"Your Foundry trial ends on 1 November", "Your 14 days of Pro end on 1 November. Add a card to keep going: " + page},
		"a trial over": {model.FoundryNotifyTrialEnded, over, "Your Foundry trial has ended",
			"Syncs, loads, questions and agents have stopped. Everything stays readable, and we keep your data for at least 60 days.\n\n" +
				"Add a card and they start again: " + page},
	} {
		t.Run(name, func(t *testing.T) {
			mail, ended := tellTrial(t, c.kind, standing{state: c.state}, nil)
			if _, ok := ended.(model.FoundryNotificationDelivered); !ok || len(mail.sent) != 1 {
				t.Fatalf("ended %#v after sending %d", ended, len(mail.sent))
			}
			e := mail.sent[0].email
			want := "Hi Ada,\n\n" + c.body + "\n\n" + strings.Join(hostedSignature, "\n") + "\n"
			if e.Subject != c.subject || e.Text != want || e.Topic != "" || mail.sent[0].to.Email != "ada@example.com" {
				t.Fatalf("sent %q to %s on %q:\n%s", e.Subject, mail.sent[0].to.Email, e.Topic, e.Text)
			}
			if strings.Contains(e.Text, "$") {
				t.Fatalf("names an amount:\n%s", e.Text)
			}
		})
	}
}

// A trial of a day, as one cut short is, reads as one.
func TestTrialOfADay(t *testing.T) {
	day := foundryplan.Trialing{Start: now, End: now.AddDate(0, 0, 1)}
	if got := trialLaunch(day, "").subject; got != "Your workspace gets 1 day of Foundry Pro" {
		t.Error(got)
	}
	if got := trialEnding(day, "").paragraphs[0].Text; got != "Your 1 day of Pro ends on "+planDay(day.End)+". Add a card to keep going:" {
		t.Error(got)
	}
}

// An email queued about a trial that has since been paid for, moved, ended or
// begun is never sent, and is skipped for good; nor is one where no plan is
// sold, or of a self-hosted install. A plan that can't be read is asked again.
func TestTrialEmailsOnlyWhileTrue(t *testing.T) {
	launch, ending, ended := model.FoundryNotifyTrialLaunch, model.FoundryNotifyTrialEnding, model.FoundryNotifyTrialEnded
	refused := foundryplan.Ended{Start: now, End: now, Why: foundryplan.PersonHadTrial{}}
	lapsed := foundryplan.Ended{Start: now.AddDate(0, -1, 0), End: now, Why: foundryplan.PaidOver{}}
	for name, c := range map[string]struct {
		kind  model.FoundryNotificationKind
		state foundryplan.State
	}{
		"launch, once it began":              {launch, trialOf(13 * 24 * time.Hour)},
		"launch, once paid":                  {launch, paid},
		"launch, with none scheduled":        {launch, foundryplan.Included{}},
		"launch, once over":                  {launch, over},
		"ending, once paid":                  {ending, paid},
		"ending, once extended":              {ending, trialOf(10 * 24 * time.Hour)},
		"ending, once over":                  {ending, over},
		"ending, not begun":                  {ending, scheduled},
		"ended, once paid":                   {ended, paid},
		"ended, once extended":               {ended, trialOf(24 * time.Hour)},
		"ended, of a paid plan that lapsed":  {ended, lapsed},
		"ended, of a trial that was refused": {ended, refused},
		"ended, not begun":                   {ended, scheduled},
	} {
		mail, got := tellTrial(t, c.kind, standing{state: c.state}, nil)
		if skip, ok := got.(model.FoundryNotificationSkip); !ok || skip.Reason != "the workspace's plan has changed since" || len(mail.sent) != 0 {
			t.Errorf("%s: ended %#v after sending %d", name, got, len(mail.sent))
		}
	}
	for name, change := range map[string]func(*Task){
		"no plan is sold here":                                  func(t *Task) { t.plans = nil },
		"this install sends only the emails a person asked for": func(t *Task) { t.selfHosted = true },
	} {
		mail, got := tellTrial(t, ended, standing{state: over}, change)
		if skip, ok := got.(model.FoundryNotificationSkip); !ok || skip.Reason != name || len(mail.sent) != 0 {
			t.Errorf("%s: ended %#v after sending %d", name, got, len(mail.sent))
		}
	}
	mail, got := tellTrial(t, ending, standing{err: errors.New("mysql is away")}, nil)
	if retry, ok := got.(model.FoundryNotificationRetry); !ok || !strings.Contains(retry.Error, "mysql is away") || len(mail.sent) != 0 {
		t.Errorf("a plan unread: ended %#v after sending %d", got, len(mail.sent))
	}
}
