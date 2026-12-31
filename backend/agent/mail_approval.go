package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Google may ask the person before it answers a read of their mail
// (gmail.Question). The turn that read ends there, waiting on them
// (StopAsked), as one that asked them itself does; what Google asks is kept
// sealed (model.GmailApproval), since it names senders and subjects. The
// person answers on the site, and the answers turn that makes:
//   - takes the answers, once, and makes those calls again, each with its own
//     (sendAnswered). A turn interrupted after that ends: no answer reaches
//     Google twice, and no refused read is made without its refusal;
//   - makes again the message's reads that Google gave without asking, whose
//     mail isn't kept (rereads), so a refusal of one read doesn't lose the
//     others;
//   - goes on with the message the turn before was answering, as one with it
//     (goOnFrom): its other calls, already run, aren't run again, and its
//     limits count on.
//
// Only a person on the site can answer (the API's SendFoundryAgentMessage);
// the model is told what came of each call, never what they chose.

const (
	// mailGoogleSearch and mailGoogleThread are Google's names for its tools,
	// which its questions name.
	mailGoogleSearch = "search_threads"
	mailGoogleThread = "get_thread"

	// maxMailRounds is how many times one message may have the person answer
	// Google.
	maxMailRounds = 3
)

// What the model reads of a call Google asked about.
const (
	// mailAsked is the call's result while the person hasn't answered, and
	// what the transcript keeps for good: true wherever it is read later.
	mailAsked = "[Google asked the person about this read. What came back, if anything, isn't kept, and reading it again may ask them again: go on from what you wrote.]"
	// mailRefusedByPerson is a read the person refused, and
	// mailRefusedBefore one made after it in the same message.
	mailRefusedByPerson = "The person didn't allow this read. Don't try it again or look for another way to it. Say so in one sentence and answer with what you have."
	mailRefusedBefore   = "The person didn't allow a read, so no more mail in this message. Answer with what you have."
	mailStillAsked      = "Google didn't take the answer and still needs approval for this read. Don't try it again in this message."
	mailAskedAgain      = "What this read gave isn't kept, and Google now asks the person before it gives it again. Go on from what you wrote."
	mailAskedEnough     = "Google needs the person's approval for this read, and this message has asked them enough. Don't read more mail; answer with what you have."
	// mailUnapproved is what the transcript keeps of a read that had no
	// approval, whichever of the above the model was told.
	mailUnapproved = "[Google wanted the person's approval for this read and didn't have it, so nothing was read.]"
	// mailAnswered opens an answers turn to Google's questions. It says
	// nothing of what they chose.
	mailAnswered = "[Foundry] The person answered Google's own questions about these reads; each call's result above is what came of it. Go on with their request."
)

// mailInterrupted ends a turn whose answers are gone: an attempt before took
// them, or they waited longer than model.GmailAnswerKept.
const mailInterrupted = "Founder was interrupted before it could finish with your answer. Ask again."

// MailAsk is what Google asks a person about one call of a turn: the call's
// id, Google's name for the tool it made, and the question.
type MailAsk struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
	gmail.Question
}

// sealedMailAsks is what a model.GmailApproval seals.
type sealedMailAsks struct {
	Asks []MailAsk `json:"asks"`
}

// sealMailAsks seals what Google asked in turn turnID.
func sealMailAsks(keys *secretbox.Keyring, turnID string, asks []MailAsk) (model.GmailApproval, error) {
	raw, err := json.Marshal(sealedMailAsks{Asks: asks})
	if err != nil {
		return model.GmailApproval{}, err
	}
	sealed, keyID, err := keys.Seal(raw, model.GmailApprovalContext(turnID))
	if err != nil {
		return model.GmailApproval{}, fmt.Errorf("seal what Google asked: %w", err)
	}
	return model.GmailApproval{TurnID: turnID, Sealed: sealed, KeyID: keyID}, nil
}

// OpenMailAsks opens what Google asked. Its words are Google's, holding what
// someone wrote in an email: for the turn's person alone, as untrusted text.
func OpenMailAsks(keys *secretbox.Keyring, a *model.GmailApproval) ([]MailAsk, error) {
	raw, err := keys.Open(a.Sealed, a.KeyID, model.GmailApprovalContext(a.TurnID))
	if err != nil {
		return nil, fmt.Errorf("open what Google asked in turn %s: %w", a.TurnID, err)
	}
	var out sealedMailAsks
	if json.Unmarshal(raw, &out) != nil || len(out.Asks) == 0 {
		// The decoder's error may quote them.
		return nil, fmt.Errorf("what Google asked in turn %s can't be read", a.TurnID)
	}
	return out.Asks, nil
}

