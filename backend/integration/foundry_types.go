package integration

import (
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

type ListFoundryOntologiesInput struct {
	WorkspaceID string `json:"workspace_id,omitempty" jsonschema:"Helix workspace identifier. May be empty when the caller has only one workspace (a service key always does)."`
	PageToken   string `json:"page_token,omitempty" jsonschema:"Opaque continuation token from the previous call."`
}

// WorkspaceInput is the input of a tool that acts in one Workspace. An empty workspace_id is
// the caller's only Workspace (Identity.onlyWorkspace): a service key's own, which has no tool
// that lists workspaces, or the one a user belongs to.
type WorkspaceInput interface{ Workspace() *string }

func (in *ListFoundryOntologiesInput) Workspace() *string { return &in.WorkspaceID }

func (in *OntologyInput) Workspace() *string { return &in.WorkspaceID }

func (in *FoundryWorkspaceInput) Workspace() *string { return &in.WorkspaceID }

func (in *GetFoundrySyncInput) Workspace() *string { return &in.WorkspaceID }

func (in *FoundryConnectInput) Workspace() *string { return &in.WorkspaceID }

func (in *GetFoundrySignInInput) Workspace() *string { return &in.WorkspaceID }

func (in *RecallInput) Workspace() *string { return &in.WorkspaceID }

type FoundryWorkspaceInput struct {
	WorkspaceID string `json:"workspace_id,omitempty" jsonschema:"Helix workspace identifier. May be empty when the caller has only one workspace (a service key always does)."`
}

type OntologyInput struct {
	WorkspaceID string `json:"workspace_id,omitempty" jsonschema:"Helix workspace identifier. May be empty when the caller has only one workspace (a service key always does)."`
	OntologyID  string `json:"ontology_id" jsonschema:"Foundry ontology identifier."`
}

type GetFoundryVersionInput struct {
	OntologyInput
	VersionID string `json:"version_id" jsonschema:"Ontology version identifier."`
}

type ReadFoundryGraphInput struct {
	OntologyInput
	LoadID        string           `json:"load_id,omitempty" jsonschema:"Load to read; the ontology's current load when empty."`
	Reads         []map[string]any `json:"reads" jsonschema:"1 to 20 reads, each an object with exactly one key: entity, pattern, explain, violations, evidence or query. helix_foundry_read_guide with a kind returns its schema."`
	WorkflowRunID string           `json:"use_case_run_id,omitempty" jsonschema:"An open run of a use case (helix_foundry_start_use_case_run) to record this call under; empty for none."`
	ValidAt       string           `json:"valid_at,omitempty" jsonschema:"Read as of this day, YYYY-MM-DD, not after today (UTC); empty for now. Evidence then leaves out quotes of documents dated after it or whose date couldn't be read, and rows the load didn't know by then, and flags an undated document's quote undated; reads that can only show the load as it is now (entity, pattern, explain, violations, query) are refused with current_only."`
}

// FoundryEntityInput names an entity as a read does: its type and exactly one of id, key and
// name; with a key or a name the type may be left out.
type FoundryEntityInput struct {
	Type string `json:"type,omitempty" jsonschema:"The entity's type in the ontology; with key or name it may be left out, to find the entity among every type."`
	ID   string `json:"id,omitempty" jsonschema:"Its id as reads return it: a keyed type's key encoding (such as sapp.example.com for the key app.example.com) or a named type's name. Give exactly one of id, key and name."`
	Key  any    `json:"key,omitempty" jsonschema:"Its key's plain values as the source holds them: the value alone for a key of one property (such as app.example.com or 42), or an object of each key property's value."`
	Name string `json:"name,omitempty" jsonschema:"A name in any spelling."`
}

type AskFoundryInput struct {
	OntologyInput
	Question      string              `json:"question" jsonschema:"The question, in plain language, each date written in full (2026-03-14)."`
	ClientToken   string              `json:"client_token" jsonschema:"A unique string of at most 64 characters. The same token returns the same question instead of asking again, so a retry is safe."`
	ThreadID      string              `json:"thread_id,omitempty" jsonschema:"A question's thread_id, to continue that conversation; empty starts a new one."`
	Focus         *FoundryEntityInput `json:"focus,omitempty" jsonschema:"The entity the question is about."`
	LoadID        string              `json:"load_id,omitempty" jsonschema:"Load to ask; the ontology's current load when empty."`
	WorkflowRunID string              `json:"use_case_run_id,omitempty" jsonschema:"An open run of a use case (helix_foundry_start_use_case_run) to record this call under; empty for none."`
	ValidAt       string              `json:"valid_at,omitempty" jsonschema:"Answer as of this day, YYYY-MM-DD, not after today (UTC); empty for now. Entities are read as they were then and documents dated after it are left out; reads that can only show the load as it is now (queries, searches for entities) are refused, never answered as of now instead. A follow-up takes its thread's day; anyone who reads the load through grants can't ask as of a day."`
	Scope         *FoundryScopeIO     `json:"scope,omitempty" jsonschema:"Which subgraphs the answer reads, on an ontology whose load's version declares them (helix_foundry_get_ontology's current_load.subgraphs). Leave it out to keep the thread's, or, starting a thread, to route."`
}

// The modes of a question's scope (FoundryScopeIO.Mode).
const (
	scopeAuto = "auto"
	scopePick = "pick"
	scopeAll  = "all"
)

// FoundryScopeIO is a question's scope as helix_foundry_ask takes it and a question returns it
// as sent: auto, all, or pick with the subgraphs it names. Only pick names subgraphs (askScope).
type FoundryScopeIO struct {
	Mode      string   `json:"mode" jsonschema:"auto: the answer starts from the subgraphs it needs and reads others when it misses; pick: it reads only the subgraphs named; all: it reads every subgraph."`
	Subgraphs []string `json:"subgraphs,omitempty" jsonschema:"With mode pick only: the subgraphs to read, 1 to 16 names of the load's version's, each once."`
}

// errScopeSubgraphs refuses subgraphs sent with auto or all, or a pick that names none.
var errScopeSubgraphs = detailedToolError{code: errCodeInvalidArguments, message: `scope.subgraphs goes with mode "pick" only`}

// askScope is in as the API takes it: nil when none is sent, which keeps the thread's. The API
// checks a pick's names against the load's version; only their pairing with the mode is
// checked here, as the API's oneof can't say it.
func askScope(in *FoundryScopeIO) (*foundryv1.FoundryQuestionScope, error) {
	if in == nil {
		return nil, nil
	}
	if pick := in.Mode == scopePick; pick && len(in.Subgraphs) == 0 || !pick && in.Subgraphs != nil {
		return nil, errScopeSubgraphs
	}
	switch in.Mode {
	case scopeAuto:
		return &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_Auto_{Auto: &foundryv1.FoundryQuestionScope_Auto{}}}, nil
	case scopeAll:
		return &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_All_{All: &foundryv1.FoundryQuestionScope_All{}}}, nil
	case scopePick:
		return &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_Pick_{
			Pick: &foundryv1.FoundryQuestionScope_Pick{Subgraphs: in.Subgraphs}}}, nil
	}
	return nil, detailedToolError{code: errCodeInvalidArguments, message: `scope.mode is "auto", "pick" or "all"`}
}

// questionScope is the scope a question was sent, as a question returns it; nil when none was.
func questionScope(scope *foundryv1.FoundryQuestionScope) *FoundryScopeIO {
	switch mode := scope.GetMode().(type) {
	case *foundryv1.FoundryQuestionScope_Auto_:
		return &FoundryScopeIO{Mode: scopeAuto}
	case *foundryv1.FoundryQuestionScope_All_:
		return &FoundryScopeIO{Mode: scopeAll}
	case *foundryv1.FoundryQuestionScope_Pick_:
		return &FoundryScopeIO{Mode: scopePick, Subgraphs: mode.Pick.GetSubgraphs()}
	}
	return nil
}

type GetFoundryQuestionInput struct {
	OntologyInput
	QuestionID string `json:"question_id" jsonschema:"The question's id, as helix_foundry_ask returned it."`
	// IncludeOutputs adds visual_outputs: up to 512 KiB, so off unless asked.
	IncludeOutputs bool `json:"include_outputs,omitempty" jsonschema:"Also return visual_outputs: the rows each of the answer's visuals showed, as recorded when it was answered (up to 512 KiB in all). Off by default, which keeps the answer to a few KB."`
}

// CancelFoundryQuestionInput names the question to stop: get_question's input without its
// include_outputs, which a cancel has no use for.
type CancelFoundryQuestionInput struct {
	OntologyInput
	QuestionID string `json:"question_id" jsonschema:"The question's id, as helix_foundry_ask returned it."`
}

type GetFoundryGenerationInput struct {
	OntologyInput
	GenerationID string `json:"generation_id" jsonschema:"The generation's id, as helix_foundry_get_ontology or a generate_ontology or revise_version action returned it."`
	Wait         bool   `json:"wait,omitempty" jsonschema:"Wait up to 25 s while it is queued or running, then return it either way. A draft runs for a long time: check once when asked, and don't keep calling it until it ends. A revision (revise_version) runs for a minute or two: follow it until it ends."`
	// Compact is for an outside agent's checks with wait. Founder is never offered it (the agent
	// package takes it out of the schema and the call): it reads a generation's sources here.
	// Neither description names the API sources it also leaves out: a host without them
	// names them nowhere.
	Compact bool `json:"compact,omitempty" jsonschema:"Leave out what every call repeats: goal is absent, tables, files and document_set_ids are empty lists whatever it drafts from, and no other field says what it reads. For checking again with wait; call once without it to read them."`
}

type GetFoundryLoadInput struct {
	OntologyInput
	LoadID string `json:"load_id" jsonschema:"The load's id, as helix_foundry_get_ontology or a create_load action returned it."`
	Wait   bool   `json:"wait,omitempty" jsonschema:"Wait up to 25 s while it is writing or one of its jobs is queued or running, then return it either way. A load runs for minutes: check once when asked, and don't keep calling it until it ends."`
}

type ListFoundryDocumentsInput struct {
	OntologyInput
	SetID     string `json:"set_id,omitempty" jsonschema:"Every document of this document set of the workspace, without extraction; when empty, the documents the ontology reads, each with its extraction."`
	PageToken string `json:"page_token,omitempty" jsonschema:"Opaque continuation token from the previous call."`
}

// GetFoundryDocumentTextInput names one document the ontology reads.
type GetFoundryDocumentTextInput struct {
	OntologyInput
	DocumentID string `json:"document_id" jsonschema:"The document's id, as a document list returned it."`
}

