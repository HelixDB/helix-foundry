package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
)

func (s *Service) GetFoundryGeneration(
	ctx context.Context, identity *Identity, call *Call, input GetFoundryGenerationInput,
) (GetFoundryGenerationOutput, int, error) {
	started := time.Now() // the wait is bounded from here
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.GenerationID}) {
		return GetFoundryGenerationOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.GetOntologyGenerationRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: input.GenerationID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"GetOntologyGeneration", "ListConnectors", "ListFoundryDocumentSets"); err != nil {
		return GetFoundryGenerationOutput{}, 0, err
	}
	unscoped := ctx
	ctx = identity.WithScope(ctx, input.WorkspaceID, false)
	get := func(ctx context.Context) (*foundryv1.OntologyGeneration, error) {
		response, err := s.Foundry.GetOntologyGeneration(ctx, req)
		return response.GetGeneration(), err
	}
	generation, err := get(ctx)
	if err == nil && input.Wait {
		generation, err = waitOrTask(ctx, s, started, s.jobWait(), generation, func(g *foundryv1.OntologyGeneration) bool {
			return g.GetStatus() == foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED ||
				g.GetStatus() == foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_RUNNING
		}, get, generationTask{input.WorkspaceID, input.OntologyID, input.GenerationID},
			generationTaskMessage)
	}
	if err != nil {
		return GetFoundryGenerationOutput{}, 0, FoundryError(err)
	}
	out := GetFoundryGenerationOutput{ContentTrust: contentTrustUntrusted, Generation: s.FoundryGeneration(input.WorkspaceID, input.OntologyID, generation)}
	if generation.GetStatus() == foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_SUCCEEDED && generation.GetResultVersionId() != "" {
		out.Generation.Draft = s.generationDraft(unscoped, identity, input, generation.GetResultVersionId())
	}
	if input.Compact {
		// What every call of a poll repeats is left out, and its API sources aren't read. The
		// lists stay lists: the output's schema requires them.
		out.Compact = true
		out.Generation.Goal, out.Generation.Tables, out.Generation.DocumentSetIDs, out.Generation.Files = "", []FoundryTableRefOutput{}, []string{}, []FoundryFileRefOutput{}
		return out, 1, nil
	}
	sources, err := s.EventSourceIDs(ctx, identity, input.WorkspaceID, nil, generation)
	if err != nil {
		return GetFoundryGenerationOutput{}, 0, FoundryError(err)
	}
	out.Generation.EventSources = EventSourceReads(generation, sources)
	return out, 1, nil
}

// generationTaskMessage is what a client that took the wait as a task reads while the
// generation is live: tasks/get answers with it alone, so it says how many of the workspace's
// own are ahead of a queued one, as queue_ahead would.
func generationTaskMessage(g *foundryv1.OntologyGeneration) string {
	message := "Generation " + EnumName(g.GetStatus().String(), "ONTOLOGY_GENERATION_STATUS_")
	if g.GetStatus() != foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED || g.QueueAhead == nil {
		return message
	}
	switch ahead := g.GetQueueAhead(); ahead {
	case 0:
		return message + ", waiting its turn"
	case 1:
		return message + ", 1 of your drafts is ahead of it"
	default:
		return message + fmt.Sprintf(", %d of your drafts are ahead of it", ahead)
	}
}

// generationDraft is what a succeeded generation's result version says of its draft: how the
// draft itself ended, why a load would refuse it, and what its last turn spent. It is read as
// get_version reads it, for a caller who may read versions; a version that can't be read, or
// whose definition doesn't say how the draft ended (a Definition v1, a definition withheld),
// has none, since without the definition nothing says whether a load would take it.
func (s *Service) generationDraft(ctx context.Context, identity *Identity, input GetFoundryGenerationInput, versionID string) *FoundryGenerationDraftOutput {
	if !ValidIDs([]string{versionID}) {
		return nil
	}
	req := &foundryv1.GetOntologyVersionRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: versionID}
	if s.AuthorizeFoundry(ctx, identity, req, QueryRead, "GetOntologyVersion") != nil {
		return nil
	}
	response, err := s.Foundry.GetOntologyVersion(ctx, req)
	if err != nil {
		return nil
	}
	version := s.FoundryVersion(input.WorkspaceID, input.OntologyID, response.GetVersion(), false)
	if version.draftStatus == "" {
		return nil
	}
	return &FoundryGenerationDraftOutput{VersionID: version.ID, Status: version.draftStatus, LoadRefusal: version.LoadRefusal, USD: version.draftUSD}
}

