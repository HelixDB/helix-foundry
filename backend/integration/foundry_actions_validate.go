package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"

	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/events"
	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// ValidateFoundryOperation parses an action's target and strict payload, then authorizes the
// caller for it: a user by the WFE method's registry entry, a key by its grant on the project
// of the ontology's database. create_ontology, create_event_source, add_sample_data, sync_connector,
// generate_ontology, answer_generation_questions, settle_review and remove_review_decision are
// user-only. create_event_source is the one connector an agent may make: an event source has no credential to pass through it. A create_ontology
// on a new database is authorized for every call the website's wizard makes: CreateProject
// when it makes the project, CreateTenant and CreateFoundryOntology; and it needs the Helix
// subscription CreateTenant's gate requires. A user who manages nothing of the workspace
// (managesFoundry) prepares only memberOperations: any other is not found.
func (s *Service) ValidateFoundryOperation(ctx context.Context, identity *Identity, input FoundryOperationInput) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	if identity.User && !identity.ServiceKey && !managesFoundry(identity) && !memberOperations[input.Operation] {
		return nil, errCodeNotFound
	}
	raw, err := json.Marshal(input.Payload)
	if input.Payload == nil || err != nil {
		return nil, invalid("operation, target and a payload object are required")
	}
	if operation, ok, err := s.validateAssistantOperation(ctx, identity, input, raw); ok {
		if err != nil {
			return nil, err
		}
		return operation, nil
	}
	switch input.Operation {
	case "create_ontology":
		return s.validateCreateOntology(ctx, identity, input, raw)
	case "create_event_source":
		return s.validateCreateEventSource(ctx, identity, input, raw)
	case "create_dashboard", "update_dashboard", "delete_dashboard", "pin_dashboard", "publish_dashboard", "unpublish_dashboard":
		return s.validateDashboardOperation(ctx, identity, input, raw)
	case "create_workflow", "update_workflow", "pause_workflow", "resume_workflow", "delete_workflow", "run_workflow":
		return s.validateAutomationOperation(ctx, identity, input, raw)
	case "sync_connector":
		return s.validateSyncConnector(ctx, identity, input, raw)
	}
	workspaceID, ontologyID, ok := CutFoundryTarget(input.Target, "ontology")
	if !ok {
		return nil, invalid(input.Operation + " takes target ontology:<workspace_id>/<ontology_id>")
	}
	switch input.Operation {
	case "add_sample_data", "generate_ontology", "answer_generation_questions", "set_current_version", "revise_version":
		return s.validateVersionOperation(ctx, identity, input, raw, workspaceID, ontologyID)
	case "create_load", "set_current_load", "cancel_load", "retry_load", "reload_subgraphs", "delete_load":
		return s.validateLoadOperation(ctx, identity, input, raw, workspaceID, ontologyID)
	case "upload_document", "create_document_set", "update_document_set", "move_document":
		return s.validateDocumentOperation(ctx, identity, input, raw, workspaceID, ontologyID)
	case "settle_review", "remove_review_decision":
		return s.validateReviewOperation(ctx, identity, input, raw, workspaceID, ontologyID)
	}
	return nil, invalid("unsupported Foundry operation")
}

