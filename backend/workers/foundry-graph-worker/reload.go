package foundrygraphworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// reload.go is what a subgraph reload (model.FoundryGraphJobReload) does
// beside an apply. A reload brings the subgraphs a person chose of the
// current load up to date in place: the tables their mappings read at the
// newest snapshots, every other mapped table at the snapshot the load holds,
// all pinned as it was queued (store.QueueFoundryReload). It then runs the
// apply's diff (Reload "diff") and extracts every document the load waits
// for, as an apply does. Before its Ingest it folds a marker set-current
// left behind (foldMarker), and marks the job touched
// (store.MarkFoundryGraphJobTouched): a reload that fails having sent one
// may have written part of its selection, so the store queues a full
// refresh in its place; one that never did leaves the load as it was
// (FoundryGraphJobOutcome.GraphUntouched).

// inPlace reports whether a job of kind diffs its tables into an existing
// load rather than writing a new one: an apply or a reload.
func inPlace(kind model.FoundryGraphJobKind) bool {
	return kind == model.FoundryGraphJobApply || kind == model.FoundryGraphJobReload
}

// reloadTables are the generation's tables a reload reads: those its pins
// name, in the generation's order. A table it didn't pin (one no mapping
// reads that the load holds no snapshot of) is not read, so no newest
// snapshot ever stands in for a pin.
//
//	reloadTables(
//		[]model.OntologyGenerationTable{{ConnectorID: "c", Table: "a"}, {ConnectorID: "c", Table: "b"}},
//		[]model.FoundryLoadSource{{ConnectorID: "c", Table: "b"}},
//	) // [{c b}]
func reloadTables(tables []model.OntologyGenerationTable, pins []model.FoundryLoadSource) []model.OntologyGenerationTable {
	return slices.DeleteFunc(slices.Clone(tables), func(t model.OntologyGenerationTable) bool {
		return !slices.ContainsFunc(pins, func(p model.FoundryLoadSource) bool { return p.ConnectorID == t.ConnectorID && p.Table == t.Table })
	})
}

// reloadSnapshotGone says a snapshot a reload pinned is gone: the sweep or a
// person took it, and only a full load reads the tables afresh.
func reloadSnapshotGone(missing *ontologyagent.MissingSnapshotError) string {
	what := "a table"
	if missing.Table != "" {
		what = ontologyagent.TableDisplayName(missing.ConnectorName, missing.Table)
	}
	return fmt.Sprintf("the data this load holds of %s is gone; load it again in full", what)
}

// reloadUnsupported ends a reload the engine refused to diff in place
// before it wrote anything (diff_unsupported, position_mismatch): no full
// load follows on its own, as one does an apply's, since the load is as it
// was; the person chooses one.
func reloadUnsupported(why string) error {
	return permanent(clip("this load can't be reloaded in place: "+why+"; load it again in full"), nil)
}

// reloadStopped is a reload's error when it ended failed after an attempt
// may have written its load: the store queues a full refresh of version.
func reloadStopped(version int) string {
	if version == 0 {
		return "the reload stopped part way; Helix is loading the version again in full"
	}
	return fmt.Sprintf("the reload stopped part way; Helix is loading v%d again in full", version)
}

// reloadNotFolded fails a remap whose load an earlier move in place left
// with its marker at another version than its row: the engine could not
// fold it (not_additive), so the remap would start from a marker the store
// doesn't record. from is the version the load is read at, to the remap's.
func reloadNotFolded(from, to int) string {
	return fmt.Sprintf("this load's earlier move to v%d hasn't reached its graph; load v%d in full", from, to)
}