// GetFoundryLoad is a load and its newest jobs, as the website's load page shows them.
func (s *Service) GetFoundryLoad(
	ctx context.Context, identity *Identity, call *Call, input GetFoundryLoadInput,
) (GetFoundryLoadOutput, int, error) {
	started := time.Now() // the wait is bounded from here
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.LoadID}) {
		return GetFoundryLoadOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.GetFoundryLoadRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: input.LoadID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"GetFoundryLoad"); err != nil {
		return GetFoundryLoadOutput{}, 0, err
	}
	get := func(ctx context.Context) (*foundryv1.FoundryLoad, error) {
		response, err := s.Foundry.GetFoundryLoad(ctx, req)
		return response.GetLoad(), err
	}
	load, err := get(ctx)
	if err == nil && input.Wait {
		// A ready load still changes while an extract adds documents to it.
		load, err = waitOrTask(ctx, s, started, s.jobWait(), load, func(l *foundryv1.FoundryLoad) bool {
			return l.GetStatus() == "writing" || slices.ContainsFunc(l.GetJobs(), func(job *foundryv1.FoundryGraphJob) bool {
				return job.GetStatus() == "queued" || job.GetStatus() == "running"
			})
		}, get, loadTask{input.WorkspaceID, input.OntologyID, input.LoadID},
			func(l *foundryv1.FoundryLoad) string { return "Load " + l.GetStatus() })
	}
	if err != nil {
		return GetFoundryLoadOutput{}, 0, FoundryError(err)
	}
	out := GetFoundryLoadOutput{
		ContentTrust: contentTrustUntrusted, Load: s.FoundryLoad(input.WorkspaceID, input.OntologyID, load),
		Documents: FoundryLoadDocuments(load.GetDocumentSets()),
		Jobs:      make([]FoundryJobOutput, 0, len(load.GetJobs())),
	}
	out.Sources = FoundryLoadSources(load)
	if left := load.GetRowsLeftOut(); left != nil {
		out.RowsLeftOut = &FoundryLoadRowsLeftOutOutput{Count: left.GetCount(), Mappings: []FoundryMappingRowsLeftOutOutput{}}
		for _, m := range left.GetMappings()[:min(len(left.GetMappings()), maxRowsLeftOutMappings)] {
			out.RowsLeftOut.Mappings = append(out.RowsLeftOut.Mappings, FoundryMappingRowsLeftOutOutput{Mapping: m.GetMapping(), Count: m.GetCount(), Examples: m.GetExamples()})
		}
	}
	for _, job := range load.GetJobs() {
		out.Jobs = append(out.Jobs, FoundryJobOutput{
			ID: job.GetId(), Kind: job.GetKind(), Status: job.GetStatus(), Phase: job.GetPhase(), Progress: FoundryJobProgress(job.GetProgress()),
			Error: job.GetError(), USDMicros: s.cost(job.GetUsdMicros()), CreatedAt: protoTimestamp(job.GetCreatedAt()),
			StartedAt: protoTimestamp(job.GetStartedAt()), FinishedAt: protoTimestamp(job.GetFinishedAt()), Subgraphs: job.GetSubgraphs(),
			LastProgressAt: protoTimestamp(job.GetLastProgressAt()),
		})
	}
	return out, 1, nil
}

