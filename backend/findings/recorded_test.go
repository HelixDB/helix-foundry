package findings

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

var recordedRead = json.RawMessage(`{"query":{"start":{"type":"Invoice"},"return":{"count":{"distinct_at":0}}}}`)

func countOf(n int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"kind":"query","result":{"kind":"count","count":%d}}`, n))
}

// openChange is an open detector change finding that recorded the count n of recordedRead on load id, asked on day.
func openChange(t testing.TB, n int, id string, day Day) Stored {
	t.Helper()
	at := AtRecorded{Stamp{LoadID: id, VersionID: "v1", State: LoadState{LoadID: id, Rev: 3}, AskedOn: day}}
	ev, err := NewEvidence("e1", recordedRead, at, countOf(n))
	require.NoError(t, err)
	return Stored{Kind: model.FindingChange, Origin: model.OriginDetector, Status: model.FindingNew{}, Proof: Proof{Evidence: []Evidence{ev}}}
}

// The key an open change finding recorded takes its recorded answer and stamp as the baseline, under the fields of
// the measure the run holds for it.
func ExampleRecordedBaselines() {
	now := map[string]Measure{"count|Invoice": {Key: "count|Invoice", Basis: "b", Read: recordedRead, Outcome: Answered{Answer: countOf(600)},
		State: LoadState{LoadID: "L2", Rev: 9}, VersionID: "v1", AskedOn: MustDay("2026-10-27")}}
	open := []Stored{{Kind: model.FindingChange, Origin: model.OriginDetector, Status: model.FindingNew{}, Proof: Proof{Evidence: []Evidence{
		mustEvidence(AtRecorded{Stamp{LoadID: "L1", VersionID: "v1", State: LoadState{LoadID: "L1", Rev: 3}, AskedOn: MustDay("2026-10-20")}}, countOf(400)),
	}}}}
	b := RecordedBaselines(open, now)["count|Invoice"]
	a, _ := b.Answer()
	n, _ := a.Count()
	fmt.Println(n, b.State.LoadID, b.AskedOn, b.Basis)
	// Output: 400 L1 2026-10-20 b
}

func mustEvidence(at ReadAt, answer json.RawMessage) Evidence {
	ev, err := NewEvidence("e1", recordedRead, at, answer)
	if err != nil {
		panic(err)
	}
	return ev
}

func TestRecordedBaselines(t *testing.T) {
	now := map[string]Measure{
		"count|Invoice": {Key: "count|Invoice", Family: model.FamilyVolume, Types: []string{"Invoice"}, Basis: "b", Read: recordedRead, TimeDep: true,
			Outcome: Answered{Answer: countOf(600)}, State: LoadState{LoadID: "L9", Rev: 1}, VersionID: "v1", AskedOn: MustDay("2026-10-27")},
		"count|Other": {Key: "count|Other", Read: json.RawMessage(`{"query":{"start":{"type":"Other"}}}`)},
	}
	count := func(m map[string]Measure, key string) int {
		a, ok := m[key].Answer()
		require.True(t, ok)
		n, err := a.Count()
		require.NoError(t, err)
		return int(n)
	}
	day := MustDay("2026-10-20")

	t.Run("the oldest record of a read wins, in either order", func(t *testing.T) {
		older, newer := openChange(t, 400, "L1", day), openChange(t, 500, "L2", day.Add(3))
		for _, open := range [][]Stored{{older, newer}, {newer, older}} {
			got := RecordedBaselines(open, now)
			require.Equal(t, 400, count(got, "count|Invoice"))
			b := got["count|Invoice"]
			require.Equal(t, LoadState{LoadID: "L1", Rev: 3}, b.State)
			require.Equal(t, day, b.AskedOn)
			require.Equal(t, "v1", b.VersionID)
			require.Equal(t, model.FamilyVolume, b.Family, "the key's own fields stay")
			require.Equal(t, "b", b.Basis)
			require.True(t, b.TimeDep)
		}
	})
	t.Run("a tie in day is told by load", func(t *testing.T) {
		a, b := openChange(t, 400, "L1", day), openChange(t, 500, "L2", day)
		require.Equal(t, 400, count(RecordedBaselines([]Stored{b, a}, now), "count|Invoice"))
	})
	t.Run("only an open detector change holds", func(t *testing.T) {
		for name, mut := range map[string]func(*Stored){
			"an insight":      func(f *Stored) { f.Kind = model.FindingInsight },
			"an agent's":      func(f *Stored) { f.Origin = model.OriginAgent },
			"a stale one":     func(f *Stored) { f.Status = model.FindingStale{} },
			"a dismissed one": func(f *Stored) { f.Status = model.FindingDismissed{} },
		} {
			f := openChange(t, 400, "L1", day)
			mut(&f)
			require.Empty(t, RecordedBaselines([]Stored{f}, now), name)
		}
	})
	t.Run("a live read, or a read the run did not measure, holds nothing", func(t *testing.T) {
		live := openChange(t, 400, "L1", day)
		live.Proof.Evidence[0].At = AtLive{Stamp{LoadID: "L1"}}
		require.Empty(t, RecordedBaselines([]Stored{live}, now))
		require.Empty(t, RecordedBaselines([]Stored{openChange(t, 400, "L1", day)}, map[string]Measure{}))
	})
}