// validateCreateOntology parses and authorizes a create_ontology: on an existing database (target tenant:<id>), or on a new one (target workspace:<workspace_id>), which is authorized for every call the wizard makes.
func (s *Service) validateCreateOntology(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	var payload CreateOntologyPayload
	malformed := invalid("create_ontology takes target tenant:<id> and payload {name}, or target workspace:<workspace_id> and payload " +
		"{name, database: {name, slug, project_id or project_name}}: names of 1 to 120 characters, a slug of lowercase letters, digits and single dashes, at most 63")
	if decodeStrict(raw, &payload) != nil || !ValidFoundryName(payload.Name) {
		return nil, malformed
	}
	if workspaceID, ok := cutTarget(input.Target, "workspace"); ok {
		database := payload.Database
		if database == nil || !ValidFoundryName(database.Name) || len(database.Slug) > maxFoundrySlugChars || !foundrySlugPattern.MatchString(database.Slug) ||
			(database.ProjectID == "") == (database.ProjectName == "") || !ValidIDs(nil, database.ProjectID) ||
			(database.ProjectName != "" && !ValidFoundryName(database.ProjectName)) {
			return nil, malformed
		}
		// As foundryUserOnly on tenant:<id>. Its other calls are the directory's, which the
		// host checks; this holds whatever the host's check reads.
		if !identity.User || identity.ServiceKey || identity.Agent || !identity.HasPermission(PermissionWorkspaceOntologyManage) {
			return nil, errCodeNotFound
		}
		if err := s.Directory.AuthorizeCreate(ctx, workspaceID, database.ProjectID); err != nil {
			return nil, err
		}
		return NewDatabaseOntologyOperation{workspaceID: workspaceID, payload: payload}, nil
	}
	tenantID, ok := cutTarget(input.Target, "tenant")
	if !ok || payload.Database != nil {
		return nil, malformed
	}
	workspaceID, err := s.Directory.TenantWorkspace(ctx, tenantID)
	if status.Code(err) == codes.NotFound {
		return nil, errCodeNotFound
	}
	if err != nil {
		// Not not_found: an agent told the database doesn't exist may make another.
		if s.Logger != nil {
			s.Logger.Error("Foundry database lookup failed", "error_code", "tenant_lookup_failed", "error", err)
		}
		return nil, errCodeBackendUnavailable
	}
	req := &foundryv1.CreateFoundryOntologyRequest{WorkspaceId: workspaceID, TenantId: tenantID, Name: payload.Name}
	if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "CreateFoundryOntology"); err != nil {
		return nil, err
	}
	return CreateOntologyOperation{payload: payload, req: req}, nil
}

// validateCreateEventSource parses and authorizes a create_event_source, the one connector an agent may make.
func (s *Service) validateCreateEventSource(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	if !s.Events {
		return nil, status.Error(codes.FailedPrecondition, "API sources are not available in local mode")
	}
	var payload CreateEventSourcePayload
	workspaceID, ok := cutTarget(input.Target, "workspace")
	// The backend counts a connector's name in bytes.
	if !ok || decodeStrict(raw, &payload) != nil || !ValidFoundryName(payload.Name) || len(strings.TrimSpace(payload.Name)) > maxFoundryNameChars ||
		!ValidSetDescription(payload.Description) {
		return nil, invalid("create_event_source takes target workspace:<workspace_id> and payload {name, description, text_field}: " +
			"a name of 1 to 120 characters, a description of at most 1000, and optionally the name of the field holding each piece's text")
	}
	// A name no piece could carry is refused here as the backend would; any other is locked
	// as a string on the new source, which has no field yet to conflict with it.
	if payload.TextField != nil {
		if err := events.ValidFieldName(*payload.TextField); err != nil {
			return nil, invalid("text_field: " + err.Error())
		}
	}
	// events-only: create_event_source makes an API source. A Clay source is made through its
	// form, which gives the steps to take in Clay (helix_foundry_connect links it).
	req := &foundryv1.CreateConnectorRequest{WorkspaceId: workspaceID, Name: payload.Name, Config: &foundryv1.ConnectorConfig{
		Kind: &foundryv1.ConnectorConfig_Events{Events: &foundryv1.EventsConnectorConfig{Description: proto.String(payload.Description), TextField: payload.TextField}},
	}}
	if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "CreateConnector"); err != nil {
		return nil, err
	}
	return CreateEventSourceOperation{payload: payload, req: req}, nil
}

// validateSyncConnector parses and authorizes a sync_connector.
func (s *Service) validateSyncConnector(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	workspaceID, connectorID, ok := CutFoundryTarget(input.Target, "connector")
	if !ok || len(input.Payload) != 0 {
		return nil, invalid("sync_connector takes target connector:<workspace_id>/<connector_id> and an empty payload")
	}
	req := &foundryv1.SyncConnectorRequest{WorkspaceId: workspaceID, Id: connectorID}
	if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "SyncConnector"); err != nil {
		return nil, err
	}
	return SyncConnectorOperation{req: req}, nil
}