// FoundryLoadSources is how fresh each connector load names is, with the tables it holds of
// each (FoundryLoad.connectors and sources); never nil.
func FoundryLoadSources(load *foundryv1.FoundryLoad) []FoundryLoadSourceOutput {
	out := make([]FoundryLoadSourceOutput, 0, len(load.GetConnectors()))
	for _, c := range load.GetConnectors() {
		source := FoundryLoadSourceOutput{
			ConnectorID: c.GetConnectorId(), Name: c.GetName(), Kind: c.GetKind(), Tables: []FoundryLoadTableOutput{},
			SyncedAt: protoTimestamp(c.GetSyncedAt()), Problem: c.GetProblem(), NextSyncAt: protoTimestamp(c.GetNextSyncAt()),
			SyncEverySeconds: c.GetSyncEverySeconds(), Pushed: c.GetPushed(),
		}
		var held time.Time
		for _, t := range load.GetSources() {
			if t.GetConnectorId() != c.GetConnectorId() {
				continue
			}
			table := FoundryLoadTableOutput{Table: t.GetTable(), SyncedAt: protoTimestamp(t.GetSyncedAt()), Coverage: "unknown"}
			if t.GetCoveredFrom() != "" {
				table.Coverage, table.CoveredFrom, table.CoveredThrough = "known", t.GetCoveredFrom(), t.GetCoveredThrough()
			}
			for _, short := range t.GetShort() {
				table.Short = append(table.Short, FoundryLoadShortfallOutput{
					Period: short.GetPeriod(), CountedTable: short.GetCountedTable(), SourceCount: short.SourceCount, ReadCount: short.ReadCount,
				})
			}
			source.Tables = append(source.Tables, table)
			if at := t.GetSyncedAt(); at != nil && (held.IsZero() || at.AsTime().Before(held)) {
				held = at.AsTime()
			}
		}
		if !held.IsZero() {
			source.HeldFrom = held.UTC().Format(time.RFC3339Nano)
		}
		if c.GetLastSyncId() != "" {
			source.LastSync = &FoundryLoadLastSyncOutput{
				ID: c.GetLastSyncId(), Status: EnumName(c.GetLastSyncStatus().String(), "CONNECTOR_SYNC_STATUS_"), FinishedAt: protoTimestamp(c.GetLastSyncFinishedAt()),
			}
		}
		out = append(out, source)
	}
	return out
}

// FoundryLoadDocuments adds up a load's document sets; nil for a load that names none.
func FoundryLoadDocuments(sets []*foundryv1.FoundryLoadDocumentSet) *FoundryLoadDocumentsOutput {
	if len(sets) == 0 {
		return nil
	}
	out := &FoundryLoadDocumentsOutput{Sets: make([]FoundryLoadDocumentSetOutput, 0, len(sets))}
	for _, set := range sets {
		out.Total += set.GetDocuments()
		out.Read += set.GetRead()
		out.NotReadByVersion += set.GetNotRead()
		out.Duplicate += set.GetDuplicate()
		out.Failed += set.GetFailed()
		out.Waiting += set.GetWaiting()
		out.FactsWritten += set.GetFacts()
		out.ValuesWritten += set.GetAttributes()
		out.LeftForReview += set.GetReviews()
		out.NamesUnresolved += set.GetUnresolved()
		out.Sets = append(out.Sets, FoundryLoadDocumentSetOutput{
			SetID: set.GetSetId(), ReadByVersion: set.GetRouted(), Documents: set.GetDocuments(), Read: set.GetRead(),
			NotReadByVersion: set.GetNotRead(), Duplicate: set.GetDuplicate(), Failed: set.GetFailed(), Waiting: set.GetWaiting(),
			FactsWritten: set.GetFacts(), ValuesWritten: set.GetAttributes(), LeftForReview: set.GetReviews(), NamesUnresolved: set.GetUnresolved(),
		})
	}
	return out
}

