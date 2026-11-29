package findings

import (
	"cmp"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// RecordedBaselines are the baselines the open change findings hold against ("as recorded <date>, load vN", plan
// §7). A change that opened stays true while the data is still where it moved to, however many loads read it
// since: the newest measure on another load state is the same data after one more load, so comparing with it would
// end the finding as not refound at the next load. Detection therefore compares a key with the answer an open
// finding recorded, until the finding is no longer open.
//
// open are the findings under re-check and now this run's measures by key. Each Recorded evidence of a detector
// change's proof, whose read is one of now's, makes that key's baseline: the recorded answer and stamp under the key,
// family, types, basis and time dependence of the measure now holds. The proof keeps no basis, so the current one is
// taken; the source-change guard compares the stamp's version, and a mapping that moved is a version that moved.
// Where several findings recorded the same read the oldest stamp is the baseline. A baseline older than
// MaxBaselineAge, or on a type whose source changed, is refused by detection as any baseline is.
func RecordedBaselines(open []Stored, now map[string]Measure) map[string]Measure {
	byRead := map[string]string{}
	for key, m := range now {
		if rk, err := ReadKey(m.Read); err == nil {
			byRead[rk] = key
		}
	}
	out := map[string]Measure{}
	for _, f := range open {
		if !f.Open() || f.Kind != model.FindingChange || f.Origin != model.OriginDetector {
			continue
		}
		for _, ev := range f.Proof.Evidence {
			at, recorded := ev.At.(AtRecorded)
			if !recorded {
				continue
			}
			rk, err := ReadKey(ev.Read)
			if err != nil {
				continue
			}
			key, ok := byRead[rk]
			if !ok {
				continue
			}
			if held, ok := out[key]; ok && !olderStamp(at.Stamp, Stamp{VersionID: held.VersionID, State: held.State, AskedOn: held.AskedOn}) {
				continue
			}
			b := now[key]
			b.Outcome = Answered{Answer: ev.Answer, Unfilled: ev.Unfilled}
			b.State, b.VersionID, b.AskedOn = at.State, at.VersionID, at.AskedOn
			out[key] = b
		}
	}
	return out
}

// olderStamp says a was asked before b (a tie is told by load, so the choice does not depend on the order).
func olderStamp(a, b Stamp) bool {
	return cmp.Or(cmp.Compare(a.AskedOn, b.AskedOn), strings.Compare(a.State.LoadID, b.State.LoadID), cmp.Compare(a.State.Rev, b.State.Rev)) < 0
}