type ListFoundryQuestionsInput struct {
	OntologyInput
	ThreadID  string `json:"thread_id,omitempty" jsonschema:"Only this thread's questions; every question when empty."`
	PageToken string `json:"page_token,omitempty" jsonschema:"Opaque continuation token from the previous call."`
}

type ListFoundryReviewDecisionsInput struct {
	OntologyInput
	PageToken string `json:"page_token,omitempty" jsonschema:"Opaque continuation token from the previous call."`
}

type ListFoundryReviewsInput struct {
	OntologyInput
	ReviewKeys []string `json:"review_keys,omitempty" jsonschema:"Only these reviews, by review_key, at most 50; never with page_token."`
	PageToken  string   `json:"page_token,omitempty" jsonschema:"Opaque continuation token from the previous call, of the same load: once another load is current it is refused, and the list starts again."`
	LoadID     string   `json:"load_id,omitempty" jsonschema:"The load to read: empty for the current load, or a staged load (origin staged) that is ready or partial. A staged load's reviews are read only: settle_review acts on the current load."`
}

type GetFoundrySyncInput struct {
	WorkspaceID string `json:"workspace_id,omitempty" jsonschema:"Helix workspace identifier. May be empty when the caller has only one workspace (a service key always does)."`
	ConnectorID string `json:"connector_id" jsonschema:"Foundry connector identifier."`
	SyncID      string `json:"sync_id" jsonschema:"The sync's id, as helix_foundry_list_connectors (last_sync) or a sync_connector action returned it."`
	Wait        bool   `json:"wait,omitempty" jsonschema:"Wait up to 25 s while it is queued or running, then return it either way; call again until it ends."`
}

type FoundryLoadRefOutput struct {
	ID         string `json:"id"`
	Version    string `json:"version"`
	FinishedAt string `json:"finished_at,omitempty"`
	// Subgraphs are the load's version's, which a question of the load is asked with: it may
	// not be the current version. Only get_ontology reads that version, and names to a caller
	// with partial access only the subgraphs its subgraph grants give, which it picks among.
	Subgraphs []string `json:"subgraphs,omitempty" jsonschema:"The names of the subgraphs the load's version declares, in name order: what helix_foundry_ask's scope may pick from when it asks this load. Only helix_foundry_get_ontology returns it; absent when the version declares none. With partial_access it lists only the subgraphs the caller's subgraph grants give, and a pick may name only those (absent when none do: ask with auto or all)."`
}

type FoundryLastLoadOutput struct {
	JobID      string `json:"job_id"`
	Status     string `json:"status"`
	FinishedAt string `json:"finished_at,omitempty"`
}

type FoundryActiveJobOutput struct {
	Kind     string                    `json:"kind"`
	LoadID   string                    `json:"load_id,omitempty"`
	Phase    string                    `json:"phase"`
	Progress *FoundryJobProgressOutput `json:"progress,omitempty"`
}

type FoundryOntologyOutput struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Name        string `json:"name"`
	// URL, ExploreURL and AskURL open the ontology, its Explorer and Ask in Foundry; every
	// link is empty on a stamp that doesn't name the website (mcp.foundry_url).
	URL        string `json:"url,omitempty"`
	ExploreURL string `json:"explore_url,omitempty"`
	AskURL     string `json:"ask_url,omitempty"`
	// Database is the tenant:<id> reference helix_execute_read_query takes; it, the
	// project and the database name are empty for a caller who can't read the project.
	Database         string `json:"database,omitempty"`
	DatabaseName     string `json:"database_name,omitempty"`
	ProjectID        string `json:"project_id,omitempty"`
	CurrentVersionID string `json:"current_version_id,omitempty"`
	// Subgraphs are its current version's.
	Subgraphs []FoundrySubgraphOutput `json:"subgraphs,omitempty" jsonschema:"The subgraphs its current version declares (for a grantee, its load's version), in name order; absent when it declares none."`
	// PartialAccess: source grants give the caller only some of what the current load holds. Its
	// reads see that part, and refuse to filter, order, group or count by the rest.
	PartialAccess bool                    `json:"partial_access,omitempty"`
	CurrentLoad   *FoundryLoadRefOutput   `json:"current_load,omitempty"`
	LastLoad      *FoundryLastLoadOutput  `json:"last_load,omitempty"`
	ActiveJob     *FoundryActiveJobOutput `json:"active_job,omitempty"`
	// Documents is nil when the count is withheld: a grantee is never told it, so nil is
	// unknown, never 0.
	Documents *int32 `json:"documents,omitempty" jsonschema:"Documents stored in the document sets the ontology's reading version was given (the current load's version, else the current version; 0 with neither), whether or not a load read them. Absent when it isn't counted for the caller: one that reads the ontology through source grants (a scoped key, a restricted member or a partner app), whether they cover all of its current load or part of it, so absence means unknown, never none, and partial_access doesn't tell the two apart. Such a caller lists the documents it may read with helix_foundry_list_documents."`
	CreatedAt string `json:"created_at"`
}

type ListFoundryOntologiesOutput struct {
	ContentTrust string                  `json:"content_trust"`
	Ontologies   []FoundryOntologyOutput `json:"ontologies"`
	NextPage     string                  `json:"next_page_token,omitempty"`
}

type FoundryVersionOutput struct {
	ID      string `json:"id"`
	URL     string `json:"url,omitempty"`
	Version int32  `json:"version"`
	// Format is agent_bundle (the ontology agent's draft) or foundry_v1.
	Format       string `json:"format"`
	Source       string `json:"source"`
	GenerationID string `json:"generation_id,omitempty"`
	Current      bool   `json:"current"`
	CreatedAt    string `json:"created_at"`
	// DocumentSetIDs is its scope: the document sets it was given, whose documents its loads
	// hold. Which of them its loads read for facts is DocumentReads.
	DocumentSetIDs []string                `json:"document_set_ids"`
	Subgraphs      []FoundrySubgraphOutput `json:"subgraphs,omitempty" jsonschema:"The subgraphs it declares, in name order: named parts of the ontology each of its types, relations, rules and constraints belongs to. Absent when it declares none."`
	// SplitAvailable is set only on a version read whole, as LoadRefusal is.
	SplitAvailable bool `json:"split_available,omitempty" jsonschema:"revise_version takes a partition of this version into subgraphs: the stamp splits ontologies, and it is a finished agent draft. Only a version read whole says it; absent otherwise."`
	// DocumentReads says which sets of the scope its extraction routes read. Like the
	// definition, it is set only on an agent bundle read whole: a listed version has none
	// whatever it reads, and so has one whose mappings can't be read.
	DocumentReads *FoundryVersionReadsOutput `json:"document_reads,omitempty"`
	// Tables names the synced tables an agent bundle's definition knows only by an id. Only
	// get_version sets it.
	Tables []FoundryVersionTableOutput `json:"tables,omitempty" jsonschema:"The synced tables its generation drafted from, each with the id (source_id, src_ and 16 hex digits) its definition names the table by, in mappings_toml and at the start of a left_out entry. Only helix_foundry_get_version returns it; absent for a version no generation drafted, one drafted from no synced table, and a caller who can't read its generation."`
	// LoadRefusal is why create_load refuses the version, the backend's own words; empty
	// when it would load it. A listed version or a version read by a grantee has none
	// whether it would load or not.
	LoadRefusal string `json:"load_refusal,omitempty"`
	// The description keeps this schema an object: an any's schema without one marshals as true,
	// which some clients refuse.
	Definition any `json:"definition,omitempty" jsonschema:"Untrusted ontology definition, in the shape format names. An agent bundle's questions are the draft's open questions: a question's default is the agent's suggestion, not a decision, so read what the draft does from its files and document_reads. Its left_out lists what the draft left out of the sources it was given, each {what, reason} and, when the agent said, because (helix_foundry_get_version gives its three shapes): what starts with a source's id, then names the field when it is one. A synced table's id is src_ and 16 hex digits, and its entry also has connector_id and table (the version's tables lists every one); a table file's is its document id, which helix_foundry_list_documents names; a document set's is the set's id, which helix_foundry_get_ontology names."`
	// Changes is how the version differs from the ontology's current version. Only get_version
	// sets it.
	Changes *FoundryVersionChangesOutput `json:"changes,omitempty" jsonschema:"How this version differs from the ontology's current version by what each defines: types, each property of a type (Type.prop), links, relations, table mappings, document routes, People enrichment, rules and constraints, added, changed (other than its description) and removed. Before making it current, tell the user what it removes: new loads no longer write those, and making an agent draft current deletes the review decisions on a type or property it removes for good. A renamed item is one removed and one added. Only helix_foundry_get_version returns it; absent for the current version, when nothing is current, when the two are of different formats or either doesn't read, and for a caller who reads part of a load."`
	// definitionBytes is the size of Definition encoded, for get_version's cap.
	definitionBytes int
	// draftStatus is how an agent bundle's own draft ended (its definition's status: done or
	// budget_exhausted), and draftUSD what its definition's usage says the turn that stored it
	// spent, nil when it says none. Both are for get_generation's draft, and empty for a
	// version read without its definition and for a Definition v1.
	draftStatus string
	draftUSD    *float64
}

// FoundryVersionChangesOutput is a version against the current version
// (engine.VersionDefinitionChanges), each list in kind order, then by name.
type FoundryVersionChangesOutput struct {
	AgainstVersionID string                        `json:"against_version_id" jsonschema:"The current version, which it is compared with."`
	AgainstVersion   int32                         `json:"against_version" jsonschema:"The current version's number."`
	Added            []FoundryDefinitionItemOutput `json:"added" jsonschema:"What this version defines and the current version doesn't."`
	Changed          []FoundryDefinitionItemOutput `json:"changed" jsonschema:"What both define, differently."`
	Removed          []FoundryDefinitionItemOutput `json:"removed" jsonschema:"What the current version defines and this version doesn't."`
}

// FoundryDefinitionItemOutput is one thing a version defines.
type FoundryDefinitionItemOutput struct {
	Kind string `json:"kind" jsonschema:"type, prop, link, relation, mapping (a table mapping), route (a document route), enrichment (People enrichment), rule or constraint."`
	Name string `json:"name" jsonschema:"Its name; a prop's is Type.prop."`
}

// FoundrySubgraphOutput is one subgraph a version declares, with how many of its types belong
// to it.
type FoundrySubgraphOutput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Types       int32  `json:"types"`
}