// FoundryOntology hides the database of an ontology whose project the caller can't read, as the
// website does: clusters.read for a user, a project read grant for a key.
func (s *Service) FoundryOntology(identity *Identity, workspaceID string, o *foundryv1.FoundryOntology) FoundryOntologyOutput {
	out := FoundryOntologyOutput{
		ID: o.GetId(), WorkspaceID: workspaceID, Name: o.GetName(), CurrentVersionID: o.GetCurrentVersionId(),
		URL: s.FoundryLink(workspaceID, "ontology", o.GetId()), ExploreURL: s.FoundryLink(workspaceID, "explore", o.GetId()),
		AskURL:    s.FoundryLink(workspaceID, "ask", o.GetId()),
		CreatedAt: protoTimestamp(o.GetCreatedAt()), PartialAccess: o.GetPartialAccess(),
	}
	if counts := o.GetCounts(); counts != nil {
		documents := counts.GetDocuments()
		out.Documents = &documents
	}
	visible := identity.Allows(workspaceID, o.GetProjectId(), ProjectRead)
	if visible && o.GetTenantId() != "" {
		out.Database, out.DatabaseName, out.ProjectID = "tenant:"+o.GetTenantId(), o.GetDatabaseName(), o.GetProjectId()
	}
	if load := o.GetCurrentLoad(); load != nil {
		out.CurrentLoad = &FoundryLoadRefOutput{ID: load.GetId(), Version: load.GetVersion(), FinishedAt: protoTimestamp(load.GetFinishedAt())}
	}
	if load := o.GetLastLoad(); load != nil {
		out.LastLoad = &FoundryLastLoadOutput{JobID: load.GetJobId(), Status: load.GetStatus(), FinishedAt: protoTimestamp(load.GetFinishedAt())}
	}
	if job := o.GetActiveJob(); job != nil {
		out.ActiveJob = &FoundryActiveJobOutput{Kind: job.GetKind(), LoadID: job.GetLoadId(), Phase: job.GetPhase(), Progress: FoundryJobProgress(job.GetProgress())}
	}
	out.Subgraphs = foundrySubgraphs(o.GetSubgraphs())
	return out
}

// foundrySubgraphs is nil for none, so an output without them leaves the field out.
func foundrySubgraphs(subgraphs []*foundryv1.OntologyVersionSubgraph) []FoundrySubgraphOutput {
	var out []FoundrySubgraphOutput
	for _, sg := range subgraphs {
		out = append(out, FoundrySubgraphOutput{Name: sg.GetName(), Description: sg.GetDescription(), Types: sg.GetTypes()})
	}
	return out
}

// FoundryJobProgress is nil until the job has counted something: the backend always sends one.
func FoundryJobProgress(p *foundryv1.FoundryGraphJobProgress) *FoundryJobProgressOutput {
	if p.GetChunksDone() == 0 && p.GetDocumentsDone() == 0 && p.GetDocumentsTotal() == 0 {
		return nil
	}
	return &FoundryJobProgressOutput{ChunksDone: p.GetChunksDone(), DocumentsDone: p.GetDocumentsDone(), DocumentsTotal: p.GetDocumentsTotal()}
}

// versionChanges is how v differs from its ontology's current version, as the caller reads
// both: nil for a caller who reads part of a load, when v is current or nothing is, when the
// caller may not read the ontology or the current version can't be read, and when the two
// can't be compared (engine.VersionDefinitionChanges).
func (s *Service) versionChanges(ctx context.Context, identity *Identity, input GetFoundryVersionInput, v *foundryv1.OntologyVersion) *FoundryVersionChangesOutput {
	// A grantee reads part of a load and makes no version current: it is told nothing more.
	if v.GetIsCurrent() || identity.IsGrantee != nil && identity.IsGrantee(ctx) {
		return nil
	}
	req := &foundryv1.GetFoundryOntologyRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID}
	if s.AuthorizeFoundry(ctx, identity, req, QueryRead, "GetFoundryOntology") != nil {
		return nil
	}
	ontology, err := s.Foundry.GetFoundryOntology(ctx, req)
	currentID := ontology.GetOntology().GetCurrentVersionId()
	if err != nil || currentID == "" || currentID == v.GetId() {
		return nil
	}
	current, err := s.Foundry.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: currentID})
	if err != nil {
		return nil
	}
	changes, ok := engine.VersionDefinitionChanges(storedVersion(current.GetVersion()), storedVersion(v))
	if !ok {
		return nil
	}
	items := func(list []engine.DefinitionItem) []FoundryDefinitionItemOutput {
		out := make([]FoundryDefinitionItemOutput, 0, len(list))
		for _, item := range list {
			out = append(out, FoundryDefinitionItemOutput{Kind: string(item.Kind), Name: item.Name})
		}
		return out
	}
	return &FoundryVersionChangesOutput{
		AgainstVersionID: currentID, AgainstVersion: current.GetVersion().GetVersion(),
		Added: items(changes.Added), Changed: items(changes.Changed), Removed: items(changes.Removed),
	}
}