// foldMarker folds the marker of the job's load to the version the load is
// read at, when set-current moved the load in place and its graph still
// records the version it was written at (a foundry_load_moves row): an
// Extract with no documents whose fold names the marker's label as the
// version it moves from, and the load's version's files on both sides,
// which differ in subgraph membership alone, so the engine finds the change
// additive with no links and moves the marker (contract 4.33.0). It spends
// nothing.
//
// Moved, the row goes (DropFoundryLoadMove), and every call after names the
// load by its own version. A marker at the load's version already is an
// earlier fold whose drop was lost, which ReconcileFoundryLoadMarker puts
// right before the reload goes on; one elsewhere is put right from what
// Foundry recorded (mismatch), and the job tried again. A fold the engine
// finds not additive keeps the row, logged as an error: a reload at the
// load's version goes on at the marker's label, which still names the load;
// a remap fails for good. Every ending before the Ingest is untouched.
func (r *runner) foldMarker(ctx context.Context, job *model.FoundryGraphJob, binding graphproxy.Binding, target ontologyagent.HelixTarget,
	providers []string, a *attempt) error {
	load, err := r.db.GetFoundryLoad(ctx, job.OntologyID, job.LoadID)
	if err != nil {
		return retry("could not read the load; Helix will retry", err)
	}
	if load.MarkerVersion == load.Version {
		return nil
	}
	version, err := r.db.GetOntologyVersion(ctx, job.OntologyID, load.VersionID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return permanent("the version the load is read at is gone", err)
	}
	if err != nil {
		return retry("could not read the load's version; Helix will retry", err)
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(version.Definition, &def); err != nil || version.Format != model.OntologyFormatAgentBundle {
		return permanent("the version the load is read at is not an ontology agent draft", err)
	}
	resolved, err := r.ai.ResolveServed(ctx, job.WorkspaceID, providers)
	if err != nil {
		c := ai.ResolveFailure(err).Logged(ctx, err)
		return &failure{Message: c.Message, Permanent: c.Permanent, Err: err}
	}
	from := load.OntologyVersion()
	body, err := json.Marshal(ontologyagent.ExtractRequest{
		RequestID: job.ID + ":fold", Database: binding.TenantID, Load: job.LoadID, OntologyTOML: def.OntologyTOML,
		OntologyVersion: version.LoadLabel(), MappingsTOML: def.MappingsTOML, Helix: target, Documents: []ontologyagent.ExtractDocument{},
		// A fold does nothing else: no decision goes with it, and it spends nothing.
		Limits: ontologyagent.ExtractLimits{
			MaxUSD: 0, DocumentsInFlight: uint64(r.cfg.Foundry.Graph.DocumentsInFlight), MaxTextBytes: uint64(r.cfg.Foundry.Documents.MaxBytes),
		},
		Models: resolved.Extract(),
		Fold:   &ontologyagent.ExtractFold{FromVersion: from, FromOntologyTOML: def.OntologyTOML, FromMappingsTOML: def.MappingsTOML},
	})
	if err != nil {
		return fmt.Errorf("encode the fold's extract request: %w", err)
	}
	var folded *ontologyagent.FoldEvent
	streamed := false
	raw, err := r.agent.Extract(ctx, body, resolved.Key, func(e json.RawMessage) error {
		streamed = true
		if name, _ := ontologyagent.EventName(e); name == "fold" {
			folded = &ontologyagent.FoldEvent{}
			if err := json.Unmarshal(e, folded); err != nil {
				return permanent("the ontology agent's word on the load's version can't be read", err)
			}
		}
		return nil
	})
	if err != nil {
		return callFailure("bring the load to its version", err, streamed)
	}
	a.results["fold"] = raw
	if folded == nil {
		result, err := ontologyagent.DecodeExtractResult(raw)
		if err == nil && result.Status == ontologyagent.ExtractLoadUnknown {
			return permanent("this load is being deleted from the database; start a new load", nil)
		}
		return retry("the ontology agent said nothing of the load's version; Helix will retry", err)
	}
	logger := log.From(ctx).With("job", job.ID, "load", job.LoadID, "from", from, "to", version.LoadLabel())
	switch folded.Outcome.Kind {
	case ontologyagent.FoldMoved:
		switch err := r.db.DropFoundryLoadMove(ctx, job.ID, r.workerID, job.LoadID); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return retry("the job's lease was lost", err)
		case err != nil:
			// The marker moved and the row didn't: the next read reconciles it.
			return retry("could not record the load's version; Helix will retry", err)
		}
		logger.Info("graph job: a reload folded the load's marker to its version")
		return nil
	case ontologyagent.FoldMarkerElsewhere:
		// At the load's own version, it is an earlier fold whose row drop was
		// lost: put right, the reload goes on there.
		if folded.Outcome.Version == string(version.LoadLabel()) {
			switch reconciled, err := r.db.ReconcileFoundryLoadMarker(ctx, job.LoadID, folded.Outcome.Version); {
			case err != nil:
				return retry("could not read the load's version; Helix will retry", err)
			case reconciled:
				logger.Info("graph job: a reload found the load's marker folded already")
				return nil
			}
		}
		return r.mismatch(ctx, job, folded.Outcome.Version, "; load it again in full")
	case ontologyagent.FoldNotAdditive:
		logger.Error("graph job: the load's marker could not be folded to its version; it stays where it was", "why", folded.Outcome.Why)
		if _, remap := job.Reload.RemapFrom(); remap {
			return permanent(reloadNotFolded(load.Version, a.version), nil)
		}
		return nil
	}
	return retry("the ontology agent's word on the load's version can't be read; Helix will retry",
		fmt.Errorf("fold outcome %q", folded.Outcome.Kind))
}