// CheckMailChoices is answers as the person's choices: one for each of asks,
// each one value of its own question's, and no words. An error, for whoever
// sent them, holds none of the question.
func CheckMailChoices(asks []MailAsk, answers []agentquestion.Answer) ([]model.GmailChoice, error) {
	if len(answers) != len(asks) {
		return nil, fmt.Errorf("Google asked %d questions: each is answered once", len(asks))
	}
	out := make([]model.GmailChoice, 0, len(asks))
	for _, ask := range asks {
		i := slices.IndexFunc(answers, func(a agentquestion.Answer) bool { return a.QuestionID == ask.ID })
		switch {
		case i < 0:
			return nil, errors.New("each of Google's questions is answered, by its id")
		case answers[i].Left || answers[i].Text != "" || len(answers[i].Options) != 1 ||
			!slices.ContainsFunc(ask.Choices, func(c gmail.Choice) bool { return c.Value == answers[i].Options[0] }):
			return nil, errors.New("Google's questions are answered with one of the values each offers, and no words")
		}
		out = append(out, model.GmailChoice{CallID: ask.ID, Value: answers[i].Options[0]})
	}
	return out, nil
}

// answeredMail are the turns turn goes on from through its person's answers
// to Google, newest first; none for any other turn. All answer one message.
func answeredMail(ctx context.Context, db Store, turn *model.FoundryAgentTurn) ([]*model.FoundryAgentTurn, error) {
	var out []*model.FoundryAgentTurn
	for at := turn; at.Kind == model.FoundryAgentTurnAnswers && len(out) < maxMailRounds; {
		asking, err := db.GetFoundryAgentTurn(ctx, turn.WorkspaceID, at.Input)
		if err != nil {
			return nil, &Failure{Message: "The questions these answers answer can't be read", Permanent: errors.Is(err, foundrystore.ErrNotFound), Err: err}
		}
		if asking.Asked == nil || !asking.Asked.Gmail {
			break
		}
		out, at = append(out, asking), asking
	}
	return out, nil
}

// goOnFrom makes what the turns answered wrote this turn's own, for this
// attempt alone: their results stay readable, and their calls count toward
// its limits. Their reasoning goes, as after any read of mail.
func (t *turnRun) goOnFrom(answered []*model.FoundryAgentTurn) {
	for i, e := range t.all {
		if slices.ContainsFunc(answered, func(a *model.FoundryAgentTurn) bool { return a.ID == e.turnID }) {
			t.all[i] = entry{turnID: t.turn.ID, msg: unreasoned(e.msg)}
		}
	}
}

// hasLastWords reports whether the turn already has its last words: a stopped
// attempt committed them, so nothing is left to send.
func (t *turnRun) hasLastWords() bool {
	last := t.all[len(t.all)-1]
	return last.msg.Role == llm.Assistant && len(toolUses(last.msg)) == 0 && !saysNothing(last.msg)
}