// storedVersion is v as the store holds it, its definition whole, for what reads a stored
// version (engine.VersionDefinitionChanges).
func storedVersion(v *foundryv1.OntologyVersion) *foundrymodel.OntologyVersion {
	out := &foundrymodel.OntologyVersion{ID: v.GetId(), Version: int(v.GetVersion()), Format: foundrymodel.OntologyFormatFoundryV1}
	if v.GetFormat() == foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE {
		out.Format = foundrymodel.OntologyFormatAgentBundle
	}
	if v.GetDefinition() != nil {
		// AsMap turns the numbers JSON can't hold into strings, so the definition always encodes.
		out.Definition, _ = json.Marshal(v.GetDefinition().AsMap())
	}
	return out
}

func (s *Service) FoundryVersion(workspaceID, ontologyID string, v *foundryv1.OntologyVersion, withDefinition bool) FoundryVersionOutput {
	return s.foundryVersion(workspaceID, ontologyID, v, withDefinition, false)
}

func (s *Service) foundryVersion(workspaceID, ontologyID string, v *foundryv1.OntologyVersion, withDefinition, grantee bool) FoundryVersionOutput {
	out := FoundryVersionOutput{
		ID: v.GetId(), URL: s.FoundryLink(workspaceID, "ontology", ontologyID, "versions", v.GetId()), Version: v.GetVersion(), Format: "foundry_v1", Source: EnumName(v.GetSource().String(), "ONTOLOGY_SOURCE_"),
		GenerationID: v.GetGenerationId(), Current: v.GetIsCurrent(), CreatedAt: protoTimestamp(v.GetCreatedAt()),
		DocumentSetIDs: append([]string{}, v.GetDocumentSetIds()...), Subgraphs: foundrySubgraphs(v.GetSubgraphs()), SplitAvailable: v.GetSplitAvailable(),
	}
	// A version from before formats is Definition v1.
	if v.GetFormat() == foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE {
		out.Format = "agent_bundle"
	}
	if v.GetDefinition() == nil {
		return out
	}
	definition := v.GetDefinition().AsMap()
	// An agent bundle's draft is the agent's working state: each item's rationale and
	// evidence, and both files again. It is review data and most of a bundle's size, so it is
	// left out before the one encoding, which LoadRefusal reads (it decodes the whole
	// Definition but reads none of the draft) and get_version measures. What the draft left
	// out of its sources is kept, beside the questions: with the sets no route reads, it is
	// how a caller learns what the version does not read.
	if out.Format == "agent_bundle" {
		out.draftStatus, _ = definition["status"].(string)
		if usage, ok := definition["usage"].(map[string]any); ok {
			if usd, ok := usage["usd"].(float64); ok && usd != 0 && s.ShowsCosts {
				out.draftUSD = &usd
			}
		}
		s.withoutUsage(definition)
		view, _ := definition["draft"].(map[string]any)
		draft, _ := view["draft"].(map[string]any)
		delete(definition, "draft")
		if leftOut, ok := draft["left_out"].([]any); ok && len(leftOut) > 0 {
			definition["left_out"] = leftOut
		}
		// Mappings that can't be read don't say which sets are read: nothing is said of it.
		mappings, _ := definition["mappings_toml"].(string)
		if routes, err := engine.ParseDocumentRoutes(mappings); err == nil {
			reads := &FoundryVersionReadsOutput{ReadSetIDs: []string{}, UnreadSetIDs: []string{}}
			for _, set := range out.DocumentSetIDs {
				if routes.Routes(set) {
					reads.ReadSetIDs = append(reads.ReadSetIDs, set)
					continue
				}
				reads.UnreadSetIDs = append(reads.UnreadSetIDs, set)
			}
			out.DocumentReads = reads
		}
	}
	// AsMap turns the numbers JSON can't hold into strings, so the definition always encodes.
	raw, _ := json.Marshal(definition)
	if withDefinition {
		out.Definition, out.definitionBytes = definition, len(raw)
	}
	// The API withholds rule evaluation from grantees, so their definition cannot tell us
	// whether create_load would refuse the stored version.
	if grantee {
		return out
	}
	stored := &foundrymodel.OntologyVersion{ID: v.GetId(), Format: foundrymodel.OntologyFormatFoundryV1, Definition: raw}
	if out.Format == "agent_bundle" {
		stored.Format = foundrymodel.OntologyFormatAgentBundle
	}
	if v.GetGenerationId() != "" {
		stored.GenerationID = new(v.GetGenerationId())
	}
	// The backend refuses a definition that doesn't read as an internal error.
	refusal, err := engine.LoadRefusal(stored)
	if err != nil {
		refusal = "Foundry can't read this version's definition"
	}
	out.LoadRefusal = refusal
	return out
}