// reloaded is the load's label and the definition of the version it is read
// at, read again once a reload's Ingest is done: a remap moves the load's
// row with its marker (store.RecordFoundryReloadRemap), and what follows
// must name it by its new label and read its new version's routes.
func (r *runner) reloaded(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def ontologyagent.Definition) (
	model.LoadLabel, ontologyagent.Definition, error) {
	load, err := r.db.GetFoundryLoad(ctx, job.OntologyID, job.LoadID)
	if err != nil {
		return "", def, retry("could not read the load; Helix will retry", err)
	}
	if load.VersionID == version.ID {
		return load.OntologyVersion(), def, nil
	}
	moved, err := r.db.GetOntologyVersion(ctx, job.OntologyID, load.VersionID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return "", def, permanent("the version the load moved to is gone", err)
	}
	if err != nil {
		return "", def, retry("could not read the version the load moved to; Helix will retry", err)
	}
	var movedDef ontologyagent.Definition
	if err := json.Unmarshal(moved.Definition, &movedDef); err != nil || moved.Format != model.OntologyFormatAgentBundle {
		return "", def, permanent("the version the load moved to is not an ontology agent draft", err)
	}
	return load.OntologyVersion(), movedDef, nil
}

// Where a reload's changed stream sits, for helix_foundry_reload_rows_total.
const (
	reloadInside  = "inside"
	reloadCascade = "cascade"
	reloadOther   = "other"
)

// reloadRowsWhere sorts the streams a reload's Ingest changed by where each
// one's mapping sits (a stream is "<source>\x1f<mapping>"): inside, a
// mapping of a subgraph the reload chose; cascade, one that reads a table
// the reload read afresh (a table another subgraph's mappings share), or
// looks up into a source whose stream changed; other, neither, which a
// reload should never change on its first attempt. It returns the rows by
// where and the other streams, in order. A stream it can't place (no
// separator, a mapping no subgraph holds) goes by its source alone.
func reloadRowsWhere(reload model.FoundryReload, members *ontologyagent.SubgraphMembers, mapped map[string]*ontologyagent.MappedTable,
	applied []ontologyagent.AppliedStream) (rows map[string]uint64, other []string) {
	fresh := map[string]bool{}
	home := map[string]string{}
	for _, m := range members.Members() {
		for _, mapping := range m.Mappings {
			home[mapping] = m.Name
		}
		if reload.Covers(m.Name) {
			for _, id := range m.Sources {
				fresh[id] = true
			}
		}
	}
	split := func(stream string) (source, mapping string) {
		source, mapping, _ = strings.Cut(stream, "\x1f")
		return source, mapping
	}
	changedSources := map[string]bool{}
	for _, s := range applied {
		if s.Added+s.Changed+s.Removed > 0 {
			source, _ := split(s.Stream)
			changedSources[source] = true
		}
	}
	rows = map[string]uint64{}
	for _, s := range applied {
		n := s.Added + s.Changed + s.Removed
		if n == 0 {
			continue
		}
		source, mapping := split(s.Stream)
		where := reloadOther
		switch {
		case reload.Covers(home[mapping]):
			where = reloadInside
		case fresh[source]:
			where = reloadCascade
		case mapped[source] != nil && slices.ContainsFunc(mapped[source].LooksUp, func(id string) bool { return fresh[id] || changedSources[id] }):
			where = reloadCascade
		}
		rows[where] += n
		if where == reloadOther {
			other = append(other, s.Stream)
		}
	}
	return rows, other
}