// sendAnswered makes the calls Google asked about again, each with the
// person's answer, and puts what came back in place of mailAsked, for this
// attempt alone. The reads they refused go first, so Google has every refusal
// before an answer that allows more, and the reads it never asked about last
// (rereads). What would refuse the reads anyway is checked before the answers
// are taken, since they are taken once.
func (t *turnRun) sendAnswered(ctx context.Context) error {
	reader, ok := t.mail.(*mailReader)
	if !ok {
		return &Failure{Message: "Founder can't read your Gmail now, so it couldn't go on with your answer. Ask again in a new chat.", Permanent: true,
			Err: errors.New("mail is no longer offered to the turn")}
	}
	if err := reader.mail.Ready(ctx, t.turn.WorkspaceID, reader.userID, reader.account.ID); err != nil {
		var refusal MailRefusal
		if !errors.As(err, &refusal) {
			return &Failure{Message: "Your Gmail couldn't be read; Helix will retry", Err: err}
		}
		again := gmail.IsKind(refusal.Cause, gmail.KindUnavailable) || gmail.IsKind(refusal.Cause, gmail.KindRateLimited)
		return &Failure{Message: refusal.Message, Permanent: !again, Err: refusal.Cause}
	}
	unkept := t.rereads()
	taken, err := t.r.DB.TakeFoundryGmailApproval(ctx, t.turn.ID, t.r.WorkerID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return ErrLost
	case errors.Is(err, foundrystore.ErrConflict):
		return &Failure{Message: mailInterrupted, Permanent: true, Err: errors.New("the answers to Google were taken before, or waited too long")}
	case err != nil:
		return err
	}
	t.taken = true
	asks, err := OpenMailAsks(t.r.Keys, taken)
	if err != nil {
		return &Failure{Message: mailInterrupted, Permanent: true, Err: err}
	}
	type send struct {
		id     string
		answer gmail.Answer
	}
	var refused, allowed []send
	for _, choice := range taken.Choices {
		i := slices.IndexFunc(asks, func(a MailAsk) bool { return a.ID == choice.CallID })
		if i < 0 {
			return &Failure{Message: mailInterrupted, Permanent: true, Err: errors.New("an answer to Google names no question")}
		}
		if s := (send{id: choice.CallID, answer: asks[i].Answer(choice.Value)}); s.answer.Denies() {
			refused = append(refused, s)
		} else {
			allowed = append(allowed, s)
		}
	}
	reader.refused.Store(len(refused) > 0)
	for _, s := range append(refused, allowed...) {
		if err := t.resend(ctx, s.id, &mailCall{answer: &s.answer}); err != nil {
			return err
		}
	}
	for _, id := range unkept {
		if t.outOfTime() {
			break
		}
		if err := t.resend(ctx, id, &mailCall{again: true}); err != nil {
			return err
		}
	}
	return nil
}

// rereads are the calls of the message so far whose mail Google gave without
// asking, oldest first: the transcript holds mailNotKept in its place, the
// model never read what one in the reply that asked gave, and after a refusal
// it can't read them again itself.
func (t *turnRun) rereads() []string {
	var ids []string
	for _, e := range t.all {
		for _, b := range e.msg.Content {
			if r, ok := b.(llm.ToolResult); ok && e.turnID == t.turn.ID && strings.HasPrefix(r.Content, mailNotKept) {
				ids = append(ids, r.ToolUseID)
			}
		}
	}
	return ids
}

// resend makes the call id again as call, the turn's own step, and puts its
// result in the place of the one the transcript kept.
func (t *turnRun) resend(ctx context.Context, id string, call *mailCall) error {
	for i := len(t.all) - 1; i > 0; i-- {
		uses := toolUses(t.all[i-1].msg)
		at := slices.IndexFunc(uses, func(u llm.ToolUse) bool { return u.ID == id })
		if at < 0 {
			continue
		}
		ran, err := t.run(ctx, uses[at], call)
		if err != nil {
			return err
		}
		results := slices.Clone(t.all[i].msg.Content)
		for j, b := range results {
			if r, ok := b.(llm.ToolResult); ok && r.ToolUseID == id {
				results[j] = ran.result
			}
		}
		t.all[i].msg.Content = results
		return nil
	}
	return &Failure{Message: mailInterrupted, Permanent: true, Err: errors.New("a call Google asked about isn't in the transcript")}
}

// onceTaken is err as an attempt that took the answers ends with it: for good,
// since a retry finds none to go on with, and must promise none. An error of
// the write that ends the turn stays one to retry on: where that write landed
// after all, the next attempt finishes.
func (t *turnRun) onceTaken(err error) error {
	var f *Failure
	if err == nil || !t.taken || t.ending || t.asked || errors.Is(err, ErrLost) || errors.As(err, &f) && f.Permanent {
		return err
	}
	return &Failure{Message: mailInterrupted, Permanent: true, Err: err}
}

// waitOnPerson ends the reply whose calls Google asks about, asks: their
// questions are kept sealed, and results, what the reply's calls returned, as
// the store keeps them, in one write, so a turn that asked has no call left to
// run.
func (t *turnRun) waitOnPerson(ctx context.Context, asks []MailAsk, results llm.Message) error {
	approval, err := sealMailAsks(t.r.Keys, t.turn.ID, asks)
	if err != nil {
		return err
	}
	rows, err := t.rows(results)
	if err != nil {
		return err
	}
	t.ending = true
	switch err := t.r.DB.AskFoundryGmail(ctx, t.r.WorkerID, approval, rows, keepMessages); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return ErrLost
	case err != nil:
		return err
	}
	log.From(ctx).Info("Google asks a person about reads of their mail", "turn", t.turn.ID, "reads", len(asks))
	t.all = append(t.all, entry{turnID: t.turn.ID, msg: results})
	t.asked = true
	return nil
}
