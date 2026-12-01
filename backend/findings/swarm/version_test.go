package swarm

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// pinnedPrompts is the digest of every prompt a version names, by version: an audit row says which words a model was
// given by PromptVersion alone, so a version must name one set of bytes.
var pinnedPrompts = map[string]string{
	"swarm.v2": "d1f98dec5cf566c8928d63d6927f0bb6f555f201066d6e2a91588bfc5a16edd5",
}

// promptDigest is a digest of what a model is told before any data: each lens's system prompt and tool schemas, the
// refuters' and the hunter's.
func promptDigest() string {
	h := sha256.New()
	part := func(label, s string) { h.Write([]byte(label + "\x00" + s + "\x00")) }
	g := findings.Goal{ID: "g"}
	for _, l := range []Lens{{Name: "risk"}, {Name: "anomaly"}, {Name: "opportunity"}, {Name: "goal:g", Goal: &g}} {
		part("lens "+l.Name, agentSystem(l, agentLimits))
		part("propose "+l.Name, string(proposeSchema(l)))
		part("hypothesize "+l.Name, string(hypothesizeSchema(l)))
	}
	part("refuter", refuterGuide)
	part("lead refuter", leadRefuterGuide)
	part("hunter", hunterSystem())
	return hex.EncodeToString(h.Sum(nil))
}

// A change to any prompt is a change of PromptVersion: bump the constant and pin the new digest below.
func TestThePromptVersionNamesTheseBytes(t *testing.T) {
	got := promptDigest()
	want, pinned := pinnedPrompts[PromptVersion]
	switch {
	case !pinned:
		t.Fatalf("no digest is pinned for %s: add %q", PromptVersion, got)
	case got != want:
		t.Fatalf("the prompts changed (digest %s) and PromptVersion is still %s: bump it, and pin the new digest", got, PromptVersion)
	}
}

func TestEveryPromptVersionHasItsOwnDigest(t *testing.T) {
	seen := map[string]string{}
	for v, d := range pinnedPrompts {
		if other, dup := seen[d]; dup {
			t.Errorf("%s and %s name the same bytes: a version names a change", v, other)
		}
		seen[d] = v
	}
}
