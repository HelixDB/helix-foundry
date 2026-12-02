package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// VersionReads reads an ontology's versions, for what a draft builds on.
type VersionReads interface {
	ListOntologyVersions(ctx context.Context, ontologyID string, limit int) ([]*model.OntologyVersion, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
}

// newestBaseScan bounds how many versions NewestBase reads: an ontology's
// newest, as the site's version list reads them.
const newestBaseScan = 100

// NewestBase is the ontology's newest version a generation may build on
// (ontologyagent.Extendable) numbered above above, nil when none is. It
// reads the versions numbered above above, newest first, each in full,
// until one is a finished draft: usually none or one.
func NewestBase(ctx context.Context, db VersionReads, ontologyID string, above int) (*VersionRef, error) {
	versions, err := db.ListOntologyVersions(ctx, ontologyID, newestBaseScan)
	if err != nil {
		return nil, err
	}
	for _, listed := range versions {
		if listed.Version <= above {
			// Newest first: the rest are older.
			return nil, nil
		}
		v, err := db.GetOntologyVersion(ctx, ontologyID, listed.ID)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
			continue
		case err != nil:
			return nil, err
		}
		if ok, _ := ontologyagent.Extendable(v); ok {
			return &VersionRef{ID: v.ID, Number: v.Version}, nil
		}
	}
	return nil, nil
}

// NewerBase is a version a generate_ontology card's draft could build on
// that is newer than every one its display knew of (its Base, and its
// Newest when it named one), nil when there is none, or the card builds on
// no version, or isn't a generate_ontology card. A version that appeared
// after the card was drawn: its person never saw it, so a run asks again.
func NewerBase(ctx context.Context, db VersionReads, operation string, display json.RawMessage) (*VersionRef, error) {
	if operation != "generate_ontology" {
		return nil, nil
	}
	var d GenerateDisplay
	if err := json.Unmarshal(display, &d); err != nil || d.Base == nil || d.Base.Number <= 0 || d.Ontology.ID == "" {
		return nil, nil
	}
	known := d.Base.Number
	if d.Newest != nil {
		known = max(known, d.Newest.Number)
	}
	return NewestBase(ctx, db, d.Ontology.ID, known)
}

// Pin fixes what a generate_ontology action leaves to be decided when it
// runs, before it is checked and confirmed: with no base_version_id, no
// from_scratch and no sample, the API builds on the ontology's current
// version when it is a finished draft, else starts over, decided when the
// person runs it. A version made current in between would make the draft
// build on another version than the card showed, so Pin decides now: the
// current version as base_version_id when it can be built on, else, when
// one is current that can't be (hand-written, or unfinished), from_scratch,
// as the card says ("Nothing: starts over"); the card, the payload its
// person approves and the run then agree. A first draft (nothing current)
// is left to the default: a version made current before it runs is one it
// then builds on, which keeps more than it drops. Any other action, or a
// target it can't read, is returned as it is: the checks that follow
// refuse what they refuse.
func (c Cards) Pin(ctx context.Context, input integration.FoundryOperationInput) (integration.FoundryOperationInput, error) {
	if !leavesBase(input) {
		return input, nil
	}
	ws, ontologyID, ok := integration.CutFoundryTarget(input.Target, "ontology")
	if !ok || ws != c.WorkspaceID {
		return input, nil
	}
	o, err := c.DB.GetFoundryOntology(ctx, ws, ontologyID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return input, nil
	case err != nil:
		return input, err
	case o.DeletedAt != nil || o.CurrentVersionID == nil:
		return input, nil
	}
	payload := maps.Clone(input.Payload)
	input.Payload = payload
	// Nothing to build on now: it starts over, whatever is made current later.
	startsOver := func() (integration.FoundryOperationInput, error) {
		delete(payload, "base_version_id")
		payload["from_scratch"] = true
		return input, nil
	}
	v, err := c.DB.GetOntologyVersion(ctx, o.ID, *o.CurrentVersionID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return startsOver()
	case err != nil:
		return input, err
	}
	if ok, _ := ontologyagent.Extendable(v); !ok {
		return startsOver()
	}
	delete(payload, "from_scratch")
	payload["base_version_id"] = v.ID
	return input, nil
}

// leavesBase reports whether input is a generate_ontology action that
// leaves its base to the default, written as the payload's schema writes
// it: anything else (a value of another type too) stays as the model wrote
// it, for the checks to refuse.
func leavesBase(input integration.FoundryOperationInput) bool {
	if input.Operation != "generate_ontology" || input.Payload == nil {
		return false
	}
	if base, has := input.Payload["base_version_id"]; has && base != "" {
		return false
	}
	if scratch, has := input.Payload["from_scratch"]; has && scratch != false {
		return false
	}
	sample, has := input.Payload["sample"]
	return !has || sample == ""
}

// pinnedBefore is the payload Pin already fixed for input in one of earlier,
// its turn's actions, nil when it fixed none: an action on the same target
// that is input but for its base, where that base is what Pin decided when
// the card was drawn (the version current then, read from its display; or
// starting over beside a current version that can't be built on; or, with
// nothing current, left to the default). A replayed attempt of the turn
// prepares the same draft again, perhaps after another version was made
// current: pinned afresh it would be another payload, and a second card.
// With the first one's payload it is the action already stored, as any
// replayed action is (actionSink.Record). A base the model named itself,
// other than the version current then, is another draft. A bot's proposal
// keeps no display, so only one left to the default is found.
func (c Cards) pinnedBefore(ctx context.Context, input integration.FoundryOperationInput, earlier []*model.FoundryAgentAction) (map[string]any, error) {
	if !leavesBase(input) {
		return nil, nil
	}
	_, ontologyID, ok := integration.CutFoundryTarget(input.Target, "ontology")
	raw, err := json.Marshal(input.Payload)
	if !ok || err != nil {
		return nil, nil
	}
	asked, ok := draftOf(raw)
	if !ok {
		return nil, nil
	}
	for _, a := range earlier {
		if a.Operation != input.Operation || a.Target != input.Target {
			continue
		}
		var p integration.GenerateOntologyPayload
		if json.Unmarshal(a.Payload, &p) != nil {
			continue
		}
		if stored, ok := draftOf(a.Payload); !ok || stored != asked {
			continue
		}
		var d GenerateDisplay
		// A proposal's display is empty: nothing current, as far as it says.
		_ = json.Unmarshal(a.Display, &d)
		switch {
		case p.BaseVersionID != "":
			if d.Current == nil || d.Current.ID != p.BaseVersionID {
				continue
			}
		case p.FromScratch:
			if d.Current == nil {
				continue
			}
			// Versions don't change: one that can be built on now could
			// then, so the person asked to start over.
			v, err := c.DB.GetOntologyVersion(ctx, ontologyID, d.Current.ID)
			if err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
				return nil, err
			}
			if err == nil {
				if ok, _ := ontologyagent.Extendable(v); ok {
					continue
				}
			}
		case d.Current != nil:
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(a.Payload, &payload); err != nil {
			continue
		}
		return payload, nil
	}
	return nil, nil
}

// draftOf is a generate_ontology payload but for its base, as its canonical
// JSON, to compare two; false for one that isn't the payload's shape.
func draftOf(raw []byte) (string, bool) {
	var p integration.GenerateOntologyPayload
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		return "", false
	}
	p.BaseVersionID, p.FromScratch = "", false
	out, err := json.Marshal(p)
	return string(out), err == nil
}