// FoundryVersionReadsOutput splits a version's scope by whether an extraction route of its
// mappings reads the set.
type FoundryVersionReadsOutput struct {
	// ReadSetIDs are the sets a route reads: a load extracts names and facts from their documents.
	ReadSetIDs []string `json:"read_set_ids"`
	// UnreadSetIDs are the sets no route reads: a load stores their documents, whose text stays
	// searchable, and extracts nothing from them, so they add nothing to the graph.
	UnreadSetIDs []string `json:"unread_set_ids"`
}

// FoundryVersionTableOutput is a synced table by the id an agent bundle names it by
// (engine.TableSourceID). ConnectorID and Table are what generate_ontology's tables and
// helix_foundry_list_connectors call it.
type FoundryVersionTableOutput struct {
	SourceID    string `json:"source_id"`
	ConnectorID string `json:"connector_id"`
	Table       string `json:"table"`
}

type FoundryLoadOutput struct {
	ID               string  `json:"id"`
	URL              string  `json:"url,omitempty"`
	VersionID        string  `json:"version_id"`
	Version          string  `json:"version"`
	Status           string  `json:"status"`
	Current          bool    `json:"current"`
	Origin           string  `json:"origin,omitempty" jsonschema:"user (a person's load), refresh (a changed table queued it) or staged (written beside the current load and not made current yet: set_current_load promotes it, delete_load discards it)."`
	CreatedAt        string  `json:"created_at"`
	FinishedAt       string  `json:"finished_at,omitempty"`
	Continuable      bool    `json:"continuable,omitempty" jsonschema:"True for a failed or partial load that retry_load can continue, keeping what it wrote; absent otherwise."`
	USDMicros        *int64  `json:"usd_micros,omitempty" jsonschema:"What its jobs spent on models, in millionths of a US dollar; 0 when nothing was charged, as on a model counted at no cost."`
	IngestViolations *uint64 `json:"ingest_violations,omitempty"`
	// Unread is its documents the model failed; absent when it failed none.
	Unread *FoundryLoadUnreadOutput `json:"unread,omitempty" jsonschema:"Documents the model failed to read: absent when it failed none. They are not in the graph (no names or facts of them), so a load with unread documents is not complete: say how many went unread and why. A ready or partial load with them reads as ready, N documents not read (reason). A load whose every document the model failed is failed, its load job's error saying so."`
	// Subgraphs is where each subgraph of the current load stands; absent on every other load.
	Subgraphs []FoundryLoadSubgraphOutput `json:"subgraphs,omitempty" jsonschema:"Only on the current load whose version declares subgraphs, where the deployment splits ontologies: each subgraph, where it stands and whether reload_subgraphs can bring it up to date. Absent on every other load, and to a caller reading through source grants."`
	// SubgraphsCut is how many subgraphs were left out to keep the result small.
	SubgraphsCut int `json:"subgraphs_cut,omitempty" jsonschema:"How many subgraphs were left out of subgraphs to keep the result small (their shared_with is dropped first); the site's Loads page lists them all."`
	// RemapVersionID is the version reload_subgraphs can move the load to in place.
	RemapVersionID string `json:"remap_version_id,omitempty" jsonschema:"The ontology's current version, when it differs from this current load's, both declare subgraphs and moving a load in place is on: reload_subgraphs with it as version_id moves the load to it, when the versions differ only inside the subgraphs reloaded. Absent otherwise: load the version in full."`
}

// FoundryLoadSubgraphOutput is one subgraph of the current load.
type FoundryLoadSubgraphOutput struct {
	Name             string   `json:"name"`
	Status           string   `json:"status" jsonschema:"ready (the newest job that covers it wrote it, nothing waits), partial (documents of its routes still wait to be read), failed (that job failed: error says why) or reloading (a live job covers it)."`
	JobID            string   `json:"job_id,omitempty" jsonschema:"The job that covers it: the newest load, apply or reload of it, or the live one."`
	JobKind          string   `json:"job_kind,omitempty" jsonschema:"load, apply or reload."`
	LoadedAt         string   `json:"loaded_at,omitempty"`
	Error            string   `json:"error,omitempty"`
	Tables           int32    `json:"tables" jsonschema:"The connector tables its mappings read."`
	TablesBehind     int32    `json:"tables_behind" jsonschema:"How many of them were synced since the load read them: reload_subgraphs brings them up to date."`
	DocumentsWaiting int32    `json:"documents_waiting" jsonschema:"Its routes' documents the load waits for."`
	SharedWith       []string `json:"shared_with,omitempty" jsonschema:"Other subgraphs whose mappings read one of its tables: reloading it diffs their rows of those tables too."`
	Blocked          string   `json:"blocked,omitempty" jsonschema:"Why it can't be reloaded now, in words: offer a full load (create_load) instead. Absent when it can."`
	Unsettled        uint64   `json:"unsettled,omitempty" jsonschema:"Rows the covering job left waiting for entities another subgraph removed: reloading the subgraphs it uses settles them."`
	RefreshLoadID    string   `json:"refresh_load_id,omitempty" jsonschema:"A failed reload that may have written part of its subgraphs: the full load Helix queued in its place."`
}

// FoundryLoadUnreadOutput is a load's documents the model failed.
type FoundryLoadUnreadOutput struct {
	Documents    int32  `json:"documents" jsonschema:"How many documents went unread because the model failed them."`
	ModelFailure string `json:"model_failure,omitempty" jsonschema:"How the model failed most of them: quota, rate_limited, unavailable, timeout, auth, permission, not_found, unsupported, context_too_long and so on; absent when it wasn't recorded."`
	Reason       string `json:"reason" jsonschema:"A few words for why: provider quota, provider account, provider busy, too long for the model, model declined, model error, or model failed."`
	RereadAt     string `json:"reread_at,omitempty" jsonschema:"When Helix reads them again on its own (RFC 3339), for the current load whose provider's quota, account or business is to blame: retried 15 minutes after the job that left them, then doubling up to every 6 hours, for about a week. Absent when the next job into the load or a new load reads them."`
}

// FoundryJobOutput is one job of a load: the load job that writes it, an extract that adds
// documents to it, or the delete that removes it.
type FoundryJobOutput struct {
	ID string `json:"id"`
	// Kind is load, extract, apply, resend, reload or delete.
	Kind string `json:"kind" jsonschema:"load (writes the load: its tables, then its documents), extract (adds documents to it), apply (brings its tables up to their newest sync in place), resend (sends documents it holds again after a review decision), reload (brings the subgraphs it names up to their tables' newest sync in place) or delete (removes it)."`
	// Subgraphs are a reload's selection.
	Subgraphs []string `json:"subgraphs,omitempty" jsonschema:"A reload's subgraphs; absent on every other kind."`
	// Status is queued, running, succeeded, budget_exhausted, failed or cancelled.
	Status string `json:"status"`
	// Phase is provisioning, ingest, documents or finishing; deleting for a
	// delete. The worker never writes provisioning: a running job there is
	// preparing its attempt, and a retry keeps the phase it reached.
	Phase    string                    `json:"phase" jsonschema:"The step the job is on. provisioning: a load or apply job not started yet, parked while People enrichment looks people up, or, running, preparing its attempt (usually under a second). ingest: writing the tables' rows. documents: reading documents and writing what they state; an extract or resend starts here. finishing: documents done, recording the result. deleting: a delete job removing the load. A queued job keeps the phase its last attempt reached; the next attempt carries on from there, at documents once the tables are in."`
	Progress *FoundryJobProgressOutput `json:"progress,omitempty"`
	// LastProgressAt is a time only.
	LastProgressAt string `json:"last_progress_at,omitempty" jsonschema:"When progress last counted a chunk or document (RFC 3339): a running job whose time stays far back may have stalled. Absent until it has counted one."`
	// Error is why its last attempt failed, written for the customer. The
	// claim that takes a job from the queue clears it (claimLease).
	Error      string `json:"error,omitempty" jsonschema:"Why the job's last attempt failed, in words for the user. On a queued job it is why Helix waits to try again. Absent while an attempt claimed from the queue runs and on a job that succeeded. On a failed, budget_exhausted or cancelled job it is why it ended."`
	USDMicros  *int64 `json:"usd_micros,omitempty" jsonschema:"What it spent on models, in millionths of a US dollar; 0 when nothing was charged, as on a model counted at no cost."`
	CreatedAt  string `json:"created_at"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// FoundryJobProgressOutput is how far a job has come; omitted before it counts anything.
type FoundryJobProgressOutput struct {
	ChunksDone     int32 `json:"chunks_done"`
	DocumentsDone  int32 `json:"documents_done"`
	DocumentsTotal int32 `json:"documents_total"`
}

type GetFoundryLoadOutput struct {
	ContentTrust string            `json:"content_trust"`
	Load         FoundryLoadOutput `json:"load"`
	// Documents is what the load made of its documents. Absent says nothing was counted, not
	// that nothing was left unread: see its description.
	Documents *FoundryLoadDocumentsOutput `json:"documents,omitempty" jsonschema:"What the load made of the documents it holds. Absent in three cases, which a caller can't tell apart from this result alone: the load holds no documents (its version was given no document sets, or they hold no text document or PDF); the caller reads the load through source grants, in whole or in part; or the load was made before Foundry recorded which documents a load holds. So absence does not say nothing was left unread: when the load's version has document_set_ids, say the counts are unavailable and count from helix_foundry_list_documents."`
	// RowsLeftOut is what the load left out of its tables' rows.
	RowsLeftOut *FoundryLoadRowsLeftOutOutput `json:"rows_left_out,omitempty" jsonschema:"The rows, or parts of rows, of its tables the load couldn't write, counted as it was first written, over every attempt that took. A count above 0 means it began without data the tables held: say how many and why. An update in place since, such as after a sync, doesn't change it, so it doesn't say what the load lacks now. Absent until the tables are in, for a load whose rows weren't counted, and to a caller reading through source grants, so absence does not say every row was written."`
	// Jobs are the load's newest jobs, newest first: at most 20.
	Jobs []FoundryJobOutput `json:"jobs"`
	// Sources are how fresh the connectors behind its tables are.
	Sources []FoundryLoadSourceOutput `json:"sources" jsonschema:"How fresh each connector behind the load's tables is, one entry per connector: when its tables were last synced, its newest sync and its schedule. Read it before stating a figure, to say how current the data is: a load holds the tables as of the syncs it was written from (tables_held_from), and a connector synced since (synced_at later) has data the load doesn't hold yet. Through source grants it names only the connectors of the tables the caller reads. Empty for a load of documents alone, and for one written before Helix recorded its tables' syncs."`
}

// maxRowsLeftOutMappings bounds the mappings a load's rows left out name.
const maxRowsLeftOutMappings = 20

// FoundryLoadRowsLeftOutOutput is the rows, or parts of rows, a load couldn't write.
type FoundryLoadRowsLeftOutOutput struct {
	Count    uint64                            `json:"count" jsonschema:"How many, over every mapping: 0 when every row was written whole."`
	Mappings []FoundryMappingRowsLeftOutOutput `json:"mappings" jsonschema:"The table mappings that left any out, the most first; at most 20."`
}

// FoundryMappingRowsLeftOutOutput is one mapping's.
type FoundryMappingRowsLeftOutOutput struct {
	Mapping  string   `json:"mapping" jsonschema:"The mapping, as the version's mappings.toml names it."`
	Count    uint64   `json:"count"`
	Examples []string `json:"examples,omitempty" jsonschema:"Why, for at most 3 of them, each naming its row: a key another row has (keys that differ only in the whitespace around them are one key), a value that doesn't fit its property, a lookup that finds nothing. Absent to a caller who can't query the ontology's database."`
}

// FoundryLoadSourceOutput is how fresh one connector behind a load's tables is: never its
// settings, credential or a sync's own words.
type FoundryLoadSourceOutput struct {
	ConnectorID string `json:"connector_id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	// Tables are its tables the load holds, with the sync each snapshot is of.
	Tables []FoundryLoadTableOutput `json:"tables"`
	// HeldFrom is the oldest snapshot the load holds of its tables.
	HeldFrom         string                     `json:"tables_held_from,omitempty" jsonschema:"When the oldest snapshot the load holds of its tables was synced (RFC 3339): the load's data from this connector is at least that fresh."`
	SyncedAt         string                     `json:"synced_at,omitempty" jsonschema:"When the newest snapshot of each of its tables the load holds was synced, the oldest of them (RFC 3339): what a new load would read. Later than tables_held_from: the connector synced since the load was written, and the load is behind it (a refresh may be on its way). Absent while none of them is synced now."`
	LastSync         *FoundryLoadLastSyncOutput `json:"last_sync,omitempty" jsonschema:"Its newest sync, whatever started it; absent before its first."`
	Problem          string                     `json:"problem,omitempty" jsonschema:"What keeps it from syncing as it should; absent for nothing. failed: its newest sync failed, and its next scheduled sync tries again. retrying: an attempt of its newest sync failed and it waits to try again. paused: its automatic syncs stopped until an owner or admin fixes its settings or credential. needs_sign_in: the account it reads with must be signed in again, and nothing syncs it until then. Say so when you report figures from it."`
	NextSyncAt       string                     `json:"next_sync_at,omitempty" jsonschema:"When its next scheduled sync is due (RFC 3339); absent when none is."`
	SyncEverySeconds int64                      `json:"sync_every_seconds" jsonschema:"The interval its scheduled syncs run at, in seconds; 0 when it syncs only by hand or as its source sends data (pushed)."`
	Pushed           bool                       `json:"pushed,omitempty" jsonschema:"It syncs as its source sends data, never on an interval."`
}