// validateVersionOperation parses and authorizes the operations on an ontology's drafts and versions, on the ontology the target named.
func (s *Service) validateVersionOperation(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte, workspaceID, ontologyID string) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	switch input.Operation {
	case "add_sample_data":
		if s.SampleDatabase == nil {
			return nil, status.Error(codes.FailedPrecondition, "this host serves no sample database")
		}
		if len(input.Payload) != 0 {
			return nil, invalid("add_sample_data takes target ontology:<workspace_id>/<ontology_id> and an empty payload")
		}
		// What the website's sample tour calls: the connector's, the sets' and the uploads'.
		if err := s.AuthorizeFoundry(ctx, identity, &foundryv1.CreateConnectorRequest{WorkspaceId: workspaceID}, foundryUserOnly,
			"ListConnectors", "CreateConnector", "SyncConnector"); err != nil {
			return nil, err
		}
		if err := s.AuthorizeFoundry(ctx, identity, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: workspaceID, OntologyId: ontologyID}, QueryRead,
			"ListFoundryDocumentSets"); err != nil {
			return nil, err
		}
		if err := s.AuthorizeFoundry(ctx, identity, &foundryv1.CreateFoundryOntologyDocumentRequest{WorkspaceId: workspaceID, OntologyId: ontologyID}, QueryWrite,
			"CreateFoundryOntologyDocumentSet", "CreateFoundryOntologyDocument", "CompleteFoundryOntologyDocumentUpload"); err != nil {
			return nil, err
		}
		return AddSampleDataOperation{workspaceID: workspaceID, ontologyID: ontologyID}, nil
	case "generate_ontology":
		var payload GenerateOntologyPayload
		malformed := invalid("generate_ontology takes payload {goal, connector_ids, document_set_ids, no_connectors, sample}, a goal of at most 2000 characters, no connector_ids with no_connectors, " +
			"and with sample \"acme\" exactly one connector and one document set")
		if s.Events {
			malformed = invalid("generate_ontology takes payload {goal, connector_ids, document_set_ids, no_connectors, event_sources, sample}, a goal of at most 2000 characters, " +
				"no connector_ids with no_connectors, event_sources naming each API source once as {connector_id, mode}, mode structured or extraction, " +
				"and with sample \"acme\" exactly one connector, one document set and no event_sources")
		}
		if decodeStrict(raw, &payload) != nil || utf8.RuneCountInString(payload.Goal) > maxFoundryGoalChars ||
			!ValidIDs(payload.ConnectorIDs) || !ValidIDs(payload.DocumentSetIDs) || payload.NoConnectors && len(payload.ConnectorIDs) > 0 ||
			// The sample's ready-made draft maps its one database and reads its one set, as the backend checks.
			payload.Sample != "" && (payload.Sample != sample.Acme || len(payload.ConnectorIDs) != 1 || len(payload.DocumentSetIDs) != 1 || len(payload.EventSources) > 0) {
			return nil, malformed
		}
		req := &foundryv1.GenerateOntologyRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, Goal: payload.Goal,
			ConnectorIds: payload.ConnectorIDs, DocumentSetIds: payload.DocumentSetIDs, NoConnectors: payload.NoConnectors, Sample: payload.Sample,
		}
		if !s.Events && len(payload.EventSources) > 0 {
			return nil, status.Error(codes.FailedPrecondition, "API sources are not available in local mode")
		}
		for _, pick := range payload.EventSources {
			mode, known := eventSourceModes[pick.Mode]
			if !known || !ValidIDs([]string{pick.ConnectorID}) ||
				slices.ContainsFunc(req.EventSources, func(p *foundryv1.FoundryEventSourcePick) bool { return p.GetConnectorId() == pick.ConnectorID }) {
				return nil, malformed
			}
			req.EventSources = append(req.EventSources, &foundryv1.FoundryEventSourcePick{ConnectorId: pick.ConnectorID, Mode: mode})
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "GenerateOntology"); err != nil {
			return nil, err
		}
		return GenerateOntologyOperation{payload: payload, req: req}, nil
	case "answer_generation_questions":
		var payload AnswerGenerationQuestionsPayload
		malformed := invalid(fmt.Sprintf("answer_generation_questions takes payload {generation_id, round, answers, use_defaults}: the generation's question_round, "+
			"and up to %d answers, each {question_id, options, text} naming a question once with the labels of the options chosen and the user's own words "+
			"(1 to %d characters), at least one of the two; use_defaults leaves every question left out to the agent, which takes its recommended answer or decides, as its own choice", maxFoundryAnswers, agentquestion.MaxAnswerChars))
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.GenerationID}) || payload.Round < 1 || len(payload.Answers) > maxFoundryAnswers ||
			len(payload.Answers) == 0 && !payload.UseDefaults {
			return nil, malformed
		}
		req := &foundryv1.AnswerOntologyGenerationRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.GenerationID,
			Round: payload.Round, UseDefaults: payload.UseDefaults}
		for i, a := range payload.Answers {
			// Its shape: which options the question offers is the backend's to check.
			text := strings.TrimSpace(a.Text)
			labels := slices.Clone(a.Options)
			slices.Sort(labels)
			if a.QuestionID == "" || len(a.QuestionID) > agentquestion.MaxIDBytes || strings.ContainsFunc(a.QuestionID, unicode.IsControl) ||
				len(a.Text) > 4*agentquestion.MaxAnswerChars || a.Text != "" && text == "" || utf8.RuneCountInString(text) > agentquestion.MaxAnswerChars ||
				len(a.Options) == 0 && text == "" || len(a.Options) > agentquestion.MaxOptions || len(slices.Compact(labels)) < len(a.Options) ||
				slices.ContainsFunc(a.Options, func(label string) bool { return strings.TrimSpace(label) == "" || !utf8.ValidString(label) }) ||
				slices.ContainsFunc(req.Answers, func(given *foundryv1.AgentQuestionAnswer) bool { return given.GetQuestionId() == a.QuestionID }) {
				return nil, malformed
			}
			payload.Answers[i].Text = text
			if payload.Answers[i].Options == nil {
				payload.Answers[i].Options = []string{}
			}
			req.Answers = append(req.Answers, &foundryv1.AgentQuestionAnswer{QuestionId: a.QuestionID, Options: a.Options, Text: text})
		}
		// The answers are a person's, as the goal they carry on is.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "AnswerOntologyGeneration"); err != nil {
			return nil, err
		}
		return AnswerGenerationQuestionsOperation{payload: payload, req: req}, nil
	case "set_current_version":
		var payload SetCurrentVersionPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.VersionID}, payload.ExpectedCurrentVersionID) {
			return nil, invalid("set_current_version takes payload {version_id, expected_current_version_id}")
		}
		req := &foundryv1.SetCurrentOntologyVersionRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, VersionId: payload.VersionID, ExpectedCurrentVersionId: payload.ExpectedCurrentVersionID,
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "SetCurrentOntologyVersion"); err != nil {
			return nil, err
		}
		return SetCurrentVersionOperation{payload: payload, req: req}, nil
	case "revise_version":
		var payload ReviseVersionPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.VersionID}) || (payload.Partition != nil) == (len(payload.Edits) > 0) {
			return nil, invalid("revise_version takes payload {version_id, edits | partition, dry_run}")
		}
		req := &foundryv1.ReviseOntologyVersionRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, VersionId: payload.VersionID, DryRun: payload.DryRun}
		// A partition's shape, its size and whether the stamp splits are the backend's to check.
		if p := payload.Partition; p != nil {
			req.Partition = &foundryv1.OntologyPartition{Subgraphs: map[string]*foundryv1.OntologySubgraphPlan{}, Homes: &foundryv1.OntologyHomes{
				Types: p.Homes.Types, Relations: p.Homes.Relations, Rules: p.Homes.Rules, Constraints: p.Homes.Constraints,
			}}
			for name, sg := range p.Subgraphs {
				req.Partition.Subgraphs[name] = &foundryv1.OntologySubgraphPlan{Description: sg.Description, Uses: sg.Uses, Exports: sg.Exports}
			}
		} else {
			edits, err := OntologyEdits(payload.Edits)
			if err != nil {
				return nil, invalid(err.Error())
			}
			req.Edits = edits
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "ReviseOntologyVersion"); err != nil {
			return nil, err
		}
		return ReviseVersionOperation{payload: payload, req: req}, nil
	}
	return nil, invalid("unsupported Foundry operation")
}