func (s *Service) FoundryLoad(workspaceID, ontologyID string, load *foundryv1.FoundryLoad) FoundryLoadOutput {
	out := FoundryLoadOutput{
		ID: load.GetId(), URL: s.FoundryLink(workspaceID, "ontology", ontologyID, "loads", load.GetId()), VersionID: load.GetVersionId(), Version: load.GetVersion(), Status: load.GetStatus(), Current: load.GetCurrent(),
		Origin: load.GetOrigin(), CreatedAt: protoTimestamp(load.GetCreatedAt()), FinishedAt: protoTimestamp(load.GetFinishedAt()),
		USDMicros: s.cost(load.GetUsdMicros()), IngestViolations: load.IngestViolations, Unread: foundryLoadUnread(load.GetUnread()),
		Continuable: load.GetContinuable(),
	}
	if load.GetCurrent() {
		out.Subgraphs, out.SubgraphsCut = FoundryLoadSubgraphs(load.GetSubgraphs())
		out.RemapVersionID = load.GetRemapVersionId()
	}
	return out
}

// maxLoadSubgraphsBytes bounds a load's subgraphs as JSON, so a split ontology's load stays a
// small tool result (the ontology agent's own cap on one).
const maxLoadSubgraphsBytes = 6144

// FoundryLoadSubgraphs is the current load's subgraphs as a tool result says them, within
// maxLoadSubgraphsBytes: past it, every subgraph's shared_with is dropped first, then the last
// subgraphs until the rest fit, cut counting those left out.
func FoundryLoadSubgraphs(rows []*foundryv1.FoundryLoadSubgraph) (out []FoundryLoadSubgraphOutput, cut int) {
	for _, row := range rows {
		out = append(out, FoundryLoadSubgraphOutput{
			Name: row.GetName(), Status: EnumName(row.GetStatus().String(), "FOUNDRY_LOAD_SUBGRAPH_STATUS_"), JobID: row.GetJobId(),
			JobKind: row.GetJobKind(), LoadedAt: protoTimestamp(row.GetLoadedAt()), Error: row.GetError(), Tables: row.GetTables(),
			TablesBehind: row.GetTablesBehind(), DocumentsWaiting: row.GetDocumentsWaiting(), SharedWith: row.GetSharedWith(),
			Blocked: row.GetBlocked(), Unsettled: row.GetUnsettled(), RefreshLoadID: row.GetRefreshLoadId(),
		})
	}
	size := func() int {
		b, _ := json.Marshal(out)
		return len(b)
	}
	if size() <= maxLoadSubgraphsBytes {
		return out, 0
	}
	for i := range out {
		out[i].SharedWith = nil
	}
	for len(out) > 0 && size() > maxLoadSubgraphsBytes {
		out, cut = out[:len(out)-1], cut+1
	}
	return out, cut
}

