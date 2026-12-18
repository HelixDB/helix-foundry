package ai

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// Copy is what the user is told of a failure, and whether a retry could
// help.
type Copy struct {
	Message   string
	Permanent bool
	// Ops is a failure of Helix's own account, which no owner can fix: it is
	// retried and logged as an error for on-call.
	Ops bool
}

// Logged is c, after logging err as an error when c is Helix's to fix
// (Ops), for on-call.
func (c Copy) Logged(ctx context.Context, err error) Copy {
	if c.Ops {
		log.From(ctx).Error("foundry ai: a model call failed in a way only Helix can fix", "err", err)
	}
	return c
}

// settingsLink is the phrase the site links to the AI settings, wherever it
// appears in failure copy.
const settingsLink = "Settings › AI models"

// DraftFailure words a draft whose model calls failed with f, on r. Helix's
// Claude says what generations always said: a refusal is final, and every
// other failure is retried as unavailable, its key's, account's and refused
// requests raised with on-call too, since no owner can fix them. Any other
// provider's key, account or models refused is its owner's to fix, said so
// and never retried (own).
func DraftFailure(r Resolved, f ontologyagent.ModelFailure) Copy {
	p := r.Label()
	switch {
	case f == ontologyagent.ModelRefused:
		return Copy{Message: p + " declined to draft this ontology", Permanent: true}
	case r.houseCopy():
		return house(p+" is unavailable; Helix will retry", f)
	}
	if c, ok := own(r, f, RoleDraft); ok {
		return c
	}
	return Copy{Message: p + " is unavailable; Helix will retry"}
}

// DraftCallFailure words a draft's model call that the agent warned
// failed (call), on r, while its attempt goes on: what a person reads beside
// the running draft. It says the call's class and the provider's HTTP
// status, never what the provider wrote. A provider's passing trouble
// (unavailable, rate limited, timed out, an answer that couldn't be read) is
// tried again: by the agent, by a continue a minute later, else by the
// attempts DraftFailure retries. Any other failure is DraftFailure's words,
// as the attempt it ends will say; a conversation past the model's context
// says nothing, as a continue resumes it in a fresh one.
func DraftCallFailure(r Resolved, call ontologyagent.FailedCall) string {
	p := r.Label()
	var status string
	if call.HTTPStatus != 0 {
		status = fmt.Sprintf(" (HTTP %d)", call.HTTPStatus)
	}
	switch call.Failure {
	case ontologyagent.ModelContextTooLong:
		return ""
	case ontologyagent.ModelUnavailable:
		return p + " was unavailable for the last model call" + status + "; Helix will retry"
	case ontologyagent.ModelRateLimited:
		return p + " rate limited the last model call" + status + "; Helix will retry"
	case ontologyagent.ModelTimeout:
		return p + " stopped responding to the last model call; Helix will retry"
	case ontologyagent.ModelMalformed:
		return p + "’s answer to the last model call couldn’t be read; Helix will retry"
	}
	return DraftFailure(r, call.Failure).Message
}

// AskFailure words a question whose model call failed with f, on r. On
// Helix's Claude each failure says what it is (askCopy): the agent has
// already retried a busy provider, so one still busy says to try again; a
// request the model rejected (unsupported) is Helix's bug, said so rather
// than "ask again", which would send the same request; and the key's and
// account's failures are Helix's to fix. A timeout is a model call that
// stopped sending output, or never answered, twice (the agent tries a stalled
// one once more), on any provider; the workspace's own names it, in a full
// sentence the site shows as written (a custom server's label is its
// lowercase host). A failed question is never retried, so Permanent says only
// whose it is.
func AskFailure(r Resolved, f ontologyagent.ModelFailure) Copy {
	const unavailable = "the model could not be reached; ask again"
	switch {
	case f == ontologyagent.ModelRefused:
		return Copy{Message: "the model declined to answer; ask another way", Permanent: true}
	case r.houseCopy():
		return house(askCopy(f), f)
	case f == ontologyagent.ModelTimeout:
		return Copy{Message: r.Label() + " stopped responding; ask again."}
	}
	if c, ok := own(r, f, RoleAsk); ok {
		return c
	}
	return Copy{Message: unavailable}
}

