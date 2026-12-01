package sample

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ids are a connector's source ids for the sample's tables.
func ids() map[string]string {
	sources := map[string]string{}
	for _, t := range Tables {
		sources[t] = ontologyagent.TableSourceID("conn-acme", t)
	}
	return sources
}

func TestDraft(t *testing.T) {
	sources := ids()
	raw, err := Draft(Acme, sources, "01JSET00000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "{{") {
		t.Fatal("a placeholder is left")
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(raw, &def); err != nil {
		t.Fatal(err)
	}
	if def.Format != string(model.OntologyFormatAgentBundle) {
		t.Fatalf("format %q", def.Format)
	}
	// It loads as an AI draft does, once its generation stores it.
	gen := "gen"
	refusal, err := ontologyagent.LoadRefusal(&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: raw, GenerationID: &gen})
	if err != nil || refusal != "" {
		t.Fatalf("refused: %q %v", refusal, err)
	}
	// Each table is mapped by its source id.
	for _, t2 := range Tables {
		if !strings.Contains(def.MappingsTOML, fmt.Sprintf("source = %q", sources[t2])) {
			t.Errorf("%s is not mapped by its id", t2)
		}
	}
	routes, err := ontologyagent.ParseDocumentRoutes(def.MappingsTOML)
	if err != nil {
		t.Fatal(err)
	}
	// Its documents, in the sample's set, are read.
	if !routes.Routes("01JSET00000000000000000000") {
		t.Error("the sample's set is routed nowhere")
	}
	// Drafted for nothing: it records no spend.
	if def.Usage != (ontologyagent.Usage{}) {
		t.Errorf("usage %+v", def.Usage)
	}
}

// The VC sample drafts as Acme's does: a loadable bundle, each table mapped by its source id, its documents routed.
func TestDraftVC(t *testing.T) {
	sources := map[string]string{}
	for _, name := range VCTables {
		sources[name] = ontologyagent.TableSourceID("conn-vc", name)
	}
	raw, err := Draft(VC, sources, "01JSET00000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(raw, &def); err != nil {
		t.Fatal(err)
	}
	gen := "gen"
	refusal, err := ontologyagent.LoadRefusal(&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: raw, GenerationID: &gen})
	if err != nil || refusal != "" {
		t.Fatalf("refused: %q %v", refusal, err)
	}
	for _, name := range VCTables {
		if !strings.Contains(def.MappingsTOML, fmt.Sprintf("source = %q", sources[name])) {
			t.Errorf("%s is not mapped by its id", name)
		}
	}
	routes, err := ontologyagent.ParseDocumentRoutes(def.MappingsTOML)
	if err != nil || !routes.Routes("01JSET00000000000000000000") {
		t.Errorf("the fund's documents are routed nowhere (%v)", err)
	}
	delete(sources, "deals")
	if _, err := Draft(VC, sources, "set"); err == nil || !strings.Contains(err.Error(), "deals") {
		t.Errorf("a missing table: %v", err)
	}
}

func TestDraftRefuses(t *testing.T) {
	if _, err := Draft("globex", ids(), "set"); err == nil {
		t.Error("another sample was drafted")
	}
	sources := ids()
	delete(sources, "invoices")
	if _, err := Draft(Acme, sources, "set"); err == nil || !strings.Contains(err.Error(), "invoices") {
		t.Errorf("a missing table: %v", err)
	}
}

// Each draft names exactly its sample's tables.
func TestTablesAreTheDraftsTables(t *testing.T) {
	for name, draft := range map[string]string{Acme: acme, VC: vc} {
		named := []string{}
		for _, m := range regexp.MustCompile(`\{\{table:([^{}]+)\}\}`).FindAllStringSubmatch(draft, -1) {
			if !slices.Contains(named, m[1]) {
				named = append(named, m[1])
			}
		}
		slices.Sort(named)
		tables, ok := TablesOf(name)
		if want := slices.Sorted(slices.Values(tables)); !ok || !slices.Equal(named, want) {
			t.Errorf("the %s draft names %v, its tables are %v", name, named, want)
		}
	}
}

func ExampleTablesOf() {
	tables, ok := TablesOf(VC)
	fmt.Println(tables, ok)
	_, ok = TablesOf("globex")
	fmt.Println(ok)
	// Output:
	// [companies crm_companies deals founders funding_rounds partners people] true
	// false
}

func ExampleDraft() {
	raw, _ := Draft(Acme, map[string]string{
		"accounts": "src-accounts", "contacts": "src-contacts", "subscriptions": "src-subscriptions",
		"invoices": "src-invoices", "support_tickets": "src-tickets", "product_usage": "src-usage",
	}, "set-acme")
	var def struct {
		MappingsTOML string `json:"mappings_toml"`
	}
	_ = json.Unmarshal(raw, &def)
	fmt.Println(strings.Split(def.MappingsTOML, "\n")[4])
	// Output: source = "src-accounts"
}

// The sample an agent builds through the MCP is the website's: the same documents and CA bundle
// the site serves, and the names its sample tour gives what it makes.
func TestSampleMatchesTheWebsite(t *testing.T) {
	served, err := os.ReadDir("../../public/samples/acme")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := fs.ReadDir(Documents, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(embedded) != len(served) {
		t.Fatalf("%d documents embedded, %d served", len(embedded), len(served))
	}
	tour, err := os.ReadFile("../../src/web/areas/ontology/sample.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range served {
		want, err := os.ReadFile(filepath.Join("../../public/samples/acme", file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		got, err := fs.ReadFile(Documents, "acme/"+file.Name())
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s differs from the one the website serves (%v)", file.Name(), err)
		}
		if !strings.Contains(string(tour), strconv.Quote(file.Name())) {
			t.Errorf("the sample tour doesn't upload %s", file.Name())
		}
	}
	ca, err := os.ReadFile("../../public/samples/rds-ca.pem")
	if err != nil || string(ca) != RDSCA {
		t.Errorf("RDSCA differs from the website's rds-ca.pem (%v)", err)
	}
	for _, s := range []string{OntologyName, ConnectorName, SetName, SetDescription, Goal, DatabaseName, DatabaseUser, DatabasePassword} {
		if !strings.Contains(string(tour), strconv.Quote(s)) {
			t.Errorf("the sample tour has no %q", s)
		}
	}
	if !strings.Contains(string(tour), fmt.Sprintf("port: %d,", DatabasePort)) {
		t.Errorf("the sample tour's port isn't %d", DatabasePort)
	}
}

// Every document of the sample's has its extraction shipped, recorded on Helix's default
// models, and nothing else is shipped.
func TestExtractions(t *testing.T) {
	docs, err := fs.ReadDir(Documents, "acme")
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := fs.ReadDir(extractions, "acme-extractions")
	if err != nil {
		t.Fatal(err)
	}
	if len(shipped) != len(docs) {
		t.Fatalf("%d extractions shipped for %d documents", len(shipped), len(docs))
	}
	roles, _ := ai.Suggested(ai.KindAnthropic)
	// As the agent names a model it asked: reasoning on, as Helix's default runs it (no probe
	// turned it off).
	models := []string{"anthropic/" + roles.Extract.Name + "@high", "anthropic/" + roles.Verify.Name + "@high"}
	for _, doc := range docs {
		body, err := fs.ReadFile(Documents, "acme/"+doc.Name())
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		raw, ok := Extraction(hex.EncodeToString(sum[:]))
		if !ok {
			t.Errorf("no extraction is shipped for %s", doc.Name())
			continue
		}
		checkArtifact(t, doc.Name(), raw, models)
	}
	if _, ok := Extraction(strings.Repeat("0", 64)); ok {
		t.Error("an extraction is shipped for a document that isn't the sample's")
	}
}

// checkArtifact says raw is an artifact whose every call is a reply of one of models.
func checkArtifact(t *testing.T, name string, raw []byte, models []string) {
	t.Helper()
	var artifact struct {
		Key   string `json:"key"`
		Calls map[string]struct {
			Outcome string `json:"outcome"`
			Model   string `json:"model"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(raw, &artifact); err != nil || artifact.Key == "" || len(artifact.Calls) == 0 {
		t.Errorf("%s's extraction is no artifact with calls (%v)", name, err)
		return
	}
	for key, call := range artifact.Calls {
		if call.Outcome != "reply" || !slices.Contains(models, call.Model) {
			t.Errorf("%s's call %s is a %s of %s, not a reply of %v", name, key, call.Outcome, call.Model, models)
		}
	}
}

// Every memo and press release of the VC fund (tests/findings/vc) has its extraction shipped, recorded on Helix's
// default models, and nothing else is shipped under vc-extractions.
func TestExtractionsVC(t *testing.T) {
	shipped, err := fs.ReadDir(extractions, "vc-extractions")
	if err != nil {
		t.Fatal(err)
	}
	roles, _ := ai.Suggested(ai.KindAnthropic)
	models := []string{"anthropic/" + roles.Extract.Name + "@high", "anthropic/" + roles.Verify.Name + "@high"}
	docs := 0
	for _, dir := range []string{"memos", "press"} {
		files, err := os.ReadDir("../../tests/findings/vc/" + dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			body, err := os.ReadFile("../../tests/findings/vc/" + dir + "/" + f.Name())
			if err != nil {
				t.Fatal(err)
			}
			docs++
			sum := sha256.Sum256(body)
			raw, ok := Extraction(hex.EncodeToString(sum[:]))
			if !ok || !Shipped(hex.EncodeToString(sum[:])) {
				t.Errorf("no extraction is shipped for %s/%s", dir, f.Name())
				continue
			}
			checkArtifact(t, dir+"/"+f.Name(), raw, models)
		}
	}
	if len(shipped) != docs {
		t.Errorf("%d extractions shipped for %d documents", len(shipped), docs)
	}
	if Shipped(strings.Repeat("0", 64)) {
		t.Error("an extraction is shipped for a document that isn't the sample's")
	}
}

// The VC fixture's anchor is the sample's.
func TestAnchorDateVC(t *testing.T) {
	script, err := os.ReadFile("../../scripts/vc-fund.mjs")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`const ANCHOR = "(\d{4}-\d{2}-\d{2})";`).FindSubmatch(script)
	if m == nil || string(m[1]) != AnchorDate {
		t.Fatalf("scripts/vc-fund.mjs ANCHOR = %q, AnchorDate = %s", m, AnchorDate)
	}
}

// The anchor day is the day the generator makes the data as of, and the one
// the description says.
func TestAnchorDate(t *testing.T) {
	script, err := os.ReadFile("../../scripts/sample-company.mjs")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`const TODAY = "(\d{4}-\d{2}-\d{2})";`).FindSubmatch(script)
	if m == nil || string(m[1]) != AnchorDate {
		t.Fatalf("scripts/sample-company.mjs TODAY = %q, AnchorDate = %s", m, AnchorDate)
	}
	day, err := time.Parse(time.DateOnly, AnchorDate)
	if err != nil {
		t.Fatal(err)
	}
	if want := day.Format("2 January 2006"); !strings.Contains(SetDescription, "as of "+want) {
		t.Fatalf("SetDescription does not say it is as of %s: %s", want, SetDescription)
	}
}

type generations struct {
	list []*model.OntologyGeneration
	err  error
}

func (g generations) ListOntologyGenerations(context.Context, string, int) ([]*model.OntologyGeneration, error) {
	return g.list, g.err
}

func TestAskedAt(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 14, 5, 0, 0, time.UTC)
	anchor := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	drafted := func(status model.OntologyGenerationStatus, sample string, asOf ...string) *model.OntologyGeneration {
		return &model.OntologyGeneration{Status: status, Input: model.OntologyGenerationInput{Sample: sample, AsOf: strings.Join(asOf, "")}}
	}
	for name, tc := range map[string]struct {
		list []*model.OntologyGeneration
		want time.Time
	}{
		"no generations":                {nil, now},
		"an AI draft":                   {[]*model.OntologyGeneration{drafted(model.OntologyGenerationSucceeded, "")}, now},
		"the sample's, stored":          {[]*model.OntologyGeneration{drafted(model.OntologyGenerationSucceeded, Acme)}, anchor},
		"the sample's under revisions":  {[]*model.OntologyGeneration{drafted(model.OntologyGenerationSucceeded, ""), drafted(model.OntologyGenerationSucceeded, Acme)}, anchor},
		"the VC sample's, stored":       {[]*model.OntologyGeneration{drafted(model.OntologyGenerationSucceeded, VC)}, anchor},
		"the sample's, asked a week on": {[]*model.OntologyGeneration{drafted(model.OntologyGenerationSucceeded, Acme, "2026-11-03"), drafted(model.OntologyGenerationSucceeded, Acme)}, time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)},
		"the sample's, never stored":    {[]*model.OntologyGeneration{drafted(model.OntologyGenerationFailed, Acme), drafted(model.OntologyGenerationCancelled, Acme)}, now},
		"another sample's name":         {[]*model.OntologyGeneration{drafted(model.OntologyGenerationSucceeded, "globex")}, now},
	} {
		got, err := AskedAt(ctx, generations{list: tc.list}, "ont-1", now)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, tc.want)
		}
	}
	if _, err := AskedAt(ctx, generations{err: errors.New("db down")}, "ont-1", now); err == nil {
		t.Error("a list that failed was taken for no sample")
	}
}

func TestAsOfDay(t *testing.T) {
	for asOf, want := range map[string]string{"": AnchorDate, AnchorDate: AnchorDate, "2026-11-03": "2026-11-03"} {
		got, err := AsOfDay(asOf)
		if err != nil || got.Format(time.DateOnly) != want {
			t.Errorf("AsOfDay(%q) = %v, %v; want %s", asOf, got, err, want)
		}
	}
	for _, asOf := range []string{"2026-10-26", "2026-11-3", "tomorrow", "2026-02-30"} {
		if _, err := AsOfDay(asOf); err == nil {
			t.Errorf("AsOfDay(%q) was taken", asOf)
		}
	}
}

func TestCheckAsOf(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 5, 0, 0, time.UTC)
	for _, asOf := range []string{"", AnchorDate, "2026-11-03", "2026-12-03"} {
		if err := CheckAsOf(asOf, now); err != nil {
			t.Errorf("CheckAsOf(%q) = %v", asOf, err)
		}
	}
	for _, asOf := range []string{"2026-12-04", "2099-01-01", "2026-10-26", "tomorrow"} {
		if err := CheckAsOf(asOf, now); err == nil {
			t.Errorf("CheckAsOf(%q) was taken", asOf)
		}
	}
}

// A sample ontology is asked on its anchor day, any other as it is asked.
func ExampleAskedAt() {
	now := time.Date(2026, 12, 3, 14, 5, 0, 0, time.UTC)
	stored := generations{list: []*model.OntologyGeneration{{
		Status: model.OntologyGenerationSucceeded, Input: model.OntologyGenerationInput{Sample: Acme},
	}}}
	at, _ := AskedAt(context.Background(), stored, "ont-sample", now)
	fmt.Println(at.Format(time.DateOnly))
	at, _ = AskedAt(context.Background(), generations{}, "ont-own", now)
	fmt.Println(at.Format(time.DateOnly))
	// Output:
	// 2026-10-27
	// 2026-12-03
}

// A shipped document belongs to the sample it was recorded for, and a document that is none's belongs to none.
func TestOfDocument(t *testing.T) {
	acme, err := os.ReadFile("acme/Pinecrest QBR 2026-09-15.md")
	if err != nil {
		t.Fatal(err)
	}
	vcMemo, err := os.ReadFile("../../tests/findings/vc/memos/adragate-sample-software.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		body []byte
		want string
	}{{"an Acme document", acme, Acme}, {"a VC memo", vcMemo, VC}} {
		sum := sha256.Sum256(c.body)
		if got, ok := OfDocument(hex.EncodeToString(sum[:])); !ok || got != c.want {
			t.Errorf("OfDocument(%s) = %q, %v, want %q", c.name, got, ok, c.want)
		}
	}
	if got, ok := OfDocument(strings.Repeat("0", 64)); ok || got != "" {
		t.Errorf("OfDocument(another document) = %q, %v", got, ok)
	}
	// every shipped extraction names one of the samples
	for sum := range extractionsBySHA() {
		if got, ok := OfDocument(sum); !ok || (got != Acme && got != VC) {
			t.Errorf("OfDocument(%s) = %q, %v", sum, got, ok)
		}
	}
}

// An ontology is the sample of its newest generation that stored a sample's draft and succeeded.
func TestOf(t *testing.T) {
	gen := func(sample string, status model.OntologyGenerationStatus) *model.OntologyGeneration {
		return &model.OntologyGeneration{Status: status, Input: model.OntologyGenerationInput{Sample: sample}}
	}
	ok := model.OntologyGenerationSucceeded
	for _, c := range []struct {
		name string
		list []*model.OntologyGeneration
		want string
	}{
		{"none", nil, ""},
		{"its own drafts", []*model.OntologyGeneration{gen("", ok)}, ""},
		{"an Acme draft", []*model.OntologyGeneration{gen("", ok), gen(Acme, ok)}, Acme},
		{"a VC draft", []*model.OntologyGeneration{gen(VC, ok)}, VC},
		{"the newest of two", []*model.OntologyGeneration{gen(VC, ok), gen(Acme, ok)}, VC},
		{"a sample draft that failed", []*model.OntologyGeneration{gen(VC, model.OntologyGenerationFailed), gen(Acme, ok)}, Acme},
		{"a name no sample has", []*model.OntologyGeneration{gen("globex", ok)}, ""},
	} {
		if got := Of(c.list); got != c.want {
			t.Errorf("Of(%s) = %q, want %q", c.name, got, c.want)
		}
	}
}
