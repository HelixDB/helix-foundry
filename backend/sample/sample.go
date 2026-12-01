// Package sample is Foundry's sample company, Acme Corp: the draft a
// generation stores in place of the AI's when it drafts from the sample
// (GenerateOntology's sample), so a new workspace sees a ready ontology at
// once. A local install serves Acme Corp's tables from its acme-db
// (local/compose.yaml), which the site connects as a PostgreSQL connector,
// and uploads its documents into a set. The draft names each table by its
// source id, which differs with every connector, so acme.json holds
// {{table:<name>}} and {{set}} in their place.
//
// acme.json is an AI draft of those tables and documents, from the
// sample's goal, written once and kept: draft it again on a stack whose
// engine serves the vendored contract, then put the placeholders back for
// the ids. Its documents' extraction is shipped too (Extraction), so a load
// of the sample replays it rather than asking the model again.
package sample

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The samples a generation can draft from: Acme, which a new workspace is offered, and VC, the venture fund of the
// findings evaluation (tests/findings/vc, scripts/vc-fund.mjs), drafted the same way so that its ontology is asked on
// the same day.
const (
	Acme = "acme"
	VC   = "vc"
)

// What the website's sample tour makes (src/web/areas/ontology/sample.ts, SAMPLE), by the same
// names, so the website knows an agent's sample as its own (the ontology by its name, the set by
// its name and no connector): sample_test.go checks that they match.
const (
	OntologyName   = "Acme Corp customers"
	ConnectorName  = "Acme Corp"
	SetName        = "Acme Corp sample"
	SetDescription = "Acme Corp, a made-up field-service scheduling software company, as of 27 October 2026: its customer accounts, contacts, subscriptions, invoices, support tickets and monthly product usage as tables, with three customer contracts, call notes, a support escalation, an incident report and its price list."
	Goal           = "Understand Acme Corp's customers: each account with its people, plan and subscription, contract terms, invoices, support tickets, usage and what was said on calls, so we can see which renewals are at risk, what we have promised, and what we owe."
)

// AnchorDate is the day the sample company's data is as of (YYYY-MM-DD, UTC):
// scripts/sample-company.mjs generates its dates relative to it (its TODAY,
// scripts/vc-fund.mjs for VC its ANCHOR, which sample_test.go keeps equal), and
// SetDescription names it. Every read and question of a sample ontology is
// asked on it (AskedAt), so its answers do not drift as the calendar moves past
// the data.
const AnchorDate = "2026-10-27"

// The sample database's login, a read-only user of its one database, the same wherever it is
// served: the stamp's sample RDS (helix-hyperscale infra/sample-db) or a local install's acme-db.
const (
	DatabasePort     = 5432
	DatabaseName     = "acme"
	DatabaseUser     = "acme_reader"
	DatabasePassword = "acme"
)

// Documents holds the sample company's documents under acme/, the files the website serves at
// /samples/acme/.
//
//go:embed acme
var Documents embed.FS

// RDSCA is the CA bundle a hosted stamp's sample database (Amazon RDS) is verified with, the
// website's /samples/rds-ca.pem.
//
//go:embed rds-ca.pem
var RDSCA string

// extractions holds each document's saved model work, the ontology agent's artifact
// (extraction::artifact::Artifact), gzipped: Acme's under acme-extractions/ as <document's file name>.json.gz, the
// VC fund's memos and press (tests/findings/vc/{memos,press}, uploaded into a set by the findings recording) under
// vc-extractions/ as <SHA-256 of the document's bytes>.json.gz.
//
//go:embed acme-extractions vc-extractions
var extractions embed.FS

// shippedExtraction is a document's artifact in extractions and the sample the document belongs to.
type shippedExtraction struct {
	name   string
	sample string
}

// extractionsBySHA names each document's artifact by the SHA-256 of the document's bytes.
var extractionsBySHA = sync.OnceValue(func() map[string]shippedExtraction {
	files, err := fs.ReadDir(Documents, "acme")
	if err != nil {
		panic(err) // embedded: can't fail
	}
	by := map[string]shippedExtraction{}
	for _, f := range files {
		body, err := fs.ReadFile(Documents, "acme/"+f.Name())
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(body)
		by[hex.EncodeToString(sum[:])] = shippedExtraction{"acme-extractions/" + f.Name() + ".json.gz", Acme}
	}
	vc, err := fs.ReadDir(extractions, "vc-extractions")
	if err != nil {
		panic(err)
	}
	for _, f := range vc {
		if sum, ok := strings.CutSuffix(f.Name(), ".json.gz"); ok {
			by[sum] = shippedExtraction{"vc-extractions/" + f.Name(), VC}
		}
	}
	return by
})