// validateLoadOperation parses and authorizes the operations on an ontology's loads, on the ontology the target named.
func (s *Service) validateLoadOperation(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte, workspaceID, ontologyID string) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	switch input.Operation {
	case "create_load":
		var payload CreateLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.VersionID}) {
			return nil, invalid("create_load takes payload {version_id, staged}")
		}
		req := &foundryv1.CreateFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, VersionId: payload.VersionID, Staged: payload.Staged}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "CreateFoundryLoad"); err != nil {
			return nil, err
		}
		return CreateLoadOperation{payload: payload, req: req}, nil
	case "set_current_load":
		var payload SetCurrentLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) {
			return nil, invalid("set_current_load takes payload {load_id}")
		}
		req := &foundryv1.SetCurrentFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "SetCurrentFoundryLoad"); err != nil {
			return nil, err
		}
		return SetCurrentLoadOperation{payload: payload, req: req}, nil
	case "cancel_load":
		var payload CancelLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) {
			return nil, invalid("cancel_load takes payload {load_id}")
		}
		req := &foundryv1.CancelFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "CancelFoundryLoad"); err != nil {
			return nil, err
		}
		return CancelLoadOperation{payload: payload, req: req}, nil
	case "retry_load":
		var payload RetryLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) {
			return nil, invalid("retry_load takes payload {load_id}")
		}
		req := &foundryv1.RetryFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "RetryFoundryLoad"); err != nil {
			return nil, err
		}
		return RetryLoadOperation{payload: payload, req: req}, nil
	case "reload_subgraphs":
		var payload ReloadSubgraphsPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) || payload.VersionID != nil && !ValidIDs([]string{*payload.VersionID}) {
			// The payload it was given, cut short: what to fix is in it.
			got := string(raw)
			if len(got) > maxShownPayloadBytes {
				got = strings.ToValidUTF8(got[:maxShownPayloadBytes], "") + "…"
			}
			return nil, invalid(fmt.Sprintf("reload_subgraphs takes payload {load_id, subgraphs, version_id}: the current load's id, 1 to %d distinct subgraph names "+
				"its version declares, and optionally the ontology's current version to move the load to; it was given %s", foundrymodel.MaxSubgraphs, got))
		}
		sel, err := foundrymodel.NewFoundryReload(payload.Subgraphs, nil)
		if err != nil {
			return nil, invalid(err.Error())
		}
		// The selection sorted: its confirmation binds the same reload however its names were ordered.
		payload.Subgraphs = sel.Subgraphs()
		req := &foundryv1.ReloadFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID, Subgraphs: payload.Subgraphs,
			VersionId: payload.VersionID}
		// A reload's budget is a person's share, as the API's is.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "ReloadFoundryLoad"); err != nil {
			return nil, err
		}
		return ReloadSubgraphsOperation{payload: payload, req: req}, nil
	case "delete_load":
		var payload DeleteLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) {
			return nil, invalid("delete_load takes payload {load_id}")
		}
		req := &foundryv1.DeleteFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "DeleteFoundryLoad"); err != nil {
			return nil, err
		}
		return DeleteLoadOperation{payload: payload, req: req}, nil
	}
	return nil, invalid("unsupported Foundry operation")
}