// foundryLoadUnread is what the model left unread of a load, nil when nothing.
func foundryLoadUnread(u *foundryv1.FoundryLoadUnread) *FoundryLoadUnreadOutput {
	if u.GetDocuments() == 0 {
		return nil
	}
	return &FoundryLoadUnreadOutput{Documents: u.GetDocuments(), ModelFailure: u.GetModelFailure(), Reason: u.GetReason(),
		RereadAt: protoTimestamp(u.GetRereadAt())}
}

func (s *Service) FoundryGeneration(workspaceID, ontologyID string, gen *foundryv1.OntologyGeneration) FoundryGenerationOutput {
	out := FoundryGenerationOutput{
		ID: gen.GetId(), URL: s.FoundryLink(workspaceID, "ontology", ontologyID, "generations", gen.GetId()), Status: EnumName(gen.GetStatus().String(), "ONTOLOGY_GENERATION_STATUS_"), Title: gen.GetTitle(), Goal: gen.GetGoal(),
		Tables: make([]FoundryTableRefOutput, 0, len(gen.GetTables())), DocumentSetIDs: append([]string{}, gen.GetDocumentSetIds()...),
		Files:           make([]FoundryFileRefOutput, 0, len(gen.GetDocuments())),
		ResultVersionID: gen.GetResultVersionId(), Error: gen.GetError(), Attempts: gen.GetAttempts(),
		CreatedAt: protoTimestamp(gen.GetCreatedAt()), StartedAt: protoTimestamp(gen.GetStartedAt()), FinishedAt: protoTimestamp(gen.GetFinishedAt()),
		Model: gen.GetModel(),
	}
	if gen.GetStatus() == foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED {
		out.NextAttemptAt = protoTimestamp(gen.GetNextAttemptAt())
		if gen.QueueAhead != nil {
			out.QueueAhead = new(gen.GetQueueAhead())
		}
	}
	for _, table := range gen.GetTables() {
		out.Tables = append(out.Tables, FoundryTableRefOutput{ConnectorID: table.GetConnectorId(), Table: table.GetTable()})
	}
	for _, file := range gen.GetDocuments() {
		out.Files = append(out.Files, FoundryFileRefOutput{DocumentID: file.GetId(), SetID: file.GetSetId()})
	}
	for _, q := range gen.GetQuestions() {
		question := FoundryGenerationQuestionOutput{
			ID: q.GetId(), Header: q.GetHeader(), Text: q.GetText(), Items: append([]string{}, q.GetItems()...), Options: []FoundryQuestionOptionOutput{},
			Multiple: q.GetMultiple(), Recommended: q.GetRecommended(), Blocking: q.GetBlocking(),
		}
		for _, o := range q.GetOptions() {
			question.Options = append(question.Options, FoundryQuestionOptionOutput{Label: o.GetLabel(), Description: o.GetDescription()})
		}
		if a := q.GetAnswer(); a != nil {
			question.Answer = &FoundryQuestionAnswerOutput{Options: append([]string{}, a.GetOptions()...), Text: a.GetText()}
		}
		question.LeftToAgent = q.GetLeftToAgent()
		out.Questions = append(out.Questions, question)
	}
	out.AskedAt, out.QuestionRound, out.AnswersDueAt = protoTimestamp(gen.GetAskedAt()), gen.GetQuestionRound(), protoTimestamp(gen.GetAnswersDueAt())
	if revision := gen.GetRevision(); revision != nil {
		out.Revision = &FoundryRevisionOutput{
			ParentVersionID: revision.GetParentVersionId(), DryRun: revision.GetDryRun(), Split: revision.GetSplit(), ResultWithheld: revision.GetResultWithheld(),
		}
		if revision.GetResultJson() != "" {
			out.Revision.Result = s.withoutUsage(UntrustedJSON(revision.GetResultJson()))
		}
	}
	if p := gen.GetPropose(); p != nil {
		out.Proposal = &FoundryProposalOutput{Kind: p.GetKind(), PlanID: p.GetProposedPlanId(), VersionID: p.GetVersionId()}
	}
	return out
}