// askCopy is Helix's Claude's copy for a question that failed with f.
func askCopy(f ontologyagent.ModelFailure) string {
	switch f {
	case ontologyagent.ModelUnavailable, ontologyagent.ModelRateLimited:
		return "the model provider is busy; try again in a minute"
	case ontologyagent.ModelTimeout:
		return "the model provider stopped responding; ask again"
	case ontologyagent.ModelMalformed:
		return "the model's answer couldn't be read; ask again"
	case ontologyagent.ModelTruncated, ontologyagent.ModelContextTooLong:
		return "the question needed more room than the model has; ask something narrower"
	case ontologyagent.ModelAuth, ontologyagent.ModelPermission, ontologyagent.ModelNotFound, ontologyagent.ModelQuota:
		return "Helix's model account can't take questions right now; on-call has been told, so try again later"
	}
	return houseBug + ", not your question; on-call has been told"
}

// houseBug is what Helix's Claude says of a request its model rejected: a
// request Helix built, which the same question would send again.
const houseBug = "Helix sent the model a request it rejected. That's a bug in Helix"

// AssessFailure words a workflow run's assessment whose model call failed
// with f, on r, as AskFailure does a question's. An assessment is retried
// unless Permanent.
func AssessFailure(r Resolved, f ontologyagent.ModelFailure) Copy {
	const unavailable = "the model could not be reached; Helix will retry"
	switch {
	case f == ontologyagent.ModelRefused:
		return Copy{Message: "the model declined to assess this run", Permanent: true}
	case r.houseCopy():
		return house(assessCopy(f), f)
	}
	if c, ok := own(r, f, RoleAsk); ok {
		return c
	}
	return Copy{Message: unavailable}
}

// assessCopy is Helix's Claude's copy for an assessment that failed with f,
// which Helix retries.
func assessCopy(f ontologyagent.ModelFailure) string {
	switch f {
	case ontologyagent.ModelUnavailable, ontologyagent.ModelRateLimited, ontologyagent.ModelTimeout:
		return "the model provider is busy; Helix will retry"
	case ontologyagent.ModelMalformed:
		return "the model's answer couldn't be read; Helix will retry"
	case ontologyagent.ModelAuth, ontologyagent.ModelPermission, ontologyagent.ModelNotFound, ontologyagent.ModelQuota:
		return "Helix's model account can't take this right now; on-call has been told, and Helix will retry"
	case ontologyagent.ModelTruncated, ontologyagent.ModelContextTooLong:
		return "the run was too large for the model to assess; on-call has been told, and Helix will retry"
	}
	return houseBug + "; on-call has been told, and Helix will retry"
}

// DocumentFailure words a document whose extraction failed with f, on r.
// Stop says every other document of the load would fail the same way, so
// the load stops with Message: the owner's provider (the workspace's, or a
// local install's default) refused its key, its account, its models or its
// endpoint. Any other failure is the
// document's alone, which its recorded code says, and has no Message.
// Helix's Claude never stops a load; its key's and account's failures are
// raised with on-call (Ops).
func DocumentFailure(r Resolved, f ontologyagent.ModelFailure) (c Copy, stop bool) {
	if r.houseCopy() {
		return Copy{Ops: slices.Contains(accountFailures, f)}, false
	}
	switch f {
	case ontologyagent.ModelAuth, ontologyagent.ModelPermission, ontologyagent.ModelNotFound, ontologyagent.ModelQuota,
		ontologyagent.ModelChanged, ontologyagent.ModelPrivateHost:
	default:
		return Copy{}, false
	}
	c, _ = own(r, f, RoleExtract, RoleVerify)
	return c, true
}