// validateDocumentOperation parses and authorizes the operations on documents and their sets, on the ontology the target named.
func (s *Service) validateDocumentOperation(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte, workspaceID, ontologyID string) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	switch input.Operation {
	case "upload_document":
		var payload UploadDocumentPayload
		err := decodeStrict(raw, &payload)
		mediaType, known := document.MediaTypeOf(payload.Name)
		if err != nil || !ValidIDs([]string{payload.SetID}) || !document.ValidName(payload.Name) || !known ||
			payload.SizeBytes <= 0 || payload.SizeBytes > s.Documents.MaxBytesFor(mediaType) || !document.ValidSHA256(payload.SHA256) {
			return nil, invalid(fmt.Sprintf("upload_document takes payload {set_id, name, size_bytes, sha256}: a name of 1 to 255 characters with no slash, "+
				"ending .md, .markdown, .mdx, .txt, .json, .csv, .tsv, .jsonl, .ndjson, .parquet, .pdf or .vtt, the file's size in bytes, "+
				"at most %d KiB for Markdown, MDX, text and WebVTT, %d KiB for CSV, TSV, JSON, JSONL and Parquet, and %d KiB for PDF, "+
				"and its lowercase hex SHA-256", s.Documents.MaxBytes>>10, s.Documents.MaxTableBytes>>10, s.Documents.MaxPDFBytes>>10))
		}
		req := &foundryv1.CreateFoundryOntologyDocumentRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, SetId: payload.SetID, Name: payload.Name, MediaType: string(mediaType),
			SizeBytes: payload.SizeBytes, Sha256: payload.SHA256,
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "CreateFoundryOntologyDocument"); err != nil {
			return nil, err
		}
		return UploadDocumentOperation{payload: payload, Req: req}, nil
	case "create_document_set":
		var payload CreateDocumentSetPayload
		if decodeStrict(raw, &payload) != nil || !ValidFoundryName(payload.Name) || !ValidSetDescription(payload.Description) {
			return nil, invalid("create_document_set takes payload {name, description}: a name of 1 to 120 characters and a description of at most 1000")
		}
		req := &foundryv1.CreateFoundryOntologyDocumentSetRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Name: payload.Name, Description: payload.Description}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "CreateFoundryOntologyDocumentSet"); err != nil {
			return nil, err
		}
		return CreateDocumentSetOperation{payload: payload, req: req}, nil
	case "update_document_set":
		var payload UpdateDocumentSetPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.SetID}) || (payload.Name == nil && payload.Description == nil) ||
			(payload.Name != nil && !ValidFoundryName(*payload.Name)) || (payload.Description != nil && !ValidSetDescription(*payload.Description)) {
			return nil, invalid("update_document_set takes payload {set_id, name, description}: a name of 1 to 120 characters, a description of at most 1000, or both")
		}
		req := &foundryv1.UpdateFoundryOntologyDocumentSetRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, SetId: payload.SetID, Name: payload.Name, Description: payload.Description,
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "UpdateFoundryOntologyDocumentSet"); err != nil {
			return nil, err
		}
		return UpdateDocumentSetOperation{payload: payload, req: req}, nil
	case "move_document":
		var payload MoveDocumentPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.DocumentID, payload.SetID}) {
			return nil, invalid("move_document takes payload {document_id, set_id}")
		}
		req := &foundryv1.MoveFoundryOntologyDocumentRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.DocumentID, SetId: payload.SetID}
		if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite, "MoveFoundryOntologyDocument"); err != nil {
			return nil, err
		}
		return MoveDocumentOperation{payload: payload, req: req, workspaceID: workspaceID}, nil
	}
	return nil, invalid("unsupported Foundry operation")
}