// countReloadRows counts what a reload's Ingest changed by where each
// stream sits (reloadRowsWhere). A stream outside the selection and its
// cascade that changed on a first attempt is logged as an error, naming it:
// the job doesn't fail. A retry after an interrupted run diffs every stream
// whole, so only the first attempt says anything.
func countReloadRows(ctx context.Context, job *model.FoundryGraphJob, def ontologyagent.Definition, applied []ontologyagent.AppliedStream) {
	logger := log.From(ctx).With("job", job.ID, "load", job.LoadID)
	members, err := ontologyagent.ReadSubgraphMembers(def)
	if err != nil || members == nil {
		logger.Warn("graph job: a reload's version reads no subgraphs; its rows are not counted", "err", err)
		return
	}
	mapped, err := ontologyagent.MappedTables(def.MappingsTOML)
	if err != nil {
		logger.Warn("graph job: a reload's mappings can't be read; its rows are not counted", "err", err)
		return
	}
	rows, other := reloadRowsWhere(*job.Reload, members, mapped, applied)
	for where, n := range rows {
		reloadRows.WithLabelValues(where).Add(float64(n))
	}
	if len(other) > 0 && job.Attempts == 1 {
		logger.Error("graph job: a reload changed streams outside its subgraphs and their cascade", "streams", other,
			"subgraphs", job.Reload.Subgraphs())
	}
}

// reloadUntouched reports whether a reload's attempt that ends the job
// failed leaves the load as it was: no attempt of the job sent an Ingest
// before this one (the job as claimed was never marked touched), and this
// one sent none, or none the engine may have written (a refusal it gives
// before it writes).
func reloadUntouched(job *model.FoundryGraphJob, a *attempt) bool {
	return job.Kind == model.FoundryGraphJobReload && job.GraphTouchedAt == nil && !a.mayHaveWritten
}

// countReload counts a reload job that ended (reloads): done once its
// tables are in, else untouched or touched as its outcome says. An attempt
// that is retried, parked or not recorded counts nothing.
func countReload(ended string, a *attempt, outcome model.FoundryGraphJobOutcome) {
	switch model.FoundryGraphJobStatus(ended) {
	case model.FoundryGraphJobSucceeded, model.FoundryGraphJobBudgetExhausted, model.FoundryGraphJobFailed, model.FoundryGraphJobCancelled:
	default:
		return
	}
	switch {
	case a.ingestDone:
		reloads.WithLabelValues("done").Inc()
	case outcome.GraphUntouched:
		reloads.WithLabelValues("untouched").Inc()
	default:
		reloads.WithLabelValues("touched").Inc()
	}
}

// remap is what a remap (model.FoundryReload.RemapFrom) sends beside the
// version it moves the load to: the version it moves it from, read once an
// attempt starts, and the reload naming it.
type remap struct {
	from    *model.OntologyVersion
	fromDef ontologyagent.Definition
	reload  ontologyagent.ReloadRemap
}

// remapOf is the job's remap into version, nil for any other job. The
// version it moves from gone, or no draft, ends it for good before its
// Ingest: untouched, as a person loads version in full.
func (r *runner) remapOf(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion) (*remap, error) {
	if job.Kind != model.FoundryGraphJobReload || job.Reload == nil {
		return nil, nil
	}
	fromID, ok := job.Reload.RemapFrom()
	if !ok {
		return nil, nil
	}
	from, err := r.db.GetOntologyVersion(ctx, job.OntologyID, fromID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, permanent(fmt.Sprintf("the version the load moves from is gone; load v%d in full", version.Version), err)
	}
	if err != nil {
		return nil, retry("could not read the version the load moves from; Helix will retry", err)
	}
	var fromDef ontologyagent.Definition
	if err := json.Unmarshal(from.Definition, &fromDef); err != nil || from.Format != model.OntologyFormatAgentBundle {
		return nil, permanent(fmt.Sprintf("the version the load moves from is not an ontology agent draft; load v%d in full", version.Version), err)
	}
	return &remap{from: from, fromDef: fromDef, reload: ontologyagent.ReloadRemap{
		From: from.LoadLabel(), FromOntologyTOML: fromDef.OntologyTOML, FromMappingsTOML: fromDef.MappingsTOML,
		Subgraphs: job.Reload.Subgraphs(),
	}}, nil
}