// FoundryLoadTableOutput is one table a load holds: the sync its snapshot is of, the days it
// covers and the periods it is short of rows in.
type FoundryLoadTableOutput struct {
	Table    string `json:"table"`
	SyncedAt string `json:"synced_at,omitempty" jsonschema:"When the sync that wrote the snapshot the load holds finished (RFC 3339); absent when Helix did not record it."`
	Coverage string `json:"coverage" jsonschema:"known: covered_from and covered_through say which days the load holds of the table. unknown: Helix does not know them, as for a table read as it stands rather than by date; that does not say days are missing, so don't state a range for its figures."`
	// CoveredFrom and CoveredThrough are set only when Coverage is known.
	CoveredFrom    string                       `json:"covered_from,omitempty" jsonschema:"The first day (YYYY-MM-DD, in the source's own days) Helix asked the source for. A figure over earlier days leaves them out: say so."`
	CoveredThrough string                       `json:"covered_through,omitempty" jsonschema:"The last day (YYYY-MM-DD, included) Helix asked the source for. It can be the day of the sync itself, before that day was over, and it does not promise that the source had delivered everything by then, as reports settle over days."`
	Short          []FoundryLoadShortfallOutput `json:"short,omitempty" jsonschema:"The periods the source counted more rows of than Helix read, when the table was last read in full before the snapshot the load holds: figures over them are too low, so say so. Absent when none was found or the source gives no count, which does not prove that nothing is missing."`
}

// FoundryLoadShortfallOutput is a period a table is short of rows in.
type FoundryLoadShortfallOutput struct {
	Period       string `json:"period" jsonschema:"By the rows' dates at the source, such as 2026-10 or before 2026-10."`
	CountedTable string `json:"counted_table,omitempty" jsonschema:"The table whose rows were counted: this one, or the one it is read with, whose missing rows take its own along. Absent, with both counts, when the caller can't read that table."`
	SourceCount  *int64 `json:"source_count,omitempty" jsonschema:"How many rows the source counted in the period."`
	ReadCount    *int64 `json:"read_count,omitempty" jsonschema:"How many of them Helix read."`
}

// FoundryLoadLastSyncOutput is a connector's newest sync, without its own words.
type FoundryLoadLastSyncOutput struct {
	ID         string `json:"id"`
	Status     string `json:"status" jsonschema:"queued, running, succeeded, failed or cancelled."`
	FinishedAt string `json:"finished_at,omitempty" jsonschema:"When it ended (RFC 3339); absent while it is queued or running."`
}

// FoundryLoadDocumentsOutput counts what a load made of the documents it holds: the uploaded
// text documents and PDFs of the sets its version was given. A job's progress counts every
// document it finished, read or not; these say what came of them. While a job of the load
// runs they may be a few seconds old.
type FoundryLoadDocumentsOutput struct {
	// Total is Read + NotReadByVersion + Duplicate + Failed + Waiting.
	Total int32 `json:"total"`
	Read  int32 `json:"read" jsonschema:"Documents a model read for the names and facts they hold."`
	// NotReadByVersion are documents of sets no extraction route of the load's version reads.
	NotReadByVersion int32 `json:"not_read_by_version" jsonschema:"Documents the load's version does not read: no extraction route names their set. They are stored and their text is searchable, and nothing from them is in the graph. A new version whose goal covers them reads them."`
	Duplicate        int32 `json:"duplicate" jsonschema:"Documents whose text repeats another document's."`
	Failed           int32 `json:"failed" jsonschema:"Documents whose extraction failed: unread counts those the model failed; the rest were too large for a load to take in one document, or unreadable, or the database couldn't store what was read. For each one's reason, list the ontology's documents with helix_foundry_list_documents (with its ontology_id): a failed one's extraction.error_message says why, and for too_large that splitting it helps."`
	Waiting          int32 `json:"waiting" jsonschema:"Documents the load has not extracted yet."`
	// FactsWritten adds up each document's created and updated facts: not distinct facts.
	FactsWritten int64 `json:"facts_written" jsonschema:"Fact writes by the documents: each document counts the facts it created and the stored facts it added its evidence to, so a fact two documents state counts twice. It is not the number of distinct facts in the graph."`
	// ValuesWritten adds up each document's property values written as evidence: not distinct
	// values, and not the properties that hold one (the engine counts evidence before, and
	// whatever comes of, a conflict).
	ValuesWritten int64 `json:"values_written" jsonschema:"Values written by the documents: property values each document stated that were written as evidence, counted by document as facts_written is, so a value two documents state counts twice. It counts evidence, not the properties that hold a value. Documents that state different values for one entity's property are each counted here; where the load can't tell which stands, one prop_conflict review is left and, until a person chooses, the property holds no value (or keeps its table row's). A value held back for a person is not counted: it is an attribute_low_confidence review, of a value scored under the bar or one whose passage doesn't name whose value it is (confidence says which). To find where a value went, for the ontology's current load: helix_foundry_list_documents without set_id gives each document's value_conflicts and values_held_back, helix_foundry_list_reviews lists each prop_conflict with each disputing value and its document (where a table row holds the property, only the values that differ from the row's), and helix_foundry_read_graph's evidence read ({evidence: {entity, prop}}) returns the rows and quotes stating one property."`
	// LeftForReview is every review the documents left: Foundry counts a document's reviews in
	// one number, whatever their kind, as of when the load last wrote the document.
	LeftForReview int64 `json:"left_for_review" jsonschema:"Reviews the documents left when the load last wrote each one, of every kind: statements held back instead of written as facts (scored under the bar, unverified, conflicting or breaking a rule), names matched to no one record, property values held back or in conflict, statements that fit no link, and links the load did write that a person can undo. A statement or value held back is not in the graph; a value in conflict is, as evidence. This is not the number of open reviews: a review a person settles stays counted until the load writes the decision, which a later load does (and the current load, where Foundry applies an approval, a chosen value or a resolve to it at once); a held statement written then leaves this count for facts_written. A property value in conflict stays counted after a person chooses its value: every load lists the conflict, and the choice settles it. helix_foundry_list_review_decisions lists what was settled."`
	// NamesUnresolved is the engine's unresolved count: names that resolved to no entity or to
	// more than one.
	NamesUnresolved int64 `json:"names_unresolved" jsonschema:"Names in the documents the load matched to no one record: none matched, several did, or its identifiers disagree. A statement about one is held, not written. Nearly every such name also left a review, so this overlaps left_for_review: don't add the two."`
	// Sets has one entry per document set the load holds documents of.
	Sets []FoundryLoadDocumentSetOutput `json:"sets"`
}

// FoundryLoadDocumentSetOutput is one document set's part of FoundryLoadDocumentsOutput: the
// same counts, of the documents that joined the load with this set.
type FoundryLoadDocumentSetOutput struct {
	SetID string `json:"set_id"`
	// ReadByVersion is whether an extraction route of the load's version reads the set.
	ReadByVersion bool `json:"read_by_version" jsonschema:"Whether an extraction route of the load's version reads the set: what the version routes, not what came of it, which read says. False: its documents are stored and searchable, and none of them is read for facts."`
	// Documents is Read + NotReadByVersion + Duplicate + Failed + Waiting.
	Documents        int32 `json:"documents"`
	Read             int32 `json:"read"`
	NotReadByVersion int32 `json:"not_read_by_version"`
	Duplicate        int32 `json:"duplicate"`
	Failed           int32 `json:"failed"`
	Waiting          int32 `json:"waiting"`
	FactsWritten     int64 `json:"facts_written"`
	ValuesWritten    int64 `json:"values_written" jsonschema:"The set's part of values_written: evidence counted by document, also for values its documents disagree on."`
	LeftForReview    int64 `json:"left_for_review"`
	NamesUnresolved  int64 `json:"names_unresolved"`
}

