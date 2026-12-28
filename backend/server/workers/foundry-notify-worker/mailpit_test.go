package foundrynotifyworker

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	localmail "github.com/helixdb/helix-foundry/backend/host/local/mail"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// smtpMail is a self-hosted install's mail in front of a real SMTP server:
// Ada's address from the mailbox, every email through sender.
type smtpMail struct {
	people *mailbox
	sender *localmail.Sender
}

func (m smtpMail) Recipient(ctx context.Context, userID string) (ports.Recipient, error) {
	return m.people.Recipient(ctx, userID)
}

func (m smtpMail) Send(ctx context.Context, to ports.Recipient, e ports.Email) error {
	return m.sender.Send(ctx, to, e)
}

// mailpitMessage is one email Mailpit holds.
type mailpitMessage struct {
	ID      string
	Subject string
	From    struct{ Address, Name string }
	To      []struct{ Address string }
}

func mailpit(t *testing.T, api, method, path string, out any) {
	t.Helper()
	req, err := http.NewRequest(method, api+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("mailpit %s %s: %s", method, path, res.Status)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

// A self-hosted install with SMTP set up sends one email per approved run
// that reached its email step, through a real server (Mailpit), and nothing
// it wasn't asked for. Runs only with FOUNDRY_TEST_SMTP (Mailpit's SMTP
// address, host:port) and FOUNDRY_TEST_MAILPIT (its API, http://host:port).
func TestSelfHostedEmailsThroughMailpit(t *testing.T) {
	addr, api := os.Getenv("FOUNDRY_TEST_SMTP"), strings.TrimRight(os.Getenv("FOUNDRY_TEST_MAILPIT"), "/")
	if addr == "" || api == "" {
		t.Skip("FOUNDRY_TEST_SMTP and FOUNDRY_TEST_MAILPIT name a Mailpit to send to")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := localmail.New(localmail.Config{Host: host, Port: port, TLS: localmail.NoTLS,
		From: "Foundry <foundry@acme.example>", To: "ada@example.com"}, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.Check(context.Background()); err != nil {
		t.Fatalf("Mailpit takes no mail: %v", err)
	}
	mailpit(t, api, http.MethodDelete, "/api/v1/messages", nil)

	// Two runs of Ada's agent reached its email step; a sample follow-up and
	// a reminder wait too, which a self-hosted install never sends.
	box, first := automationNotice(model.FoundryNotifyAutomationRun)
	second := &model.FoundryNotification{ID: "n-2", Kind: model.FoundryNotifyAutomationRun, SubjectID: "subject-2", WorkspaceID: "ws-1",
		UserID: "user-ada", Status: model.FoundryNotificationPending}
	notice := *box.notices["subject-1"]
	run := *notice.Run
	run.ID = "run-2"
	notice.Run = &run
	box.notices["subject-2"] = &notice
	follow := &model.FoundryNotification{ID: "n-3", Kind: model.FoundryNotifySampleFollowUp, SubjectID: "user-ada", WorkspaceID: "ws-1",
		UserID: "user-ada", Status: model.FoundryNotificationPending}
	box.pending = append(box.pending, second, follow)
	box.reminders = []*model.FoundryReminder{scheduledReminder("r-1", "grace@example.com", 0)}

	task := newTask(box, nil)
	task.mail = smtpMail{people: ada(), sender: sender}
	task.selfHosted = true
	for range 3 {
		task.tick(context.Background())
	}
	for _, n := range []*model.FoundryNotification{first, second} {
		if _, ok := box.ended[n.ID].(model.FoundryNotificationDelivered); !ok {
			t.Fatalf("%s ended %#v", n.ID, box.ended[n.ID])
		}
	}
	if _, ok := box.ended[follow.ID].(model.FoundryNotificationSkip); !ok {
		t.Fatalf("the follow-up ended %#v", box.ended[follow.ID])
	}
	if len(box.remindersEnded) != 0 {
		t.Fatalf("reminders claimed: %v", box.remindersEnded)
	}

	var list struct {
		Total    int
		Messages []mailpitMessage
	}
	mailpit(t, api, http.MethodGet, "/api/v1/messages", &list)
	if list.Total != 2 || len(list.Messages) != 2 {
		t.Fatalf("Mailpit holds %d emails, want one per run: %+v", list.Total, list.Messages)
	}
	runs := map[string]bool{}
	for _, m := range list.Messages {
		if m.Subject != "Weekly invoices: Overdue invoices this week" || m.From.Address != "foundry@acme.example" ||
			m.From.Name != "Foundry" || len(m.To) != 1 || m.To[0].Address != "ada@example.com" {
			t.Fatalf("email %+v", m)
		}
		var body struct{ Text, HTML string }
		mailpit(t, api, http.MethodGet, "/api/v1/message/"+m.ID, &body)
		if !strings.HasSuffix(strings.TrimRight(body.Text, "\r\n"), "Foundry") || strings.Contains(body.Text, "Xav") || body.HTML == "" {
			t.Fatalf("email text:\n%s", body.Text)
		}
		for _, id := range []string{"run-1", "run-2"} {
			if strings.Contains(body.Text, fmt.Sprintf("/agents/auto-1/runs/%s?", id)) {
				runs[id] = true
			}
		}
	}
	if len(runs) != 2 {
		t.Fatalf("the emails link runs %v, want each run once", runs)
	}
}