// markerMoved records a remap's marker_moved event (contract 4.50.0): the
// engine moved the load's marker to version, the job's, or found it there
// (a retry's), and names the routes whose documents the load reads again.
// The sets those routes read in either version (remapReread) go to the store
// with the move (store.RecordFoundryReloadRemap), which moves the load's row
// with the marker and owes those documents a read again, sent by this job's
// extract. The engine goes on without waiting for this: an error cancels the
// Ingest, and the next attempt, told the move again (already), records it
// then; a reader meanwhile puts the row right from the job
// (ReconcileFoundryLoadMarker).
func (r *runner) markerMoved(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def ontologyagent.Definition,
	from *remap, e json.RawMessage) error {
	moved, err := ontologyagent.DecodeMarkerMovedEvent(e)
	if err != nil {
		return permanent("the ontology agent's word on the load's move can't be read", err)
	}
	if moved.ToVersion != version.LoadLabel() {
		return permanent(fmt.Sprintf("the ontology agent moved the load to %s, not v%d; load v%d in full", moved.ToVersion, version.Version,
			version.Version), nil)
	}
	reread, err := remapReread(from.fromDef.MappingsTOML, def.MappingsTOML, moved.ReextractRoutes)
	if err != nil {
		return permanent("the routes the load reads again can't be read", err)
	}
	switch err := r.db.RecordFoundryReloadRemap(ctx, job.ID, r.workerID, job.VersionID, reread); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return retry("the job's lease was lost", err)
	case errors.Is(err, foundrystore.ErrFoundryRemapElsewhere):
		return permanent(fmt.Sprintf("the load moved to another version while it was moved to v%d; load v%d in full", version.Version,
			version.Version), err)
	case err != nil:
		return retry("could not record the load's move; Helix will retry", err)
	}
	log.From(ctx).Info("graph job: a remap moved the load's marker", "job", job.ID, "load", job.LoadID, "from", moved.FromVersion,
		"to", moved.ToVersion, "already", moved.Already, "routes", moved.ReextractRoutes, "swept", moved.SweptTypes)
	return nil
}

// remapReread is which documents a remap reads again: those of the sets the
// routes read, in the version it moves from (fromMappings) or the one it
// moves to (toMappings), so a route the move removed sends its documents
// with no route (they end out of scope, which takes back what they stated)
// and one it added reads its sets. A route of every set in either reads
// every document of the load.
//
//	remapReread("[extractions.a]\ndocuments = [\"s1\"]\n", "[extractions.b]\ndocuments = [\"s2\"]\n", []string{"a", "b"}) // sets s1, s2
func remapReread(fromMappings, toMappings string, routes []string) (model.FoundryRemapReread, error) {
	from, err := ontologyagent.RouteSets(fromMappings, routes)
	if err != nil {
		return model.FoundryRemapReread{}, err
	}
	to, err := ontologyagent.RouteSets(toMappings, routes)
	if err != nil {
		return model.FoundryRemapReread{}, err
	}
	if from.All() || to.All() {
		return model.FoundryRemapRereadAll(), nil
	}
	return model.FoundryRemapRereadSets(append(from.Sets(), to.Sets()...)), nil
}

// notConfinedNamed is how many reasons a not_confined ending names.
const notConfinedNamed = 3

// notConfined words a remap of the selected subgraphs into version to that
// the engine found reaches past them or destroys what the load holds
// (contract 4.50.0). Any
// change that destroys says a full load is the way, naming at most
// notConfinedNamed of them; changes that only reach subgraphs it didn't
// select (outside_selection) name them, as the remap with them selected too
// may take it.
func notConfined(selected []string, to int, why []ontologyagent.Unconfined) string {
	var outside, phrases []string
	for _, u := range why {
		if u.Kind == ontologyagent.UnconfinedOutsideSelection {
			if u.Subgraph != nil && !slices.Contains(outside, "`"+*u.Subgraph+"`") {
				outside = append(outside, "`"+*u.Subgraph+"`")
			}
			continue
		}
		// A link's two ends are two reasons said in the same words: once.
		if p := unconfinedPhrase(u); !slices.Contains(phrases, p) {
			phrases = append(phrases, p)
		}
	}
	if len(phrases) == 0 && len(outside) > 0 {
		slices.Sort(outside)
		together := slices.Clone(outside)
		for _, s := range selected {
			together = append(together, "`"+s+"`")
		}
		slices.Sort(together)
		return clip(fmt.Sprintf("v%d also changes %s; reload %s together, or load v%d in full", to, andList(outside), andList(together), to))
	}
	if len(phrases) == 0 {
		phrases = []string{"what the load holds"}
	}
	if more := len(phrases) - notConfinedNamed; more > 0 {
		phrases = append(phrases[:notConfinedNamed:notConfinedNamed], fmt.Sprintf("%d more", more))
	}
	return clip(fmt.Sprintf("v%d changes the ontology in a way the load can't take in place: %s; load v%d in full", to, andList(phrases), to))
}

