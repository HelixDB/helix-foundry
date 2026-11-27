package findings

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// replayer answers each read by its key at a day: what the engine would say there and then.
func replayer(t *testing.T, byDay map[Day]map[string]json.RawMessage, asked *[]Day) OutcomeReplayer {
	return func(read json.RawMessage, day Day) (Outcome, error) {
		k, err := ReadKey(read)
		require.NoError(t, err)
		if asked != nil {
			*asked = append(*asked, day)
		}
		a, ok := byDay[day][k]
		if !ok {
			return nil, errors.New("no answer for " + k)
		}
		return Answered{Answer: a}, nil
	}
}

func TestCheckAgent(t *testing.T) {
	c, _ := volumeCase(t)
	st := storedOf(c, model.FindingInsight)
	var key string
	for _, ev := range c.Proof.Evidence {
		if _, live := ev.At.(AtLive); live {
			key, _ = ReadKey(ev.Read)
		}
	}
	at := func(day Day, n int) map[Day]map[string]json.RawMessage {
		return map[Day]map[string]json.RawMessage{day: {key: countAnswer(n)}}
	}
	t.Run("a claim that holds is seen with a fresh proof", func(t *testing.T) {
		var asked []Day
		rec, err := CheckAgent(st, today, replayer(t, at(today, 565), &asked))
		require.NoError(t, err)
		require.IsType(t, Seen{}, rec.Event)
		require.Equal(t, []Day{today}, asked, "one read, today")
		require.Equal(t, NumInt(565), rec.Proof.Evidence[1].Resolved["/result/count"])
	})
	t.Run("a claim that fails on a read made today is the data's change", func(t *testing.T) {
		rec, err := CheckAgent(st, today, replayer(t, at(today, 420), nil))
		require.NoError(t, err)
		require.IsType(t, model.StaleDataChanged{}, rec.Event.(Lost).Reason)
	})
	t.Run("a read first made on another day is read again there when the claim fails", func(t *testing.T) {
		tomorrow := today.Add(1)
		day := map[Day]map[string]json.RawMessage{tomorrow: {key: countAnswer(420)}, today: {key: countAnswer(560)}}
		var asked []Day
		rec, err := CheckAgent(st, tomorrow, replayer(t, day, &asked))
		require.NoError(t, err)
		require.Equal(t, Lost{model.StaleTimePassed{}}, rec.Event, "it held then, not now")
		require.Equal(t, []Day{tomorrow, today}, asked)
		day[today][key] = countAnswer(415)
		rec, err = CheckAgent(st, tomorrow, replayer(t, day, nil))
		require.NoError(t, err)
		require.IsType(t, model.StaleDataChanged{}, rec.Event.(Lost).Reason, "false then too")
	})
	t.Run("the caller's own TimeDep map is left alone", func(t *testing.T) {
		own := map[EvidenceID]bool{}
		st := st
		st.TimeDep = own
		_, err := CheckAgent(st, today.Add(1), replayer(t, map[Day]map[string]json.RawMessage{today.Add(1): {key: countAnswer(565)}}, nil))
		require.NoError(t, err)
		require.Empty(t, own)
		st.TimeDep = nil
		_, err = CheckAgent(st, today, replayer(t, at(today, 565), nil))
		require.NoError(t, err, "a nil map is as good")
	})
	t.Run("a read that ends the check", func(t *testing.T) {
		_, err := CheckAgent(st, today, func(json.RawMessage, Day) (Outcome, error) { return nil, errors.New("paused") })
		require.EqualError(t, err, "paused")
		tomorrow := today.Add(1)
		day := map[Day]map[string]json.RawMessage{tomorrow: {key: countAnswer(420)}}
		_, err = CheckAgent(st, tomorrow, replayer(t, day, nil))
		require.Error(t, err, "the original day's read could not be made")
	})
	t.Run("a failed read keeps the finding", func(t *testing.T) {
		rec, err := CheckAgent(st, today, func(json.RawMessage, Day) (Outcome, error) { return Failed{Code: "budget"}, nil })
		require.NoError(t, err)
		require.Nil(t, rec.Event)
		require.Equal(t, 1, rec.Failures)
	})
	t.Run("a decision whose premise is gone is flipped", func(t *testing.T) {
		d, _ := decisionCase(t)
		sd := storedOf(d, model.FindingDecision)
		keys := map[string]json.RawMessage{}
		for _, ev := range d.Proof.Evidence {
			if _, live := ev.At.(AtLive); live {
				k, _ := ReadKey(ev.Read)
				keys[k] = ev.Answer
			}
		}
		same := map[Day]map[string]json.RawMessage{today: keys}
		rec, err := CheckAgent(sd, today, replayer(t, same, nil))
		require.NoError(t, err)
		require.IsType(t, Seen{}, rec.Event, "everything as it was")

		var impactKey string
		for _, f := range d.Body.(Decision).Flips {
			if rf, ok := f.(RemovalFlip); ok {
				read, err := ImpactRead(rf.Change, rf.Pred)
				require.NoError(t, err)
				impactKey, _ = ReadKey(read)
			}
		}
		require.Contains(t, keys, impactKey)
		gone := map[string]json.RawMessage{}
		for k, v := range keys {
			gone[k] = v
		}
		gone[impactKey] = json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[]}`)
		rec, err = CheckAgent(sd, today, replayer(t, map[Day]map[string]json.RawMessage{today: gone}, nil))
		require.NoError(t, err)
		require.Equal(t, Lost{model.StaleFlipped{Flip: "premise of late_payer"}}, rec.Event)
		require.Nil(t, rec.Proof)
	})
}
