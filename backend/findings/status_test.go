package findings

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// testdata/status.json is the lifecycle as a plain table; the site's Vitest reads the same file.

type statusJSON struct {
	S         string `json:"s"`
	Option    string `json:"option"`
	ProofHash string `json:"proof_hash"`
	Reason    string `json:"reason"`
	Was       string `json:"was"`
	Measured  *struct {
		MagnitudeAt float64  `json:"magnitude_at"`
		TargetsAt   []string `json:"targets_at"`
	} `json:"measured"`
	Lead *struct {
		Reason    string  `json:"reason"`
		SuccessOn *string `json:"success_on"`
	} `json:"lead"`
}

type eventJSON struct {
	E         string  `json:"e"`
	Strength  string  `json:"strength"`
	Magnitude float64 `json:"magnitude"`
	Targets   []struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	} `json:"targets"`
	SuccessOn *string `json:"success_on"`
	Reason    string  `json:"reason"`
	Option    string  `json:"option"`
	ProofHash string  `json:"proof_hash"`
}

func (s *statusJSON) toStatus(t *testing.T) model.FindingStatus {
	t.Helper()
	if s == nil {
		return nil
	}
	switch s.S {
	case "new":
		return model.FindingNew{}
	case "acknowledged":
		return model.FindingAcknowledged{}
	case "accepted":
		return model.FindingAccepted{Option: s.Option, ProofHash: s.ProofHash}
	case "dismissed":
		if s.Measured != nil {
			return model.FindingDismissed{Why: model.DismissalMeasured{MagnitudeAt: s.Measured.MagnitudeAt, TargetsAt: normalizeStrings(s.Measured.TargetsAt, true)}}
		}
		l := model.DismissalLead{Reason: model.FindingDismissReason(s.Lead.Reason)}
		if s.Lead.SuccessOn != nil {
			d := MustDay(*s.Lead.SuccessOn).Time()
			l.SuccessOn = &d
		}
		return model.FindingDismissed{Why: l}
	case "stale":
		reason, err := model.ParseFindingStaleReason(s.Reason, nil)
		if s.Reason == "not_rechecked" || s.Reason == "data_changed" || s.Reason == "flipped" {
			reason, err = staleWithDetail(s.Reason)
		}
		require.NoError(t, err, s.Reason)
		was := (&statusJSON{S: s.Was, Option: "o1", ProofHash: "h1"}).toStatus(t).(model.FindingOpen)
		return model.FindingStale{Reason: reason, Was: was}
	}
	require.Failf(t, "status", "%q", s.S)
	return nil
}

func staleWithDetail(code string) (model.FindingStaleReason, error) {
	return model.ParseFindingStaleReason(code, json.RawMessage(`{"since":"2026-01-01","claim":"c1","before":"1","after":"2","flip":"f"}`))
}

// normalizeStrings turns the table's plain target ids into what a dismissal stores (TargetRef of an entity_key target).
func normalizeStrings(ids []string, store bool) []string {
	var out []string
	for _, id := range ids {
		out = append(out, TargetRef(Target{ID: id}))
	}
	return out
}

func (e eventJSON) toEvent(t *testing.T) Event {
	t.Helper()
	switch e.E {
	case "seen":
		s := Seen{Magnitude: e.Magnitude}
		if e.Strength == "opens" {
			s.Strength = Opens{}
		} else {
			s.Strength = Keeps{}
		}
		for _, tg := range e.Targets {
			s.Targets = append(s.Targets, Target{ID: tg.ID, Key: TargetKey(tg.Key)})
		}
		if e.SuccessOn != nil {
			d := MustDay(*e.SuccessOn)
			s.SuccessOn = &d
		}
		return s
	case "lost":
		r, err := model.ParseFindingStaleReason(e.Reason, nil)
		if e.Reason == "data_changed" || e.Reason == "flipped" || e.Reason == "not_rechecked" {
			r, err = staleWithDetail(e.Reason)
		}
		require.NoError(t, err)
		return Lost{r}
	case "acknowledge":
		return Acknowledge{}
	case "accept":
		return Accept{Option: e.Option, ProofHash: e.ProofHash}
	case "dismiss":
		d := Dismiss{Magnitude: e.Magnitude}
		if e.Reason != "" {
			r := model.FindingDismissReason(e.Reason)
			d.Reason = &r
		}
		for _, tg := range e.Targets {
			d.Targets = append(d.Targets, Target{ID: tg.ID, Key: TargetKey(tg.Key)})
		}
		if e.SuccessOn != nil {
			day := MustDay(*e.SuccessOn)
			d.SuccessOn = &day
		}
		return d
	case "restore":
		return Restore{}
	}
	require.Failf(t, "event", "%q", e.E)
	return nil
}

func TestNextTable(t *testing.T) {
	raw, err := os.ReadFile("testdata/status.json")
	require.NoError(t, err)
	var table struct {
		Cases []struct {
			Name   string      `json:"name"`
			Kind   string      `json:"kind"`
			From   *statusJSON `json:"from"`
			Event  eventJSON   `json:"event"`
			To     *statusJSON `json:"to"`
			Opened bool        `json:"opened"`
			Error  bool        `json:"error"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &table))
	require.Greater(t, len(table.Cases), 100)
	for _, c := range table.Cases {
		t.Run(c.Name, func(t *testing.T) {
			tr, err := Next(model.FindingKind(c.Kind), c.From.toStatus(t), c.Event.toEvent(t))
			if c.Error {
				require.ErrorIs(t, err, ErrBadTransition)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.To.toStatus(t), tr.To)
			require.Equal(t, c.Opened, tr.Opened, "finding_opened fires on none→New and Dismissed→New only")
		})
	}
}

func TestNextNeverOpensFromStale(t *testing.T) {
	for _, was := range []model.FindingOpen{model.FindingNew{}, model.FindingAcknowledged{}, model.FindingAccepted{Option: "o"}} {
		tr, err := Next(model.FindingDecision, model.FindingStale{Reason: model.StaleTimePassed{}, Was: was}, Seen{Strength: Opens{}})
		require.NoError(t, err)
		require.Equal(t, was, tr.To)
		require.False(t, tr.Opened)
	}
}
