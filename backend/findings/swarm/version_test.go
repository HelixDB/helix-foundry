package swarm

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// pinnedPrompts is the digest of every prompt a version names, by version: an audit row says which words a model was
// given by its version alone (PromptVersion on a candidate, HunterPromptVersion on a hunter's end record), so a version
// must name one set of bytes.
var pinnedPrompts = map[string]string{
	"swarm.v2":  "81ef5634d8a33b6d41ec864e5367f0a743cb88505567e29487f34b59737c3411",
	"hunter.v5": "6d76a88ccac9899d4477f8c41c8a165fd47ebb91dd3e883ded4919ea27dc8434",
}

// promptDigest is a digest of what a lens or a refuter is told before any data: each lens's system prompt and tool
// schemas, and the refuters' guides.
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
	return hex.EncodeToString(h.Sum(nil))
}

// hunterPromptDigest is a digest of what the hunter is told before any data: its system prompt and the `variant` schema.
func hunterPromptDigest() string {
	h := sha256.New()
	part := func(label, s string) { h.Write([]byte(label + "\x00" + s + "\x00")) }
	part("hunter", hunterSystem())
	part("variant", string(variantSchema()))
	return hex.EncodeToString(h.Sum(nil))
}

// A change to any prompt is a change of the version that names it: bump the constant and pin the new digest above.
func TestThePromptVersionNamesTheseBytes(t *testing.T) {
	for _, c := range []struct{ version, got string }{{PromptVersion, promptDigest()}, {HunterPromptVersion, hunterPromptDigest()}} {
		want, pinned := pinnedPrompts[c.version]
		switch {
		case !pinned:
			t.Errorf("no digest is pinned for %s: add %q", c.version, c.got)
		case c.got != want:
			t.Errorf("the prompts changed (digest %s) and the version is still %s: bump it, and pin the new digest", c.got, c.version)
		}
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