// TitleFailure says whose a title's failed model call is. A title falls
// back to its goal's first sentence, so it has no message; only Helix's
// Claude refusing its key, its account or its models is raised with
// on-call (Ops). A truncated, unsupported or too long answer is a model's
// ordinary trouble, on whoever's provider.
func TitleFailure(r Resolved, f ontologyagent.ModelFailure) Copy {
	return Copy{Ops: r.houseCopy() && slices.Contains(accountFailures, f)}
}

// houseCopy reports whether r's failures are worded as Helix's Claude's
// are, Helix's to fix: a hosted deployment's default. A local install's
// default is its owner's, as a saved setting is.
func (r Resolved) houseCopy() bool { return r.Source == SourceHelix }

// accountFailures are a provider refusing the key, the account or the
// models a call names: on Helix's Claude, on-call's to fix.
var accountFailures = []ontologyagent.ModelFailure{
	ontologyagent.ModelAuth, ontologyagent.ModelPermission, ontologyagent.ModelNotFound, ontologyagent.ModelQuota,
}

// house is Helix's Claude's copy, msg, for every failure but a refusal. One
// that isn't the provider's passing trouble (its key, account or a request
// it refused) is raised with on-call too.
func house(msg string, f ontologyagent.ModelFailure) Copy {
	switch f {
	case ontologyagent.ModelUnavailable, ontologyagent.ModelRateLimited, ontologyagent.ModelMalformed, ontologyagent.ModelTimeout:
		return Copy{Message: msg}
	}
	return Copy{Message: msg, Ops: true}
}

// own words the failures of a provider its owner fixes (a workspace's, or a
// local install's default) that say more than that it is unavailable, for a
// call to roles' models; false for the rest. Each says where the owner
// fixes it (fixes), with what the provider said when the install's test of
// its default at start saw the same failure (said).
func own(r Resolved, f ontologyagent.ModelFailure, roles ...Role) (Copy, bool) {
	p := r.Label()
	var names []string
	for _, m := range r.Settings.Models.Each() {
		if slices.Contains(roles, m.Role) && !slices.Contains(names, m.Model.Name) {
			names = append(names, m.Model.Name)
		}
	}
	model := strings.Join(names, " or ")
	msg := map[ontologyagent.ModelFailure]string{
		ontologyagent.ModelAuth:           p + " refused the API key. An owner can enter a new one in " + settingsLink + ".",
		ontologyagent.ModelPermission:     p + " refused access to " + model + ". An owner can choose another model in " + settingsLink + ".",
		ontologyagent.ModelNotFound:       p + " has no model " + model + ". An owner can choose another in " + settingsLink + ".",
		ontologyagent.ModelQuota:          "The " + p + " account is out of credit or quota.",
		ontologyagent.ModelContextTooLong: "This was too long for " + model + ".",
		ontologyagent.ModelUnsupported:    model + " can’t do what this task needs (tool calls or structured answers).",
		ontologyagent.ModelTruncated:      "The model ran out of room for its answer.",
		ontologyagent.ModelChanged: "The Ollama model changed since it was tested. An owner can test it again in " +
			settingsLink + ".",
		ontologyagent.ModelPrivateHost: "The endpoint resolves to a private address.",
	}[f]
	_, ollama := r.Settings.Provider.(Ollama)
	_, compatible := r.Settings.Provider.(Compatible)
	switch fix := fixes(r, f, p, model, roles); {
	case f == ontologyagent.ModelUnsupported && !ollama && !compatible && (r.Source == SourceInstall || r.Source == SourceFound):
		// A local default on a provider's own models (not a server of the
		// owner's choosing) can do every task, so its rejecting a request
		// is a request Helix built wrong, as on Helix's Claude: said so and
		// retried where its caller retries, with no on-call to tell.
		return Copy{Message: houseBug + "."}, true
	case ollama:
		// An Ollama server's models are the ones its owner pulled, loaded in
		// the context window the owner chose.
		switch f {
		case ontologyagent.ModelNotFound:
			msg = "Ollama has no model " + model + ". Pull it on the Ollama server with ollama pull, or an owner can choose another in " +
				settingsLink + "."
		case ontologyagent.ModelContextTooLong:
			msg = "This was too long for " + model + " in its context window. An owner can raise the window, or choose a model with a larger one, in " +
				settingsLink + "."
		}
	case fix != "":
		msg = fix
	}
	if msg == "" {
		// unavailable, rate_limited, malformed and timeout pass with time.
		return Copy{}, false
	}
	return Copy{Message: msg + said(r, f, p, roles), Permanent: true}, true
}