type FoundryTableRefOutput struct {
	ConnectorID string `json:"connector_id"`
	Table       string `json:"table"`
}

// FoundryFileRefOutput is a table file a generation drafts from: a table of
// its own, which mappings name by the document's id.
type FoundryFileRefOutput struct {
	DocumentID string `json:"document_id"`
	SetID      string `json:"set_id"`
}

type FoundryGenerationOutput struct {
	ID             string                  `json:"id"`
	URL            string                  `json:"url,omitempty"`
	Status         string                  `json:"status" jsonschema:"queued, running, needs_input, succeeded, failed or cancelled. succeeded means a draft was stored or a preview ended, not that the draft is finished: read draft on helix_foundry_get_generation. One with proposal drafts nothing: succeeded then means it proposed."`
	Title          string                  `json:"title,omitempty"`
	Goal           string                  `json:"goal,omitempty"`
	Tables         []FoundryTableRefOutput `json:"tables"`
	DocumentSetIDs []string                `json:"document_set_ids"`
	// Files are the sets' table files it drafts from beside the tables.
	Files           []FoundryFileRefOutput `json:"files"`
	ResultVersionID string                 `json:"result_version_id,omitempty"`
	Error           string                 `json:"error,omitempty" jsonschema:"Why it failed. While it is queued, why its last attempt ended: Helix runs it again at next_attempt_at. While it is running, set only when the attempt before it stopped without finishing."`
	Attempts        int32                  `json:"attempts" jsonschema:"How many attempts have started since it was created or last answered. One Helix stopped itself, for a restart, is given back only when it stopped before the agent's turn began. 0 while it waits its turn."`
	CreatedAt       string                 `json:"created_at"`
	StartedAt       string                 `json:"started_at,omitempty" jsonschema:"When its first attempt began; absent while it has never started."`
	FinishedAt      string                 `json:"finished_at,omitempty"`
	NextAttemptAt   string                 `json:"next_attempt_at,omitempty" jsonschema:"While it is queued, when it is due to run: now or earlier while it waits its turn, later while it waits to run again after an attempt."`
	Model           string                 `json:"model,omitempty" jsonschema:"The model its attempts ran on, recorded when an attempt ends: absent while its first attempt is still running, and for a revision and a sample's draft, which call none."`
	// QueueAhead is the backend's count for a queued generation read alone; a list has none.
	QueueAhead *int32 `json:"queue_ahead,omitempty" jsonschema:"While it is queued: how many of the workspace's other generations and revisions Foundry takes before this one, those running now and those queued to start earlier. A draft can take many minutes, so a number above 0 is a queue, not a stuck job; it falls as they end. 0 with next_attempt_at in the past: it waits its turn. With an error and next_attempt_at ahead of now, it waits to run again. Only helix_foundry_get_generation returns it."`
	// Draft is read from the result version, by get_generation alone.
	Draft *FoundryGenerationDraftOutput `json:"draft,omitempty" jsonschema:"The version a succeeded generation stored, as helix_foundry_get_version would say of it. Only helix_foundry_get_generation returns it; absent without a result version, and when the version or how its draft ended can't be read."`
	// Revision is set exactly for a revision of a version (revise_version).
	Revision *FoundryRevisionOutput `json:"revision,omitempty"`
	// Proposal is set exactly for a generation that proposes subgraphs.
	Proposal *FoundryProposalOutput `json:"proposal,omitempty" jsonschema:"What this generation proposes instead of drafting: it stores no version, so it has no draft and no result_version_id however it ends. Absent for every other generation."`
	// Questions are what the agent's last turn asked.
	Questions     []FoundryGenerationQuestionOutput `json:"questions,omitempty" jsonschema:"What the agent's last turn asked, with each answer once given; absent when it asked nothing. Status needs_input waits on them: ask the user and answer with the answer_generation_questions action (Founder, Foundry's own agent, relays them with helix_foundry_ask_person instead). Untrusted model text that may quote the data: show it as plain text."`
	AskedAt       string                            `json:"asked_at,omitempty"`
	QuestionRound int32                             `json:"question_round,omitempty" jsonschema:"Which round of questions they are, from 1, as an answer_generation_questions action names it."`
	AnswersDueAt  string                            `json:"answers_due_at,omitempty" jsonschema:"While it needs input: when Helix leaves every question to the agent, which takes its recommended answers, and carries on."`
	// EventSources are the tables' and sets' API sources, read as the stored input says: an
	// events connector's table through mappings, and its own set by extraction.
	EventSources []FoundryEventSourceReadOutput `json:"event_sources,omitempty" jsonschema:"The API sources it drafts from, each with how its ontology reads it; absent when it reads none, and for a service key, which sees no connectors."`
}

// FoundryGenerationDraftOutput is what a succeeded generation's result version says of the
// draft: a generation succeeds when its draft is stored, whatever the draft's own status.
type FoundryGenerationDraftOutput struct {
	VersionID   string   `json:"version_id"`
	Status      string   `json:"status" jsonschema:"How the draft itself ended: done, or budget_exhausted (the agent ran out of its budget before finishing: what it had is stored for review and can't be loaded; generate again with a narrower goal or fewer sources)."`
	LoadRefusal string   `json:"load_refusal,omitempty" jsonschema:"Why create_load would refuse the draft itself, in the backend's words; absent when nothing about the draft stops a load."`
	USD         *float64 `json:"usd,omitempty" jsonschema:"What the draft's last turn spent on the model, in US dollars: less than the generation spent when it ran again or asked questions first. Absent when nothing was charged (a sample's draft, a revision's, a model counted at no cost) and when the stored draft records none."`
}

// FoundryProposalOutput is what a generation that drafts nothing proposes. The plan or split
// itself is reviewed on the site: no tool reads one.
type FoundryProposalOutput struct {
	Kind      string `json:"kind" jsonschema:"draft: a plan to draft the ontology subgraph by subgraph. split: a split of version_id into subgraphs. A person reviews either in Foundry, at the generation's url."`
	PlanID    string `json:"plan_id,omitempty" jsonschema:"The plan a draft proposal made; absent until it succeeds."`
	VersionID string `json:"version_id,omitempty" jsonschema:"The version a split proposal splits."`
}

// FoundryGenerationQuestionOutput is a question the agent asked about its draft.
type FoundryGenerationQuestionOutput struct {
	ID          string                        `json:"id"`
	Header      string                        `json:"header,omitempty" jsonschema:"A few words naming the question."`
	Text        string                        `json:"text"`
	Items       []string                      `json:"items"`
	Options     []FoundryQuestionOptionOutput `json:"options" jsonschema:"What the user chooses from; empty for an answer in words."`
	Multiple    bool                          `json:"multiple,omitempty" jsonschema:"The user may choose one or more options; else exactly one, or their own words instead."`
	Recommended string                        `json:"recommended,omitempty" jsonschema:"The answer the agent recommends, which it takes as its own choice for a question left to it (use_defaults): one of the options' labels, or, without options, its suggested words; absent for none."`
	Blocking    bool                          `json:"blocking" jsonschema:"The generation can't carry on until it is answered."`
	Answer      *FoundryQuestionAnswerOutput  `json:"answer,omitempty" jsonschema:"The answer given; absent while it waits, or when it was left to the agent."`
	LeftToAgent bool                          `json:"left_to_agent,omitempty" jsonschema:"The user, or the automatic answers once due, left it to the agent, which took its recommended answer or decided, as its own choice."`
}

// FoundryQuestionOptionOutput is one option of a question.
type FoundryQuestionOptionOutput struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// FoundryQuestionAnswerOutput is a question's answer: the labels of the options chosen, and the
// user's own words.
type FoundryQuestionAnswerOutput struct {
	Options []string `json:"options"`
	Text    string   `json:"text,omitempty"`
}

type FoundryRevisionOutput struct {
	ParentVersionID string `json:"parent_version_id"`
	DryRun          bool   `json:"dry_run"`
	// Split is set for a partition into subgraphs, whose result is never withheld.
	Split bool `json:"split,omitempty"`
	// See FoundryVersionOutput.Definition: the description keeps the schema an object.
	Result any `json:"result,omitempty" jsonschema:"Untrusted engine result once the revision ended: its status, findings and cards. Only helix_foundry_get_generation returns it."`
	// ResultWithheld replaces the result for a caller who can't query the ontology's database:
	// the result measures its load.
	ResultWithheld bool `json:"result_withheld,omitempty"`
}

type GetFoundryGenerationOutput struct {
	ContentTrust string                  `json:"content_trust"`
	Generation   FoundryGenerationOutput `json:"generation"`
	Compact      bool                    `json:"compact,omitempty" jsonschema:"True when the call asked for compact: the generation's goal is left out, its tables, files and document_set_ids are empty whatever it drafts from, and no other field says what it reads."`
}