// Shipped reports whether an extraction is shipped for the document whose bytes hash to sum (SHA-256, lowercase hex).
func Shipped(sum string) bool {
	_, ok := extractionsBySHA()[sum]
	return ok
}

// OfDocument names the sample (Acme or VC) a shipped document belongs to, by the SHA-256 of its bytes; false for a
// document no extraction is shipped for. Its extraction holds only the calls of that sample's own types, so it
// replays for that sample's ontology and for no other.
//
//	name, ok := sample.OfDocument(doc.SHA256)
func OfDocument(sum string) (string, bool) {
	e, ok := extractionsBySHA()[sum]
	return e.sample, ok
}

// Extraction is the saved model work shipped for the sample document whose bytes hash to sum
// (SHA-256, lowercase hex, as model.FoundryDocument.SHA256 holds it), as the agent's artifact
// JSON; false for any other document.
//
// A load sends it with the document's own artifacts, so the agent answers each model call it
// holds from it at no cost and asks the model only the others (ExtractDocument.Artifacts). The
// agent keys a call by the model asked and the whole call (its prompts, schema, the text and
// the ontology's types), so it replays only where the model would be asked exactly what it was
// asked when the artifact was recorded: on Helix's default models, with the engine's prompts
// of that time, for the sample's draft. Anything else (another model, a changed prompt or
// draft, another text) is asked afresh, as without it.
//
// Each artifact is what a load of the sample saved for that document, the one object under its
// extractions/ prefix in the store (document.ArtifactPrefix), kept as stored: recorded on a
// fresh local stack (tests/stack/run.sh's, FOUNDRY_STACK_MODELS=1: Helix's default models)
// running the ontology agent hosted Helix runs, a236419 (contract 4.34.0). Record them again
// when the engine's prompts or the sample's draft or documents change, or the sample's
// documents go back to being read by the model on every load
// (helix_foundry_graph_sample_documents_total{replayed="false"} counts those).
//
//	json, ok := sample.Extraction(doc.SHA256)
func Extraction(sum string) ([]byte, bool) {
	e, ok := extractionsBySHA()[sum]
	if !ok {
		return nil, false
	}
	name := e.name
	// Every document has one, embedded (TestExtractions): none of these can fail.
	f, err := extractions.Open(name)
	if err != nil {
		panic(fmt.Sprintf("sample: %s is not shipped: %v", name, err))
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		panic(fmt.Sprintf("sample: %s is not gzip: %v", name, err))
	}
	body, err := io.ReadAll(z)
	if err != nil {
		panic(fmt.Sprintf("sample: read %s: %v", name, err))
	}
	return body, true
}

// Title is the sample generation's title, as the AI titled its goal.
const Title = "Acme Corp customer accounts, contracts and renewal risk"

// Tables are the sample's tables, by name: a sample generation needs each
// of them synced, from one connector.
var Tables = []string{
	"accounts", "contacts", "subscriptions", "invoices", "support_tickets", "product_usage",
}

//go:embed acme.json
var acme string

//go:embed vc.json
var vc string

// VCTables are the VC sample's tables, by name.
var VCTables = []string{"companies", "crm_companies", "deals", "founders", "funding_rounds", "partners", "people"}

// TablesOf are the tables a draft of the sample called name needs synced, from one connector; false for a name that
// is no sample.
//
//	tables, ok := sample.TablesOf(sample.VC)
func TablesOf(name string) ([]string, bool) {
	switch name {
	case Acme:
		return Tables, true
	case VC:
		return VCTables, true
	}
	return nil, false
}

var placeholder = regexp.MustCompile(`\{\{[^{}]*\}\}`)