// fixes words a local install's default refusing its key or roles' models
// (f) as where its owner set them: local/.env for the install's own, where
// Foundry was started for a key it found there. Choosing a provider in
// Settings › AI models fixes either. "" for any other source or failure,
// which own words as a saved setting's.
func fixes(r Resolved, f ontologyagent.ModelFailure, p, model string, roles []Role) string {
	const again = " and run docker compose up -d again, or an owner can choose another provider in " + settingsLink + "."
	switch r.Source {
	case SourceInstall:
		vars := make([]string, len(roles))
		for i, role := range roles {
			vars[i] = "FOUNDRY_AI_" + strings.ToUpper(string(role)) + "_MODEL"
		}
		set := ", set as " + strings.Join(vars, " or ") + " in local/.env."
		return map[ontologyagent.ModelFailure]string{
			ontologyagent.ModelAuth:       p + " refused the API key set as FOUNDRY_AI_API_KEY in local/.env. Set a working key there" + again,
			ontologyagent.ModelPermission: p + " refused access to " + model + set + " Set another model there" + again,
			ontologyagent.ModelNotFound:   p + " has no model " + model + set + " Set another model there" + again,
		}[f]
	case SourceFound:
		found := map[Kind]string{KindAnthropic: "ANTHROPIC_API_KEY", KindOpenAI: "OPENAI_API_KEY"}[r.Settings.Provider.Kind()]
		if f != ontologyagent.ModelAuth || found == "" {
			return ""
		}
		return p + " refused the " + found + " Foundry found where it was started. Set a working one there" + again
	}
	return ""
}

// said is what the provider said of f, as a sentence to follow the copy:
// known only for a local install's default whose test at start failed the
// same way, for one of roles (or for its key, which every role shares).
func said(r Resolved, f ontologyagent.ModelFailure, p string, roles []Role) string {
	t := r.Failed
	if t == nil || t.Failure != f || t.ProviderMessage == "" || f != ontologyagent.ModelAuth && !slices.Contains(roles, Role(t.Role)) {
		return ""
	}
	return " " + p + " said: “" + t.ProviderMessage + "”."
}

// ResolveFailure words an error of Resolver.Resolve for the user.
func ResolveFailure(err error) Copy {
	switch {
	case errors.Is(err, ErrNotConfigured):
		return Copy{Message: "No AI provider is set up. An owner can choose one in " + settingsLink + ".", Permanent: true}
	case errors.Is(err, ErrKeyUnreadable):
		return Copy{Message: "The stored API key can't be opened. An owner can enter it again in " + settingsLink + ".", Permanent: true}
	case errors.Is(err, ErrProRequired):
		return Copy{Message: "Bringing your own model key needs Foundry Pro. An owner can upgrade, or go back to Helix's Claude in " + settingsLink + ".",
			Permanent: true}
	case errors.Is(err, ErrSettingsUnreadable):
		return Copy{Message: "The saved AI settings can't be read. An owner can save them again in " + settingsLink + ".", Permanent: true}
	case errors.Is(err, ErrNoKeyring):
		return Copy{Message: "AI settings can't be read; Helix will retry", Ops: true}
	case errors.Is(err, ErrNotServed):
		return Copy{Message: "The ontology agent can't call this AI provider yet; Helix will retry", Ops: true}
	default:
		return Copy{Message: "AI settings can't be read; Helix will retry"}
	}
}