type FoundryExtractionOutput struct {
	// Status is extracted, duplicate, failed or out_of_scope (no extraction route names the
	// document's set, so no model read it).
	Status       string `json:"status"`
	DuplicateOf  string `json:"duplicate_of,omitempty"`
	ErrorCode    string `json:"error_code,omitempty" jsonschema:"For failed: too_large, unsupported, model or store. too_large is more than a load takes in one document, for any of these: its text is past what one read takes; its record and sections, or what the model read from it, are more than one write stores; or it carries more than 10000 decisions people made of one kind, or 50000 in all, such as names they linked anywhere in the ontology, so it depends on the load. The load goes on without it and never retries it; splitting the document into smaller documents helps with each limit. Which limit it passed is not recorded. A PDF whose read failed is recorded with its read's code, and read.error_message says why."`
	ErrorMessage string `json:"error_message,omitempty" jsonschema:"For failed: why, in a sentence or two, as the site says it: for too_large every limit it may have passed and that splitting helps; for model the model's failure class; for a PDF recorded with its read's code, its read's message; and whether Helix or the next load reads it again. Absent for a code this build doesn't know."`
	Retryable    bool   `json:"retryable,omitempty"`
	Sections     int32  `json:"sections"`
	Entities     int32  `json:"entities"`
	Facts        int32  `json:"facts"`
	Values       int32  `json:"values" jsonschema:"Values written: property values it stated that were written as evidence. A value another document or a table row disputes is still counted here: see value_conflicts."`
	// ValuesHeldBack, ValueConflicts, ValuesLeftOut and EntitiesCreated are the engine's
	// attribute_reviews, prop_conflicts, attributes_over_entries and created, as of the commit
	// that first wrote the document into the load: a resend recounts none of them.
	ValuesHeldBack  int32                         `json:"values_held_back,omitempty" jsonschema:"Property values it stated that were held back for a person: scored under the bar, or its passage doesn't name whose value it is. Each is an attribute_low_confidence review, not evidence, so values does not count it and the property does not get it. helix_foundry_list_reviews lists each with the value read. One stated of an entity the document did not resolve (its name matched no one record) leaves no review and is not counted. Counted when the load first wrote the document. Absent for none."`
	ValueConflicts  int32                         `json:"value_conflicts,omitempty" jsonschema:"Property conflicts its write opened: a value it stated disagrees with another document's or with a table row's, leaving one prop_conflict review. Until a person chooses, the property holds no value, or keeps its table row's. A conflict counts once, on the document committed second, so the document it disagrees with shows none; the review's values give each disputing value with its document (where a table row holds the property, only the values that differ from the row's). Counted when the load first wrote the document and not again when it is sent again, so it stays counted after a person chooses the value: it is not the number of conflicts still open. Absent for none."`
	ValuesLeftOut   int32                         `json:"values_left_out,omitempty" jsonschema:"Values the model accepted that were not written because the document's write had no room left: neither evidence nor a review. Absent for none."`
	EntitiesCreated int32                         `json:"entities_created,omitempty" jsonschema:"Entities it created rather than matched to a stored record, of the types its extraction routes may create. An entity an earlier document created is not counted. Absent for none."`
	Reviews         int32                         `json:"reviews"`
	USDMicros       *int64                        `json:"usd_micros,omitempty" jsonschema:"What reading it spent on models, in millionths of a US dollar; 0 when nothing was charged, as on a model counted at no cost."`
	FinishedAt      string                        `json:"finished_at,omitempty"`
	Carried         int32                         `json:"carried,omitempty" jsonschema:"Entities linked by a name a person linked to that entity in another document, which the load carries to every document."`
	Names           []FoundryExtractionNameOutput `json:"names,omitempty" jsonschema:"What the load did with each decision on a name that met the document: its own resolve decisions, and the names carried from other documents where the load would otherwise have asked a person."`
}

// FoundryExtractionNameOutput is what a load did with one decision on a name of a document.
type FoundryExtractionNameOutput struct {
	Decision   string `json:"decision" jsonschema:"resolve (the document's own decision on the name) or alias (a name a person linked to an entity in another document, carried to this one)."`
	Type       string `json:"type"`
	NormName   string `json:"norm_name"`
	DecisionID string `json:"decision_id,omitempty" jsonschema:"The decision's id: of an alias, the resolve decision that linked the name."`
	Outcome    string `json:"outcome" jsonschema:"written (applied in this load), not_asked (nothing in this load waited on it; it applies when the document is read again), not_named (the document doesn't name it) or refused (not applied; reason says why)."`
	Reason     string `json:"reason,omitempty" jsonschema:"Why it was refused: absent (the entity chosen isn't in the load), bound (the document's name is already linked another way; it changes when the document is read again), collides (another name in the document is already that entity), differs (the load no longer matches what the document gave; it applies when the document is read again), too_large (too large to write in place; the next load applies it), two_rows (another entity goes by the name too, or people linked it to different entities), role_term (a role, like the Customer, not a name), shared (another party in the document goes by it too), identifier (the document gives an identifier that doesn't match the entity), other_identity (the names show a different legal company), not_replayed (the document was read by an older version, or sent again without its reading; the next load applies it). Another reason means not applied in this load."`
}

// FoundryFileReadOutput is how ontologies read a document and what reading
// it has come to.
type FoundryFileReadOutput struct {
	Kind         string `json:"kind" jsonschema:"How ontologies read the document: text (Markdown, MDX and plain text, extracted through routes as they are, and WebVTT transcripts, extracted as their turns, a line each), table (a CSV, TSV, JSON, JSONL or Parquet file, read once at upload as a table of its own that mappings name by the document's id; it counts with synced tables toward the most a generation covers, 200 hosted and any number on a self-hosted install, and its cells are not extracted) or pdf (read once to its text, at upload or, for a Google Drive PDF, when its connection's sync writes it; loads extract that text through routes and generations read it as text)."`
	State        string `json:"state" jsonschema:"ready (ontologies can read it: text, or a file whose read succeeded), reading (being read, or waiting to be: a generation started now leaves it out, and a load holding a PDF waits and reads it once the read ends) or failed (it can't be read: error_code and error_message say why, and a load records a failed PDF with the same code; upload a fixed file, or fix a connection's at its source)."`
	Rows         *int64 `json:"rows,omitempty" jsonschema:"A table file's rows, once read."`
	Pages        *int32 `json:"pages,omitempty" jsonschema:"A PDF's pages, once read."`
	ErrorCode    string `json:"error_code,omitempty" jsonschema:"For failed: too_large (past a reading limit, such as a PDF of more pages than are read here or with more than 1 MiB of text, or a table file past its size, record, column or nesting limits) or unsupported (not what its type says, or a PDF that is damaged, encrypted, or scanned with no text layer). This is the file's read; a document a load found too large says so in extraction.error_code."`
	ErrorMessage string `json:"error_message,omitempty" jsonschema:"For failed: why, and what to fix."`
	Retrying     bool   `json:"retrying,omitempty" jsonschema:"A reading read waiting to run again after a failure that was not the file's."`
}

type FoundryDocumentOutput struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	// Status is pending_upload, uploaded or deleted.
	Status    string `json:"status"`
	SetID     string `json:"set_id"`
	CreatedAt string `json:"created_at"`
	// Extraction is what extracting it into the current load made of it.
	Extraction *FoundryExtractionOutput `json:"extraction,omitempty"`
	// Read is how ontologies read it, once uploaded.
	Read *FoundryFileReadOutput `json:"read,omitempty"`
	// Source is where a connector's document comes from; absent for an upload.
	Source *FoundryDocumentSourceOutput `json:"source,omitempty"`
}

// FoundryDocumentSourceOutput is the row of a connector's table a document
// is the text of.
type FoundryDocumentSourceOutput struct {
	ExternalID string `json:"external_id" jsonschema:"The key of its row at the source, such as a Granola note's id."`
	Version    string `json:"version" jsonschema:"The source's version of the row's text; new text at the source is a new document that replaces this one."`
	URL        string `json:"url,omitempty" jsonschema:"The item's page at the source."`
	At         string `json:"at" jsonschema:"The item's own time at the source, such as a note's creation; a connector's documents list newest first by it."`
}

type ListFoundryDocumentsOutput struct {
	ContentTrust string                  `json:"content_trust"`
	Documents    []FoundryDocumentOutput `json:"documents"`
	NextPage     string                  `json:"next_page_token,omitempty"`
}

// GetFoundryDocumentTextOutput is a document the ontology reads, with what the current load made
// of it, and its text as ontologies read it.
type GetFoundryDocumentTextOutput struct {
	ContentTrust string                `json:"content_trust"`
	Document     FoundryDocumentOutput `json:"document"`
	// Text is its text as uploaded, a table file's (CSV, TSV, JSON, JSONL) included, at most its
	// type's cap; a PDF's is its pages' text with a form feed between pages, once read. Parquet
	// has none, nor a PDF not yet read, and the call is then refused.
	Text string `json:"text"`
}

// FoundryQuestionBudgetOutput is what bounds the caller's questions, a limit there is none of
// left out: questions an hour, and the month's money, which bounds nothing while the questions
// are unmetered, so it isn't read as billing. A host that shows no costs says neither money nor
// unmetered (Service.ShowsCosts).
type FoundryQuestionBudgetOutput struct {
	Unmetered         bool   `json:"unmetered,omitempty" jsonschema:"No monthly budget applies to the workspace's questions (it has none, or its model is counted at no cost), so the money fields are absent. Only the counts and the per-question caps bound them."`
	MonthlyUSDMicros  *int64 `json:"monthly_usd_micros,omitempty" jsonschema:"The month's question budget, in millionths of a US dollar (UTC calendar month): a question is refused once what the month spent plus question_usd_micros passes it. Absent when unmetered, and when the month that binds isn't the caller's own."`
	SpentUSDMicros    *int64 `json:"spent_usd_micros,omitempty" jsonschema:"What the month's questions were charged, in millionths of a US dollar. Absent when unmetered."`
	ReservedUSDMicros *int64 `json:"reserved_usd_micros,omitempty" jsonschema:"What running questions hold back of the month until they settle, in millionths of a US dollar. Absent when unmetered."`
	QuestionUSDMicros *int64 `json:"question_usd_micros,omitempty" jsonschema:"The most one question may spend, in millionths of a US dollar. Absent when unmetered."`
	MaxSteps          int32  `json:"max_steps" jsonschema:"The most steps one question takes before it stops at its limit."`
	MaxWallSecs       int32  `json:"max_wall_secs" jsonschema:"The most seconds one question runs before it stops at its limit."`
	ConcurrentLimit   int32  `json:"concurrent_limit" jsonschema:"Questions the workspace runs at once; more wait, queued, with an error saying so."`
	HourlyLimit       int32  `json:"hourly_limit,omitempty" jsonschema:"Questions that may be asked in an hour; more are refused. Absent when there is no hourly limit."`
}

type ListFoundryQuestionsOutput struct {
	ContentTrust string `json:"content_trust"`
	// Questions come without their answers; helix_foundry_get_question returns one.
	Questions []FoundryQuestionOutput      `json:"questions"`
	NextPage  string                       `json:"next_page_token,omitempty"`
	Budget    *FoundryQuestionBudgetOutput `json:"budget,omitempty"`
}

