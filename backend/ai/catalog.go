package ai

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	protoschemas "github.com/helixdb/helix-foundry/backend/pb/proto"
)

// Entry is one model the agent prices by table: its rates in nano-USD per
// token, which the agent's meter charges and the settings page shows,
// whether it reasons (its effort may be picked) and the most one of its
// calls may write (0 where the row doesn't say).
type Entry struct {
	Kind      Kind   `json:"kind"`
	Model     string `json:"model"`
	Input     uint64 `json:"input"`
	Output    uint64 `json:"output"`
	CacheRead uint64 `json:"cache_read"`
	Reasoning bool   `json:"reasoning"`
	MaxOutput int    `json:"max_output"`
}

type catalogKey struct {
	kind  Kind
	model string
}

// Catalog is the agent's price table (catalog.json, vendored with its
// contract): a model priced "table" must be in it, or the agent refuses its
// calls as unpriced. Saving such a model is refused first.
type Catalog struct {
	entries map[catalogKey]Entry
	// rows are the entries in the table's order.
	rows []Entry
}

// ParseCatalog reads catalog.json, {"models": [...]}: entries each of a
// known kind and a model with an output rate. Fields the Go side doesn't use
// (cache writes, limits, sources) are ignored.
func ParseCatalog(raw []byte) (*Catalog, error) {
	var doc struct {
		Models *[]Entry `json:"models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("ai catalog: %w", err)
	}
	if doc.Models == nil {
		return nil, fmt.Errorf("ai catalog: no models")
	}
	c := &Catalog{entries: make(map[catalogKey]Entry, len(*doc.Models))}
	for _, e := range *doc.Models {
		if _, err := ParseKind(string(e.Kind)); err != nil {
			return nil, fmt.Errorf("ai catalog: %w", err)
		}
		if rowsOf(e.Kind) != e.Kind {
			return nil, fmt.Errorf("ai catalog: %s is priced from %s's rows and has none of its own", e.Kind, rowsOf(e.Kind))
		}
		if ModelName(e.Model) != nil || e.Output == 0 {
			return nil, fmt.Errorf("ai catalog: a %s entry has no model name or output rate", e.Kind)
		}
		key := catalogKey{e.Kind, e.Model}
		if _, ok := c.entries[key]; ok {
			return nil, fmt.Errorf("ai catalog: %s %s is listed twice", e.Kind, e.Model)
		}
		c.entries[key] = e
		c.rows = append(c.rows, e)
	}
	return c, nil
}

// Rows are kind's own rows, in the table's order: none for a kind priced
// from another's (Azure OpenAI's deployments, named by their owner).
func (c *Catalog) Rows(kind Kind) []Entry {
	if c == nil {
		return nil
	}
	var out []Entry
	for _, e := range c.rows {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

var vendoredCatalog = sync.OnceValues(func() (*Catalog, error) { return ParseCatalog(protoschemas.OntologyAgentCatalog) })

// VendoredCatalog is the catalog of the agent contract this backend speaks.
func VendoredCatalog() (*Catalog, error) { return vendoredCatalog() }

// bedrockProfiles are the prefixes of Bedrock's global and geographic
// inference profiles, in the agent's order: a profile's id without a row of
// its own is priced as the model it runs, the id past its prefix. GovCloud's
// us-gov. costs more than any row, so it is none of them.
var bedrockProfiles = []string{"global.", "us.", "eu.", "apac.", "au.", "jp.", "ca."}

// rowsOf is the kind whose rows price kind's models, as the agent's catalog
// reads them: an Azure deployment runs an OpenAI model, at OpenAI's rates.
func rowsOf(kind Kind) Kind {
	if kind == KindAzureOpenAI {
		return KindOpenAI
	}
	return kind
}

// BedrockProfile is the inference profile prefix a Bedrock model id starts
// with (global., us., ...), or "" for a model called in its region.
//
//	BedrockProfile("global.anthropic.claude-opus-5-5") // "global."
//	BedrockProfile("anthropic.claude-opus-5-5")        // ""
func BedrockProfile(model string) string {
	for _, prefix := range bedrockProfiles {
		if strings.HasPrefix(model, prefix) {
			return prefix
		}
	}
	return ""
}

// Lookup is the entry for kind's model: on Azure OpenAI, the OpenAI model's.
// On Bedrock, an inference profile's id with no row of its own is looked up
// once more without its prefix, as the agent's catalog::find does.
func (c *Catalog) Lookup(kind Kind, model string) (Entry, bool) {
	kind = rowsOf(kind)
	if e, ok := c.entries[catalogKey{kind, model}]; ok {
		return e, true
	}
	if kind == KindBedrock {
		for _, prefix := range bedrockProfiles {
			if rest, ok := strings.CutPrefix(model, prefix); ok {
				e, found := c.entries[catalogKey{kind, rest}]
				return e, found
			}
		}
	}
	return Entry{}, false
}

// Dearest is the row of kind's that costs most, by its output rate, then
// its input rate, then the first name; false for a kind with no rows. On
// Azure OpenAI, the dearest OpenAI model's.
func (c *Catalog) Dearest(kind Kind) (Entry, bool) {
	kind = rowsOf(kind)
	var out Entry
	for key, e := range c.entries {
		if key.kind != kind {
			continue
		}
		if out.Model == "" || cmp.Or(cmp.Compare(out.Output, e.Output), cmp.Compare(out.Input, e.Input), cmp.Compare(e.Model, out.Model)) < 0 {
			out = e
		}
	}
	return out, out.Model != ""
}

// Rates are what the agent's meter charges m of kind's tokens at: its
// row's, the row's it is priced as, or the owner's. A model no row names is
// charged as the dearest of its kind, as the agent does.
func (c *Catalog) Rates(kind Kind, m Model) ontologyagent.Rates {
	name := m.Name
	switch p := m.Price.(type) {
	case PriceRates:
		return ontologyagent.Rates{Input: p.Input, Output: p.Output}
	case PriceFree:
		return ontologyagent.Rates{}
	case PriceTableAs:
		name = p.Model
	}
	row, ok := c.Lookup(kind, name)
	if !ok {
		row, _ = c.Dearest(kind)
	}
	return ontologyagent.Rates{Input: row.Input, Output: row.Output}
}

// Unpriced are the roles whose model is priced by a catalog row the catalog
// lacks: "table" for its own name, "table_as" for the one it names.
func (c *Catalog) Unpriced(s Settings) []Role {
	var out []Role
	for _, rm := range s.Models.Each() {
		name := rm.Model.Name
		switch p := rm.Model.Price.(type) {
		case PriceTableAs:
			name = p.Model
		case PriceTable:
		default:
			continue
		}
		if _, ok := c.Lookup(s.Provider.Kind(), name); !ok {
			out = append(out, rm.Role)
		}
	}
	return out
}

// Suggested are the models a kind's settings start from, each priced from
// the catalog; false for a kind whose owner names every model, as Azure's
// deployments are. Claude's are the ones Helix's Claude runs; OpenAI's run
// Sol where Claude runs Opus and Sonnet, and Luna where it runs Haiku.
// Bedrock's are the same Claude models through global inference profiles,
// which cost Anthropic's list price, under one region's or a geographic
// profile's.
func Suggested(kind Kind) (Roles, bool) {
	switch kind {
	case KindAnthropic:
		return Roles{
			Draft:   Model{Name: "claude-opus-5-5", Price: PriceTable{}},
			Ask:     Model{Name: "claude-sonnet-5-5", Price: PriceTable{}},
			Extract: Model{Name: "claude-haiku-5-5", Price: PriceTable{}},
			Verify:  Model{Name: "claude-sonnet-5-5", Price: PriceTable{}},
		}, true
	case KindOpenAI:
		return Roles{
			Draft:   Model{Name: "gpt-6.1-sol", Price: PriceTable{}},
			Ask:     Model{Name: "gpt-6.1-sol", Price: PriceTable{}},
			Extract: Model{Name: "gpt-6-luna", Price: PriceTable{}},
			Verify:  Model{Name: "gpt-6.1-sol", Price: PriceTable{}},
		}, true
	case KindBedrock:
		return Roles{
			Draft:   Model{Name: "global.anthropic.claude-opus-5-5", Price: PriceTable{}},
			Ask:     Model{Name: "global.anthropic.claude-sonnet-5-5", Price: PriceTable{}},
			Extract: Model{Name: "global.anthropic.claude-haiku-5-5", Price: PriceTable{}},
			Verify:  Model{Name: "global.anthropic.claude-sonnet-5-5", Price: PriceTable{}},
		}, true
	default:
		return Roles{}, false
	}
}