// rereadFailures are the model failures that pass without anyone fixing a
// document: the provider's quota or account, which Helix's on-call or the
// workspace's owner restores, and a busy provider. Foundry reads the
// documents they left unread again on its own (store.QueueFoundryReread);
// any other failure waits for the next job into the load or a new load.
var rereadFailures = []ontologyagent.ModelFailure{
	ontologyagent.ModelQuota, ontologyagent.ModelAuth, ontologyagent.ModelPermission, ontologyagent.ModelNotFound,
	ontologyagent.ModelUnavailable, ontologyagent.ModelRateLimited, ontologyagent.ModelTimeout,
}

// RereadFailures are rereadFailures as the classes a load's rows record.
func RereadFailures() []string {
	out := make([]string, len(rereadFailures))
	for i, f := range rereadFailures {
		out[i] = string(f)
	}
	return out
}

// Rereads reports whether Foundry reads again on its own a document the
// model failed with f; "" is a failure recorded before Foundry kept its
// class, which it reads again too: the engine marks every model failure
// retryable.
func Rereads(f ontologyagent.ModelFailure) bool {
	return f == "" || slices.Contains(rereadFailures, f)
}

// UnreadReason says in a few words why the model left a load's documents
// unread, by the class of most of them (UnreadFailure): "provider quota" in
// "ready, 9 documents not read (provider quota)".
func UnreadReason(f ontologyagent.ModelFailure) string {
	switch f {
	case ontologyagent.ModelQuota:
		return "provider quota"
	case ontologyagent.ModelAuth, ontologyagent.ModelPermission, ontologyagent.ModelNotFound, ontologyagent.ModelPrivateHost,
		ontologyagent.ModelChanged:
		return "provider account"
	case ontologyagent.ModelUnavailable, ontologyagent.ModelRateLimited, ontologyagent.ModelTimeout:
		return "provider busy"
	case ontologyagent.ModelContextTooLong, ontologyagent.ModelTruncated:
		return "too long for the model"
	case ontologyagent.ModelRefused:
		return "model declined"
	case "":
		return "model failed"
	}
	return "model error"
}

// UnreadFailure is the class a load's unread documents are told by, failed
// counting them by class: the most common of those Foundry reads again on
// its own (Rereads), when any is, so the reason agrees with the re-read the
// load shows; else the most common. A tie goes to the first in name order,
// so it never depends on map order. "" when failed is empty, or the class
// chosen was recorded before Foundry kept it.
func UnreadFailure(failed map[string]int) ontologyagent.ModelFailure {
	var best string
	n, passes := -1, false
	for _, f := range slices.Sorted(maps.Keys(failed)) {
		c, p := failed[f], Rereads(ontologyagent.ModelFailure(f))
		if p && !passes || p == passes && c > n {
			best, n, passes = f, c, p
		}
	}
	return ontologyagent.ModelFailure(best)
}

// UnreadMessage is what a load job says of a load whose documents the model
// left unread: unread of them, by the class most failed with (f), none of
// the rest read when read is 0. A load with none read failed, and a new
// load reads them; one with some read is partial, and Foundry reads the
// rest again on its own when f passes (Rereads).
func UnreadMessage(unread, read int, f ontologyagent.ModelFailure) string {
	why := map[string]string{
		"provider quota":         "the model provider's quota or credit ran out",
		"provider account":       "the model provider refused the account or its models",
		"provider busy":          "the model provider was busy",
		"too long for the model": "they were too long for the model",
		"model declined":         "the model declined them",
		"model failed":           "the model failed",
		"model error":            "the model rejected the request",
	}[UnreadReason(f)]
	docs, were := "documents", "weren't"
	if unread == 1 {
		docs, were = "document", "wasn't"
	}
	if read == 0 {
		return fmt.Sprintf("none of the load's documents could be read (%d %s): %s; start a new load to read them", unread, docs, why)
	}
	then := "the next load reads them"
	if Rereads(f) {
		then = "Helix reads them again on its own while the load is current"
	}
	return fmt.Sprintf("%d %s %s read: %s; %s", unread, docs, were, why, then)
}