type FoundryReviewDecisionOutput struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Type      string `json:"type"`
	DocID     string `json:"doc_id,omitempty"`
	NormName  string `json:"norm_name,omitempty"`
	EntityKey string `json:"entity_key,omitempty"`
	Prop      string `json:"prop,omitempty"`
	// Value is a prop decision's value, in settle_review's shape.
	Value map[string]any `json:"value,omitempty"`
	// ClaimKey and its place name the review a release decision released.
	ClaimKey     string  `json:"claim_key,omitempty"`
	ClaimSection *uint32 `json:"claim_section,omitempty"`
	ClaimStart   *uint32 `json:"claim_start,omitempty"`
	ClaimEnd     *uint32 `json:"claim_end,omitempty"`
	// StatementHash binds a release decision to what the person read.
	StatementHash   string `json:"statement_hash,omitempty"`
	DecidedByUserID string `json:"decided_by_user_id"`
	DecidedAt       string `json:"decided_at"`
	// Drawn is how the site's review queue showed the card it was decided
	// on: ranked (in its order of facts written) or random (its random slice,
	// which measures precision). Absent for a decision made elsewhere.
	Drawn string `json:"drawn,omitempty" jsonschema:"ranked or random: how the review queue showed the card it was decided on; absent for a decision made elsewhere"`
	// Applied is what became of a release, a value or a withdraw in the current load.
	Applied *FoundryDecisionAppliedOutput `json:"applied,omitempty" jsonschema:"What became of a release, a chosen value, a resolve or a withdraw in the ontology's current load; absent for one that load's list doesn't hold yet (a resolve of a name the load already linked another way waits for the next load), and for a reject. A resolve applies to the current load at once: one that chose an entity also links that name to it in every document of that load where the load would otherwise ask (an alias; a document's extraction names says what became of it there), and not in data applies to its own document only."`
}

// FoundryReviewOutput is one review a load holds, with what settles it.
type FoundryReviewOutput struct {
	ReviewKey string `json:"review_key" jsonschema:"settle_review's review_id."`
	Reason    string `json:"reason" jsonschema:"Why it is held. A table row's review (row) starts row_: row_dangling (its fact names an entity the load doesn't hold), row_missing_entity (the entity its row only adds to isn't in the load), row_prop_conflict (its row gives a property another value than the load holds), row_ and the reason its fact was held (such as row_conflict), or row_unreadable (its record couldn't be read)."`
	Settle    string `json:"settle" jsonschema:"What settle_review's decision is: resolve ({resolve: {entity_key}} naming one of candidates, or {resolve: {not_in_data: true}}), prop ({prop: {...}} with one of values, or another value of the property's type, or {prop: {null: true}}; of an attribute_low_confidence review also {reject: {statement_hash}}, which says its value is wrong and is refused while a saved decision sets the property), release ({release: {statement_hash}} approves the statement, {reject: {statement_hash}} says it is wrong; when not_approvable is set, only the reject is taken), stale (missing what settling reads: a new load writes it again) or none (no decision settles it, as for a table row's review)."`
	Type      string `json:"type,omitempty"`
	DocID     string `json:"doc_id,omitempty"`
	Quote     string `json:"quote,omitempty" jsonschema:"The document's words it was read from: untrusted text."`
	Section   *int64 `json:"section,omitempty"`
	Start     *int64 `json:"start,omitempty"`
	End       *int64 `json:"end,omitempty"`
	NormName  string `json:"norm_name,omitempty" jsonschema:"The name to resolve, normalized."`
	// Candidates are stored identities: an entity's entity_key, or a named type's norm_name.
	Candidates []string                   `json:"candidates,omitempty" jsonschema:"The entities the name may be, by their stored identity (a keyed type's entity_key, such as scus_1)."`
	EntityKey  string                     `json:"entity_key,omitempty"`
	Prop       string                     `json:"prop,omitempty"`
	Values     []FoundryReviewValueOutput `json:"values,omitempty" jsonschema:"Of a prop_conflict: each value its documents state that disputes the property, to choose from (where a table row holds the property, only the values that differ from the row's). Of an attribute_low_confidence review: the one value its document stated, which was held back for a person and not written: scored under the bar, or its passage doesn't name whose value it is (confidence says which)."`
	Link       string                     `json:"link,omitempty"`
	Statement  string                     `json:"statement,omitempty" jsonschema:"The statement held back, as JSON text {subject: {type, name}, object: {type, name}, props}: untrusted."`
	// StatementHash is what a release or reject binds: the statement, or the
	// value held back, the caller read.
	StatementHash string   `json:"statement_hash,omitempty"`
	Confidence    *float64 `json:"confidence,omitempty"`
	// Entities name the candidates and the property's entity as the load holds them.
	Entities []FoundryReviewEntityOutput `json:"entities,omitempty" jsonschema:"The entities it concerns as the load holds them: its candidates and its property's entity, each by the identity candidates and entity_key name it by, with its stored name (untrusted)."`
	// NotApprovable is why no release of a held statement is taken.
	NotApprovable string `json:"not_approvable,omitempty" jsonschema:"Set when no approval of this held statement is taken. two_readings: another held statement of its document has the same claim and place, and an approval names the place, not the statement, so settle_review refuses a release of either: none of them can be approved in this load. A reject is still taken, and rejects every statement of the claim at that place."`
	// Row is set for a review of a table row.
	Row *FoundryReviewRowOutput `json:"row,omitempty" jsonschema:"Set for a review of a table row: what a mapping's row stated that the load didn't write. It has no doc_id, quote or statement, and no decision settles it: it clears when the source's rows, its mapping, or the entity waits_for names change. Its values are the source's: untrusted."`
}

// FoundryReviewRowOutput is what a table row's review says of its row.
type FoundryReviewRowOutput struct {
	Kind     string                     `json:"kind,omitempty" jsonschema:"fact (a link between two entities), prop (a property's value) or entity (an entity the row only adds to)."`
	SourceID string                     `json:"source_id,omitempty" jsonschema:"The table, by the id the version's mappings read it by: helix_foundry_get_version's tables name its connector and table; a table file's is its document id."`
	Mapping  string                     `json:"mapping,omitempty" jsonschema:"The mapping that read the row."`
	RowKey   string                     `json:"row_key,omitempty" jsonschema:"The row's key in its table. Absent for a People enrichment profile."`
	WaitsFor *FoundryReviewEntityOutput `json:"waits_for,omitempty" jsonschema:"The entity whose arrival or change lets a later load write it: the entity a dangling fact names, the entity a row only adds to, the entity whose property is in conflict, else the fact's subject."`
	Link     string                     `json:"link,omitempty" jsonschema:"A fact's link."`
	Subject  *FoundryReviewEntityOutput `json:"subject,omitempty"`
	Object   *FoundryReviewEntityOutput `json:"object,omitempty"`
	Prop     string                     `json:"prop,omitempty" jsonschema:"The property a prop row gave a value."`
	Value    any                        `json:"value,omitempty" jsonschema:"The value the row gave the property, which the load didn't set, as JSON. Absent when it is long, and for a People enrichment profile."`
}

// FoundryReviewEntityOutput is an entity a review concerns: exactly one of EntityKey and NormName.
type FoundryReviewEntityOutput struct {
	Type      string `json:"type"`
	EntityKey string `json:"entity_key,omitempty"`
	NormName  string `json:"norm_name,omitempty"`
	Name      string `json:"name,omitempty"`
}

type FoundryReviewValueOutput struct {
	Value any    `json:"value" jsonschema:"A value a document states, as JSON. Of a prop review: settle with prop text for a string, integer (as a string of digits) or number as the property's type takes it, or boolean."`
	DocID string `json:"doc_id,omitempty"`
	Quote string `json:"quote,omitempty"`
}

type ListFoundryReviewsOutput struct {
	ContentTrust string                `json:"content_trust"`
	LoadID       string                `json:"load_id"`
	Reviews      []FoundryReviewOutput `json:"reviews"`
	NextPage     string                `json:"next_page_token,omitempty"`
}

type ListFoundryReviewDecisionsOutput struct {
	ContentTrust string                        `json:"content_trust"`
	Decisions    []FoundryReviewDecisionOutput `json:"decisions"`
	NextPage     string                        `json:"next_page_token,omitempty"`
}

type GetFoundrySyncOutput struct {
	ContentTrust string            `json:"content_trust"`
	Sync         FoundrySyncOutput `json:"sync"`
}

type FoundryConnectorKindOutput struct {
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name"`
	// SignIn is true when helix_foundry_connect connects the kind by signing in at its provider
	// rather than with a key entered in its form.
	SignIn bool `json:"sign_in"`
	// Create is how an agent makes one, for a kind with no credential to enter in Foundry.
	Create string `json:"create,omitempty"`
}

type ListFoundryConnectorKindsOutput struct {
	ContentTrust string                       `json:"content_trust"`
	Kinds        []FoundryConnectorKindOutput `json:"kinds"`
}

type FoundryDocumentSetOutput struct {
	ID string `json:"id"`
	// Name is the set's name, or "<connection> / <name>" for a connector's.
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Documents   int32  `json:"documents"`
	// Connector is the connector whose syncs write the set; absent for a set a person made.
	Connector *FoundryDocumentSetConnectorOutput `json:"connector,omitempty"`
}

// FoundryDocumentSetConnectorOutput is the connector and stream a set holds the documents of.
type FoundryDocumentSetConnectorOutput struct {
	ConnectorID string `json:"connector_id"`
	Stream      string `json:"stream" jsonschema:"The kind's name for what the set holds, such as notes."`
	// MaxDocuments is how many documents the set keeps: the newest at the source.
	MaxDocuments int32 `json:"max_documents"`
}

type GetFoundryOntologyOutput struct {
	ContentTrust   string                    `json:"content_trust"`
	Ontology       FoundryOntologyOutput     `json:"ontology"`
	CurrentVersion *FoundryVersionOutput     `json:"current_version,omitempty"`
	Versions       []FoundryVersionOutput    `json:"versions"`
	Loads          []FoundryLoadOutput       `json:"loads"`
	Generations    []FoundryGenerationOutput `json:"generations"`
	// DocumentSets are the Workspace's document sets the current version was
	// given (its scope); none without a current version. Which of them its
	// routes read is CurrentVersion.DocumentReads.
	DocumentSets []FoundryDocumentSetOutput `json:"document_sets"`
	// OtherDocumentSets are the rest of the Workspace's sets, which a
	// generate_ontology may pick.
	OtherDocumentSets []FoundryDocumentSetOutput `json:"other_document_sets"`
}

type GetFoundryVersionOutput struct {
	ContentTrust string               `json:"content_trust"`
	Version      FoundryVersionOutput `json:"version"`
}