// validateReviewOperation parses and authorizes the operations on review decisions, on the ontology the target named.
func (s *Service) validateReviewOperation(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte, workspaceID, ontologyID string) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	switch input.Operation {
	case "settle_review":
		var payload SettleReviewPayload
		if decodeStrict(raw, &payload) != nil || payload.ReviewID == "" || len(payload.ReviewID) > maxFoundryReviewIDBytes ||
			strings.ContainsFunc(payload.ReviewID, unicode.IsControl) {
			return nil, invalid("settle_review takes payload {review_id, decision}")
		}
		choice, err := ReviewChoice(payload.Decision)
		if err != nil {
			return nil, invalid(err.Error())
		}
		req := &foundryv1.SettleFoundryReviewRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, ReviewId: payload.ReviewID, Decision: choice}
		// The backend records who decided, so only a person settles a review.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "SettleFoundryReview"); err != nil {
			return nil, err
		}
		return SettleReviewOperation{payload: payload, Req: req}, nil
	case "remove_review_decision":
		var payload RemoveReviewDecisionPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.DecisionID}) || len(payload.DecisionID) > maxFoundryDecisionIDBytes {
			return nil, invalid("remove_review_decision takes payload {decision_id}: a decision's id, as " + toolFoundryListReviewDecisions + " lists it")
		}
		req := &foundryv1.DeleteFoundryReviewDecisionRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.DecisionID}
		// As settling: only a person, who manages the ontology, removes a person's decision.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "DeleteFoundryReviewDecision", "ListFoundryReviewDecisions"); err != nil {
			return nil, err
		}
		// The decision as it stands, read at prepare and again at execute: no withdraws, which
		// are no saved decisions and can't be removed.
		listed, err := s.Foundry.ListFoundryReviewDecisions(ctx, &foundryv1.ListFoundryReviewDecisionsRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, Ids: []string{payload.DecisionID}})
		if err != nil {
			return nil, FoundryError(err)
		}
		for _, d := range listed.GetDecisions() {
			if d.GetId() == payload.DecisionID {
				return RemoveReviewDecisionOperation{payload: payload, req: req, decision: FoundryReviewDecision(d)}, nil
			}
		}
		return nil, detailedToolError{code: errCodeFailedPrecondition,
			message: "this ontology holds no saved review decision with that id: list them with " + toolFoundryListReviewDecisions}
	}
	return nil, invalid("unsupported Foundry operation")
}