// Draft returns the sample's agent_bundle Definition for one workspace:
// sources are its tables' source ids by name
// (ontologyagent.TableSourceID), set the id of the set that holds its
// documents. It fails for another sample, or when a table is missing.
//
//	def, err := sample.Draft("acme", map[string]string{"accounts": "src_…", …}, "01J…")
func Draft(name string, sources map[string]string, set string) (json.RawMessage, error) {
	tables, ok := TablesOf(name)
	if !ok {
		return nil, fmt.Errorf("no sample is called %q", name)
	}
	draft := acme
	if name == VC {
		draft = vc
	}
	pairs := []string{"{{set}}", set}
	for _, t := range tables {
		if sources[t] == "" {
			return nil, fmt.Errorf("the sample's table %s is missing", t)
		}
		pairs = append(pairs, "{{table:"+t+"}}", sources[t])
	}
	def := strings.NewReplacer(pairs...).Replace(draft)
	if left := placeholder.FindString(def); left != "" {
		return nil, fmt.Errorf("the sample's draft names %s, which nothing fills", left)
	}
	return json.RawMessage(def), nil
}

// maxGenerationsLooked is how many of an ontology's newest generations
// AskedAt looks through for the sample's.
const maxGenerationsLooked = 1000

// Generations lists an ontology's generations, newest first
// (store.Store.ListOntologyGenerations).
type Generations interface {
	ListOntologyGenerations(ctx context.Context, ontologyID string, limit int) ([]*model.OntologyGeneration, error)
}

// AsOfDay is the day a sample is asked as of when its draft names asOf
// (Input.AsOf, YYYY-MM-DD): the anchor day when empty, else that day, which may
// not be before the anchor. A later day is the sample's database as it stands
// a while on, which its dates after the anchor show.
func AsOfDay(asOf string) (time.Time, error) {
	anchor, err := time.Parse(time.DateOnly, AnchorDate)
	if err != nil {
		panic(err) // a constant
	}
	if asOf == "" {
		return anchor, nil
	}
	day, err := time.Parse(time.DateOnly, asOf)
	if err != nil {
		return time.Time{}, fmt.Errorf("as_of %q is not a day (YYYY-MM-DD)", asOf)
	}
	if day.Before(anchor) {
		return time.Time{}, fmt.Errorf("as_of %s is before the sample's anchor day %s", asOf, AnchorDate)
	}
	return day, nil
}

// CheckAsOf is AsOfDay for a day a caller names now: also not after today
// (UTC), which the read contract refuses as asked_at.
func CheckAsOf(asOf string, now time.Time) error {
	day, err := AsOfDay(asOf)
	if err != nil {
		return err
	}
	if today := now.UTC().Truncate(24 * time.Hour); day.After(today) {
		return fmt.Errorf("as_of %s is after today (%s)", asOf, today.Format(time.DateOnly))
	}
	return nil
}

// AskedAt is when a read or question of an ontology is asked, which its
// rules' `today` is: now, except for the sample company's ontology, which is
// always asked at the start of AnchorDate (or of the as_of day its newest
// stored sample draft names), so Analyst, Explorer and Decisions agree on
// today. An ontology is a sample's when a generation of it stored
// a sample draft (Input.Sample is Acme or VC, succeeded), which a name or a
// connector can't fake. It costs one list of the ontology's generations: a
// caller asking many reads sends AskedAt's day with each (foundry-read's
// asked_at) rather than asking again.
//
//	at, err := sample.AskedAt(ctx, db, ontologyID, time.Now())
func AskedAt(ctx context.Context, db Generations, ontologyID string, now time.Time) (time.Time, error) {
	generations, err := db.ListOntologyGenerations(ctx, ontologyID, maxGenerationsLooked)
	if err != nil {
		return time.Time{}, fmt.Errorf("sample: list generations: %w", err)
	}
	if g := sampleDraft(generations); g != nil {
		return AsOfDay(g.Input.AsOf)
	}
	return now.UTC(), nil
}

// sampleDraft is the newest of generations (newest first) that stored a sample's draft and succeeded; nil if none.
func sampleDraft(generations []*model.OntologyGeneration) *model.OntologyGeneration {
	for _, g := range generations {
		if (g.Input.Sample == Acme || g.Input.Sample == VC) && g.Status == model.OntologyGenerationSucceeded {
			return g
		}
	}
	return nil
}

// Of names the sample an ontology is, from its generations (newest first, as Generations lists them): the sample of the
// newest that stored a sample's draft and succeeded, which a name or a connector can't fake (as AskedAt reads it); empty
// when it is none's.
//
//	name := sample.Of(generations)
func Of(generations []*model.OntologyGeneration) string {
	if g := sampleDraft(generations); g != nil {
		return g.Input.Sample
	}
	return ""
}