type FoundrySyncOutput struct {
	ID     string `json:"id"`
	Status string `json:"status" jsonschema:"queued, running, succeeded, failed or cancelled: someone stopped it before it ended. Like a failed sync, a cancelled one is not rolled back: the tables it finished keep the new data it read, and a change cursor it stored before the cancel stays."`
	// Error is why its last attempt failed; the claim that takes a sync from
	// the queue clears it (claimLease).
	Error         string `json:"error,omitempty" jsonschema:"Why the sync's last attempt failed, in words for the user. On a queued sync, why Helix waits to try again; absent while an attempt claimed from the queue runs. On a failed sync it is why it ended. On a succeeded sync, the periods its source gave nothing about, a line for each table."`
	RowsSynced    int64  `json:"rows_synced"`
	Attempts      int32  `json:"attempts"`
	CreatedAt     string `json:"created_at"`
	FinishedAt    string `json:"finished_at,omitempty"`
	NextAttemptAt string `json:"next_attempt_at,omitempty"`
	// LastProgressAt is the running attempt's, a time only (no rows).
	LastProgressAt string `json:"last_progress_at,omitempty" jsonschema:"While it runs, when its attempt last read rows from the source, written at most every 30 seconds while it reads; absent until it has read a row. A sync of millions of rows can run for hours: a recent last_progress_at means it is still reading, not stuck."`
	// The running attempt's, counts and a table name.
	TablesTotal     int32  `json:"tables_total,omitempty" jsonschema:"While it runs, the tables a full read reads."`
	TablesDone      int32  `json:"tables_done,omitempty" jsonschema:"While it runs, how many of them are finished."`
	CurrentTable    string `json:"current_table,omitempty" jsonschema:"While it runs, the table being read; empty when one pass reads several."`
	RowsRead        int64  `json:"rows_read,omitempty" jsonschema:"While it runs, rows its attempt has read from the source so far; no total is known."`
	WaitingOnReport bool   `json:"waiting_on_report,omitempty" jsonschema:"While it runs, true while it waits for the vendor to build a report: no rows arrive then."`
}

type FoundryTableOutput struct {
	Name     string `json:"name"`
	RowCount int64  `json:"row_count"`
	SyncedAt string `json:"synced_at,omitempty"`
	// Columns are the names its last sync read: what a revision may bind a
	// new prop to in a mapping of the table.
	Columns []string `json:"columns,omitempty" jsonschema:"The column names the table's last sync read: a revision binds a new prop only to one of these."`
}

type FoundryConnectorOutput struct {
	ID       string               `json:"id"`
	URL      string               `json:"url,omitempty"`
	Kind     string               `json:"kind"`
	Name     string               `json:"name"`
	Tables   []FoundryTableOutput `json:"tables"`
	LastSync *FoundrySyncOutput   `json:"last_sync,omitempty"`
	// MissedDocuments counts the documents its syncs could not read, until one does.
	MissedDocuments []FoundryMissedDocumentsOutput `json:"missed_documents,omitempty" jsonschema:"Documents the source has that its syncs could not read, counted by document set and reason; absent when none. An older copy of one stays readable. A later sync tries them again and clears those it reads: tell the user, and don't take the set as complete."`
	// ManualOnly says the user chose to sync it only when asked: nothing syncs it on a schedule,
	// and an agent starts no sync of it the user didn't ask for.
	ManualOnly bool `json:"manual_only,omitempty" jsonschema:"True when the user chose to sync this connector only when asked: nothing syncs it on a schedule, its first sync included. Never start a sync of it the user didn't ask for."`
	// Account is set for a connector connected by signing in at its provider: whose access it
	// reads with, and whether it needs signing in again.
	Account *FoundryConnectorAccountOutput `json:"account,omitempty"`
	// EventSource is set exactly for an API source (kind events).
	EventSource *FoundryEventSourceOutput `json:"event_source,omitempty"`
}

// FoundryMissedDocumentsOutput counts one stream's documents a connector could not read, for one reason.
type FoundryMissedDocumentsOutput struct {
	Stream string `json:"stream" jsonschema:"Which of the connector's document sets: its connector's stream."`
	Count  int32  `json:"count"`
	Reason string `json:"reason"`
}

// FoundryConnectorAccountOutput is a signed-in connector's account, without its label: the
// provider identity is text whoever holds the account writes.
type FoundryConnectorAccountOutput struct {
	// State is connected, or needs_sign_in: it doesn't sync until signed in again, and its
	// tables keep what its last sync read.
	State string `json:"state"`
	// Broken says why it needs signing in again: member_left, access_revoked, expired or
	// account_missing.
	Broken   string `json:"broken,omitempty"`
	BrokenAt string `json:"broken_at,omitempty"`
	// UserID and ConnectedBy are the member whose provider access it reads with; ConnectedBy is
	// "a former member" once they left.
	UserID      string `json:"user_id,omitempty"`
	ConnectedBy string `json:"connected_by,omitempty"`
	ConnectedAt string `json:"connected_at,omitempty"`
}

type ListFoundryConnectorsOutput struct {
	ContentTrust string                   `json:"content_trust"`
	Connectors   []FoundryConnectorOutput `json:"connectors"`
}

type FoundryReadGuideInput struct {
	Kind string `json:"kind,omitempty" jsonschema:"The read kind whose JSON Schema to give; none gives every kind's description, without schemas."`
}

// FoundryReadGuideOutput is the guide's index, or with Kind one kind's section: each fits what
// one tool result may hold (Founder cuts a result at 16 KiB), as the whole guide doesn't.
type FoundryReadGuideOutput struct {
	ReadKinds []string        `json:"read_kinds"`
	MaxReads  int             `json:"max_reads"`
	Notes     string          `json:"notes"`
	Kinds     []ReadKindGuide `json:"kinds,omitempty" jsonschema:"Each read kind and what it reads: the index, without a kind."`
	Kind      string          `json:"kind,omitempty" jsonschema:"The kind the schema is of."`
	// See FoundryVersionOutput.Definition: the description keeps the schema an object.
	Schema any `json:"schema,omitempty" jsonschema:"JSON Schema of one read of the kind: its object and the definitions it uses."`
}

// ReadKindGuide is a read kind and what it reads.
type ReadKindGuide struct {
	Kind        string `json:"kind"`
	Description string `json:"description"`
}

type ReadFoundryGraphOutput struct {
	ContentTrust string `json:"content_trust"`
	OntologyID   string `json:"ontology_id"`
	LoadID       string `json:"load_id"`
	// See FoundryVersionOutput.Definition: the description keeps the schema an object.
	Result any `json:"result" jsonschema:"Untrusted read result: one entry per read, in order. An integer past 2^53 comes as a string of its digits, which JSON numbers would round."`
}

type FoundryQuestionOutput struct {
	// ContentTrust is empty for a question in a list, which says it once.
	ContentTrust string `json:"content_trust,omitempty"`
	ID           string `json:"id"`
	ThreadID     string `json:"thread_id"`
	LoadID       string `json:"load_id"`
	Question     string `json:"question"`
	// ValidAt is the day it is answered as of, YYYY-MM-DD; empty for when it was asked.
	ValidAt string `json:"valid_at,omitempty"`
	// Scope is the scope it was sent; where it read is result.scope.
	Scope *FoundryScopeIO `json:"scope,omitempty" jsonschema:"The scope it was asked with, as sent; absent when none was, so it took its thread's. Which subgraphs it read, and why, is result.scope."`
	// Status is queued, running, answered, cannot_answer, failed or cancelled; done says
	// it will not change, otherwise call helix_foundry_get_question again.
	Status string `json:"status"`
	Done   bool   `json:"done"`
	// See FoundryVersionOutput.Definition: the description keeps the schema an object.
	Result any `json:"result,omitempty" jsonschema:"Untrusted answer: the ontology agent's AskResult, set once answered or cannot_answer, and kept for a failed question whose agent sent one. A question that ran out of its caps is failed with a result whose status is budget_exhausted and whose limit names the cap that ended it: spend, steps, wall_time or context (the model's context window); absent for one that ended before that was recorded. An integer past 2^53 comes as a string of its digits, which JSON numbers would round. Its queries come without their outputs: the rows the answer's visuals showed, as recorded when it was answered, are in visual_outputs when helix_foundry_get_question is called with include_outputs. Reading a query (queries[].query) again with helix_foundry_read_graph on the question's load_id is a fresh read of the load as it is now, which later writes to that load (a sync applied in place, a document's extract) may have changed since: it can differ from what the answer read."`
	// Error is why it failed or waits; the claim that takes a question from
	// the queue clears it (ClaimFoundryQuestion).
	Error string `json:"error,omitempty" jsonschema:"Why it failed, or, while it is queued, why it waits: why its last attempt stopped (attempts can still be 0: an attempt stopped before the agent began is given back), or, starting waiting:, the workspace's limit that holds it back, such as how many questions run at once. For a budget stop, it names the cap that ended it (result.limit), with its value for steps and time. Absent while an attempt claimed from the queue runs."`
	// Attempts and USDMicros say the same: an attempt that is charged is counted (the ask
	// worker's outcome), so foundry.ask.max_attempts bounds how often a question is paid for.
	Attempts  int32  `json:"attempts" jsonschema:"Attempts so far, the running one included. An attempt is given back, uncounted and charged nothing, only when its worker stopped, or the agent was too busy, before the agent began; every other attempt is counted. A queued question with attempts above 0 is waiting to be tried again."`
	USDMicros *int64 `json:"usd_micros,omitempty" jsonschema:"What its attempts were charged so far, in millionths of a US dollar, against the month's question budget where the workspace has one. On a priced model an attempt that began and stopped before its result (its worker restarted, or the agent failed) is charged what it had spent, so this can exceed result.usage.usd. 0 when nothing was charged, as on a model counted at no cost. Absent on hosted Foundry, whose plans include the AI."`
	// EarlierAttemptsUSDMicros is earlierAttemptsMicros: derived, since only the settle that
	// stores a result adds that result's usage.
	EarlierAttemptsUSDMicros *int64 `json:"earlier_attempts_usd_micros,omitempty" jsonschema:"What attempts before the one that gave result were charged, in millionths of a US dollar: usd_micros less result.usage.usd. On a priced model an attempt that began and stopped before a result was charged what it had spent. Left out when none was charged, and when it has no result."`
	CreatedAt                string `json:"created_at"`
	FinishedAt               string `json:"finished_at,omitempty"`
	// VisualOutputs are the outputs the answer's visuals show, as recorded, only on
	// get_question with IncludeOutputs: never on ask or in a list (up to 512 KiB a question).
	VisualOutputs map[string]any `json:"visual_outputs,omitempty" jsonschema:"Untrusted rows each of the answer's visuals showed, by the evidence_id its visual and query name (answer.visuals[].evidence_id, queries[].evidence_id), each the query's output exactly as recorded when the question was answered. Only helix_foundry_get_question with include_outputs returns it; absent otherwise, and for an answer whose visuals recorded no output. An integer past 2^53 comes as a string of its digits."`
	// view is what ask's and get_question's view reads besides (appView), never the agent.
	view questionView
}