// OntologyEdits checks a revision's edits as the backend does: 1 to 100, each a put or a
// remove of a distinct item id of at most 256 bytes, their TOML at most 1 MiB in all.
func OntologyEdits(edits []OntologyEditPayload) ([]*foundryv1.OntologyEdit, error) {
	if len(edits) == 0 || len(edits) > maxFoundryEdits {
		return nil, errors.New("revise_version takes 1 to 100 edits")
	}
	out := make([]*foundryv1.OntologyEdit, 0, len(edits))
	seen := map[string]bool{}
	tomlBytes := 0
	for _, edit := range edits {
		var item string
		switch {
		case edit.Put != nil && edit.Remove == nil:
			item, tomlBytes = edit.Put.ItemID, tomlBytes+len(edit.Put.TOML)
			out = append(out, &foundryv1.OntologyEdit{Edit: &foundryv1.OntologyEdit_Put{Put: &foundryv1.OntologyPut{ItemId: edit.Put.ItemID, Toml: edit.Put.TOML}}})
		case edit.Remove != nil && edit.Put == nil:
			item = edit.Remove.ItemID
			out = append(out, &foundryv1.OntologyEdit{Edit: &foundryv1.OntologyEdit_Remove{Remove: &foundryv1.OntologyRemove{ItemId: item}}})
		default:
			return nil, errors.New("each edit is {put: {item_id, toml}} or {remove: {item_id}}")
		}
		if strings.TrimSpace(item) == "" || len(item) > maxFoundryEditItemBytes || seen[item] {
			return nil, errors.New("edits need distinct item ids of at most 256 bytes")
		}
		seen[item] = true
	}
	if tomlBytes > maxFoundryEditTOMLBytes {
		return nil, errors.New("the edits' TOML is past 1 MiB")
	}
	return out, nil
}