// unconfinedPhrase words one reason a remap needs a full load, its item named
// as the ontology names it: a type `Invoice`, a property `Invoice.amount`,
// a link, a subgraph, a mapping or route by its name.
func unconfinedPhrase(u ontologyagent.Unconfined) string {
	parts := strings.Split(u.Item, ".")
	if len(parts) > 1 {
		parts = parts[1:]
	}
	parts = slices.DeleteFunc(parts, func(p string) bool { return p == "props" || p == "uses" || p == "exports" })
	// The engine names a changed field of a type or link by its path (`types.Invoice.identifiers`,
	// `links.owns.from`, a link's key `links.owns.identity`), which the phrase below says in words.
	if field := map[ontologyagent.UnconfinedKind][]string{
		ontologyagent.UnconfinedKeyChanged:   {"key", "identity"},
		ontologyagent.UnconfinedNamesChanged: {"names"},
		ontologyagent.UnconfinedIdentifiers:  {"identifiers"},
		ontologyagent.UnconfinedLinkEnds:     {"from", "to"},
	}[u.Kind]; len(parts) > 1 && slices.Contains(field, parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	name := "`" + strings.Join(parts, ".") + "`"
	if u.Subgraph != nil && (u.Kind == ontologyagent.UnconfinedUses || u.Kind == ontologyagent.UnconfinedExports ||
		u.Kind == ontologyagent.UnconfinedSubgraphAdded || u.Kind == ontologyagent.UnconfinedSubgraphRemoved) {
		name = "`" + *u.Subgraph + "`"
	}
	switch u.Kind {
	case ontologyagent.UnconfinedTypeRemoved, ontologyagent.UnconfinedLinkRemoved, ontologyagent.UnconfinedPropRemoved:
		return name + " was removed"
	case ontologyagent.UnconfinedKeyChanged:
		return name + "'s key changed"
	case ontologyagent.UnconfinedNamesChanged:
		return name + "'s names changed"
	case ontologyagent.UnconfinedIdentifiers:
		return name + "'s identifiers changed"
	case ontologyagent.UnconfinedPropRetyped:
		return name + " changed type"
	case ontologyagent.UnconfinedLinkEnds:
		return name + "'s ends changed"
	case ontologyagent.UnconfinedUses:
		return "what " + name + " uses changed"
	case ontologyagent.UnconfinedExports:
		return "what " + name + " exports changed"
	case ontologyagent.UnconfinedSubgraphAdded:
		return "subgraph " + name + " was added"
	case ontologyagent.UnconfinedSubgraphRemoved:
		return "subgraph " + name + " was removed"
	case ontologyagent.UnconfinedEnrichment:
		return "People enrichment changed"
	case ontologyagent.UnconfinedMappingHeader:
		return "the mappings' header changed"
	default:
		return name + " changed"
	}
}

// andList joins items as a sentence does: "a", "a and b", "a, b and c".
func andList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// endRemap ends the read again a remap owed document docID
// (attempt.remaps), as its Extract read it or can't send it; a document
// owed none ends nothing. A lost lease ends the attempt; any other failure
// is retried, and the request read again then.
func (r *runner) endRemap(ctx context.Context, job *model.FoundryGraphJob, docID string, a *attempt) error {
	o := a.remaps[docID]
	if o == nil {
		return nil
	}
	delete(a.remaps, docID)
	switch err := r.db.EndFoundryLoadResend(ctx, job.ID, r.workerID, model.FoundryResendEnd{
		DocumentID: o.DocumentID, Reason: o.Reason, Requests: o.Requests,
	}); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return retry("the job's lease was lost", err)
	case err != nil:
		return retry("could not record a document read again; Helix will retry", err)
	}
	return nil
}

// endUnstaged ends the read again a remap owed each of passed that stage
// left out of staged: a document whose text is gone (stage marks it
// deleted) or that has none to send (stage records it failed). Sent no
// Extract, it would be owed, and counted waiting, forever.
func (r *runner) endUnstaged(ctx context.Context, job *model.FoundryGraphJob, passed []*model.FoundryDocument,
	staged []ontologyagent.ExtractDocument, a *attempt) error {
	if len(a.remaps) == 0 {
		return nil
	}
	sent := make(map[string]bool, len(staged))
	for _, d := range staged {
		sent[d.DocID] = true
	}
	for _, doc := range passed {
		if sent[doc.ID] {
			continue
		}
		if err := r.endRemap(ctx, job, doc.ID, a); err != nil {
			return err
		}
	}
	return nil
}
