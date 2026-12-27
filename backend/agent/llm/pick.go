package llm

import (
	"errors"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// Effort is how hard a Founder turn's model reasons, as its person picked
// it: a closed set. EffortDefault is no pick: Claude doesn't think, but for
// the models that think at low effort all the same, in Low's room
// (claudeThinkingOf); and a model the OpenAI wires send the knob is sent low
// (bind), as before picks, in no pick's room (8192), not Low's.
type Effort uint8

const (
	EffortDefault Effort = iota
	EffortLow
	EffortMedium
	EffortHigh
)

// String is the effort as the providers' wires name it, "" for no pick.
func (e Effort) String() string {
	switch e {
	case EffortLow:
		return "low"
	case EffortMedium:
		return "medium"
	case EffortHigh:
		return "high"
	default:
		return ""
	}
}

// MaxOutput is the most one call at e may write: a model's reasoning counts
// toward it, so more effort is given more room. Without a pick (a Claude that
// doesn't think, or a model sent no knob) it is what the Assistant's tool check asks for
// (CheckTools), so a model that can't write that much fails the check, not
// every turn.
func (e Effort) MaxOutput() int {
	switch e {
	case EffortLow:
		return 16384
	case EffortMedium:
		return 32768
	case EffortHigh:
		return 65536
	default:
		return 8192
	}
}

// efforts are the efforts a model that takes a pick offers, low to high.
var efforts = []Effort{EffortLow, EffortMedium, EffortHigh}

// Pick is a Founder turn's choice: an offered model by name ("" for the
// setting's ask model) and an effort it offers (EffortDefault for none).
type Pick struct {
	Model  string
	Effort Effort
}

// ErrNotOffered is a pick the setting doesn't offer: a model it doesn't
// list, or an effort the model doesn't take. A setting changed since the
// turn was sent refuses it here too.
var ErrNotOffered = errors.New("llm: the AI setting doesn't offer that model or effort")

// Offer is a model Founder's own worker may run a turn on: priced as the
// setting prices it, or by its catalog row, on the provider of Kind, with
// the efforts it may be picked at (none where it takes no pick).
type Offer struct {
	Model ai.Model
	// Kind is the provider it runs on: the setting's, or one of the
	// default's extras (ai.Resolved.Extras), each a kind of its own.
	Kind    ai.Kind
	Efforts []Effort
	// Default is the setting's ask model, which a turn with no pick runs on.
	Default bool
}

// Offers are the models Founder's own worker may run a turn on, on r: the
// setting's ask model first (Default), its other models, then on Claude,
// OpenAI and Bedrock the catalog's other rows of the kind, each priced by
// its row; Bedrock's only those under the ask model's inference profile
// (global., eu., ... or none), so a pick never moves a turn's data out of
// where the owner chose to run it. Azure OpenAI's deployments, an
// OpenAI-compatible server's, Ollama's and Cohere's models are the owner's
// to name, so only the setting's are offered. Last come the catalog rows of
// each of the default's extras, run on that provider (Kind).
//
// A model offers an effort where its catalog row (its own, or the one it is
// priced as) reasons, its kind's wire here takes one (Claude, the OpenAI
// wires: not Bedrock's Converse, Ollama or Cohere), and the setting's probe
// didn't find the ask model refuses the knob. The probe is the setting's:
// an extra's model offers efforts by its row alone.
func Offers(r ai.Resolved, catalog *ai.Catalog) []Offer {
	kind := r.Settings.Provider.Kind()
	models := []ai.Model{r.Settings.Models.Ask}
	for _, rm := range r.Settings.Models.Each() {
		models = append(models, rm.Model)
	}
	switch kind {
	case ai.KindAnthropic, ai.KindOpenAI, ai.KindBedrock:
		for _, e := range catalog.Rows(kind) {
			if kind != ai.KindBedrock || ai.BedrockProfile(e.Model) == ai.BedrockProfile(r.Settings.Models.Ask.Name) {
				models = append(models, ai.Model{Name: e.Model, Price: ai.PriceTable{}})
			}
		}
	}
	picks := false
	switch kind {
	case ai.KindAnthropic, ai.KindOpenAI, ai.KindAzureOpenAI, ai.KindCompatible:
		picks = reasons(r)
	}
	// Each model once, the first time it comes: the ask model is first, so
	// it is the default.
	var out []Offer
	add := func(m ai.Model, kind ai.Kind, picks bool) {
		if slices.ContainsFunc(out, func(o Offer) bool { return o.Model.Name == m.Name }) {
			return
		}
		offer := Offer{Model: m, Kind: kind, Default: len(out) == 0}
		if row, ok := rowOf(catalog, kind, m); picks && ok && row.Reasoning {
			offer.Efforts = slices.Clone(efforts)
		}
		out = append(out, offer)
	}
	for _, m := range models {
		add(m, kind, picks)
	}
	for _, e := range r.Extras {
		extra := e.Provider.Kind()
		for _, row := range catalog.Rows(extra) {
			add(ai.Model{Name: row.Model, Price: ai.PriceTable{}}, extra, extra.Reasons())
		}
	}
	return out
}

// Offered is pick's offer on r: its model's ("" the ask model's), at an
// effort it offers; ErrNotOffered otherwise.
func Offered(r ai.Resolved, catalog *ai.Catalog, pick Pick) (Offer, error) {
	offers := Offers(r, catalog)
	i := 0
	if pick.Model != "" {
		i = slices.IndexFunc(offers, func(o Offer) bool { return o.Model.Name == pick.Model })
	}
	switch {
	case i < 0:
		return Offer{}, fmt.Errorf("%w: no model %q", ErrNotOffered, pick.Model)
	case pick.Effort != EffortDefault && !slices.Contains(offers[i].Efforts, pick.Effort):
		return Offer{}, fmt.Errorf("%w: %s takes no %s effort", ErrNotOffered, offers[i].Model.Name, pick.Effort)
	}
	return offers[i], nil
}

// rowOf is the catalog row m is priced by on a provider of kind: its own
// (table), or the one it names (table as); none for rates or free.
func rowOf(catalog *ai.Catalog, kind ai.Kind, m ai.Model) (ai.Entry, bool) {
	switch p := m.Price.(type) {
	case ai.PriceTable:
		return catalog.Lookup(kind, m.Name)
	case ai.PriceTableAs:
		return catalog.Lookup(kind, p.Model)
	default:
		return ai.Entry{}, false
	}
}