// ReviewChoice is the one decision a review takes: resolve to an entity or to none, set or
// remove the property, or release or reject the statement read, by its hash.
func ReviewChoice(decision ReviewDecisionPayload) (*foundryv1.FoundryReviewChoice, error) {
	wrong := errors.New("decision is {resolve: {entity_key}}, {resolve: {not_in_data: true}}, {prop: {text|integer|number|boolean|null: value}}, " +
		"{release: {statement_hash}} or {reject: {statement_hash}}, with the review's statement_hash")
	resolve, prop, release, reject := decision.Resolve, decision.Prop, decision.Release, decision.Reject
	given := 0
	for _, set := range []bool{resolve != nil, prop != nil, release != nil, reject != nil} {
		if set {
			given++
		}
	}
	if given != 1 {
		return nil, wrong
	}
	switch {
	case release != nil && foundrySHA256Pattern.MatchString(release.StatementHash):
		return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Release{
			Release: &foundryv1.FoundryReleaseChoice{StatementHash: release.StatementHash}}}, nil
	case reject != nil && foundrySHA256Pattern.MatchString(reject.StatementHash):
		return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Reject{
			Reject: &foundryv1.FoundryRejectChoice{StatementHash: reject.StatementHash}}}, nil
	case resolve != nil:
		switch {
		case resolve.EntityKey != "" && !resolve.NotInData:
			return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{
				Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_EntityKey{EntityKey: resolve.EntityKey}}}}, nil
		case resolve.EntityKey == "" && resolve.NotInData:
			return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{
				Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_NotInData{NotInData: true}}}}, nil
		}
	case prop != nil:
		var value *foundryv1.FoundryPropValue
		set := 0
		if prop.Null {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Null{}}
		}
		if prop.Text != nil {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Text{Text: *prop.Text}}
		}
		if prop.Integer != nil {
			// As JSON writes it, so the card and the decision read the same digits: no plus sign or
			// leading zero.
			n, err := strconv.ParseInt(*prop.Integer, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != *prop.Integer {
				return nil, errors.New("an integer is a string of its digits within int64, as JSON writes it: no plus sign or leading zeros")
			}
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Integer{Integer: n}}
		}
		if prop.Number != nil {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Number{Number: *prop.Number}}
		}
		if prop.Boolean != nil {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Boolean{Boolean: *prop.Boolean}}
		}
		if set == 1 {
			return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{Prop: value}}, nil
		}
	}
	return nil, wrong
}

// ValidFoundryName is a name of 1 to 120 characters once trimmed, as the backend takes an
// ontology's, a document set's, a database's and a project's.
func ValidFoundryName(name string) bool {
	trimmed := strings.TrimSpace(name)
	return trimmed != "" && utf8.RuneCountInString(trimmed) <= maxFoundryNameChars
}

func ValidSetDescription(description string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(description)) <= maxFoundrySetDescription
}

// CutFoundryTarget parses <kind>:<workspace_id>/<id>.
func CutFoundryTarget(target, kind string) (string, string, bool) {
	rest, ok := strings.CutPrefix(target, kind+":")
	if !ok {
		return "", "", false
	}
	workspaceID, id, ok := strings.Cut(rest, "/")
	return workspaceID, id, ok && ValidIDs([]string{workspaceID, id})
}

// TargetKind is the audit resource kind of a target, or empty for one that doesn't parse. A
// workflow: target is audited as kind automation, the name the audit kept from before the rename.
func TargetKind(target string) string {
	kind, _, ok := strings.Cut(target, ":")
	switch {
	case !ok:
		return ""
	case kind == "workflow":
		return "automation"
	case kind == "tenant" || kind == "workspace" || kind == "connector" || kind == "ontology" || kind == "dashboard":
		return kind
	default:
		return ""
	}
}
