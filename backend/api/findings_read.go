package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/engineread"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/sample"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// currentLoad is the load a findings call reads: the ontology's current one,
// FAILED_PRECONDITION without one or while it can't be read. A grantee reads
// the load its grants were admitted on.
func (s *Service) currentLoad(ctx context.Context, o *foundrymodel.FoundryOntology) (*foundrymodel.FoundryLoad, error) {
	if g, ok := granteeLoad(ctx); ok {
		load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, g.LoadID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "get load: %v", err)
		}
		return load, nil
	}
	return s.currentReviewLoad(ctx, o)
}

// readItems reads items of load on the interactive lane, as the caller (a
// partial grantee's reads are narrowed to what they hold), at the day findings
// ask on (the sample's anchor day for the sample company, else today): one
// outcome per item. The call's own failures are the caller's, as ReadFoundryGraph's
// are: a database that is starting or whose queries are paused answers as foundry-read
// says (UNAVAILABLE, FAILED_PRECONDITION).
func (s *Service) readItems(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, items []json.RawMessage) ([]findings.Outcome, error) {
	asked, err := sample.AskedAt(ctx, s.deps.DB, o.ID, time.Now())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the day to ask on: %v", err)
	}
	return s.readItemsAt(ctx, o, load, items, findings.DayOf(asked))
}

// readItemsAt is readItems as of another day: a finding made on an earlier day is read again there to tell
// the day's passing from a change in the data.
func (s *Service) readItemsAt(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, items []json.RawMessage, asked findings.Day) ([]findings.Outcome, error) {
	if s.deps.FoundryRead == nil {
		return nil, status.Error(codes.Unavailable, "graph reads are not available here")
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, load.VersionID)
	if err != nil {
		return nil, err
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil || v.Format != foundrymodel.OntologyFormatAgentBundle {
		return nil, status.Errorf(codes.Internal, "the load's version %s is not an ontology agent draft", v.ID)
	}
	// The version's mappings go with every read: the catalogue (`measures`) plans from them, and a grantee's reads narrow by them.
	base := &foundryreadv1.ReadRequest{
		WorkspaceId: o.WorkspaceID, OntologyId: o.ID, LoadId: load.ID, OntologyVersion: load.OntologyVersion(),
		OntologyToml: def.OntologyTOML, MappingsToml: def.MappingsTOML, AskedAt: asked.String(),
	}
	if l, ok := granteeLoad(ctx); ok && l.Partial {
		g, _ := access.GranteeFrom(ctx)
		if base.VisibilityJson, err = s.granteeVisibility(ctx, g, load.ID); err != nil {
			return nil, err
		}
	}
	out := make([]findings.Outcome, 0, len(items))
	for len(items) > 0 {
		n := min(len(items), ontologyagent.MaxReads)
		call, err := engineread.NewCall(items[:n])
		if err != nil {
			return nil, status.Errorf(codes.Internal, "encode reads: %v", err)
		}
		res := call.Invalid() // every item refused by the contract, as the engine would
		if call.Body != "" {
			req := proto.Clone(base).(*foundryreadv1.ReadRequest)
			req.ReadsJson = call.Body
			resp, err := s.deps.FoundryRead.Read(ctx, req)
			if err != nil {
				return nil, err
			}
			if res, err = call.Parse(resp.GetResultJson(), 0); err != nil {
				return nil, status.Errorf(codes.Internal, "the graph reader returned a result Helix can't read: %v", err)
			}
		}
		out = append(out, res.Outcomes...)
		items = items[n:]
	}
	return out, nil
}

// huntSchema is what criteria are checked against: the types and properties of
// the load's version, and the sources the engine's plan says fill each type.
// A plan the engine can't make leaves nothing to check absences by: that is a
// refusal, not a guess.
func (s *Service) huntSchema(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad) (findings.Schema, error) {
	schema, _, err := s.huntPlan(ctx, o, load)
	return schema, err
}

// huntPlan is huntSchema with the engine's whole plan, which a draft reads the categorical props' own measures from.
func (s *Service) huntPlan(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad) (findings.Schema, findings.Plan, error) {
	v, err := s.loadOntologyVersion(ctx, o.ID, load.VersionID)
	if err != nil {
		return findings.Schema{}, findings.Plan{}, err
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil {
		return findings.Schema{}, findings.Plan{}, status.Errorf(codes.Internal, "the load's version %s does not read", v.ID)
	}
	schema, err := schemaOf(def.OntologyTOML)
	if err != nil {
		return findings.Schema{}, findings.Plan{}, status.Errorf(codes.Internal, "the load's version %s does not read: %v", v.ID, err)
	}
	catalogue, err := ontologyagent.NewReads(ontologyagent.MeasuresRead{})
	if err != nil {
		return findings.Schema{}, findings.Plan{}, status.Errorf(codes.Internal, "the catalogue read: %v", err)
	}
	raw, err := json.Marshal(catalogue)
	if err != nil {
		return findings.Schema{}, findings.Plan{}, status.Errorf(codes.Internal, "the catalogue read: %v", err)
	}
	var asks []json.RawMessage
	if err := json.Unmarshal(raw, &asks); err != nil {
		return findings.Schema{}, findings.Plan{}, status.Errorf(codes.Internal, "the catalogue read: %v", err)
	}
	out, err := s.readItems(ctx, o, load, asks)
	if err != nil {
		return findings.Schema{}, findings.Plan{}, err
	}
	answer, ok := out[0].(findings.Answered)
	if !ok {
		return findings.Schema{}, findings.Plan{}, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDINGS_NOT_PLANNED",
			"the ontology's data can't be planned yet, so criteria can't be checked: try again once its load is ready")
	}
	plan, err := findings.ParsePlan(answer.Answer)
	if err != nil {
		return findings.Schema{}, findings.Plan{}, status.Errorf(codes.Internal, "the engine's plan does not read: %v", err)
	}
	schema.Fills = plan.Fills
	return schema, plan, nil
}

// schemaOf reads a version's ontology.toml: [types.<Type>] with props
// (name = type) and identifiers (prop = kind).
func schemaOf(ontologyTOML string) (findings.Schema, error) {
	var doc struct {
		Types map[string]struct {
			Props       map[string]string `toml:"props"`
			Identifiers map[string]string `toml:"identifiers"`
		} `toml:"types"`
	}
	if _, err := toml.Decode(ontologyTOML, &doc); err != nil {
		return findings.Schema{}, err
	}
	out := findings.Schema{Types: map[string]findings.SchemaType{}}
	for name, t := range doc.Types {
		st := findings.SchemaType{Props: map[string]findings.PropType{}}
		for prop, ty := range t.Props {
			st.Props[prop] = propType(ty)
		}
		for prop := range t.Identifiers {
			st.Identifiers = append(st.Identifiers, prop)
		}
		out.Types[name] = st
	}
	return out, nil
}

func propType(ty string) findings.PropType {
	switch strings.ToLower(ty) {
	case "date":
		return findings.PropDate
	case "datetime", "timestamp":
		return findings.PropDateTime
	case "integer", "int", "float", "double", "number", "decimal":
		return findings.PropNumber
	case "bool", "boolean":
		return findings.PropBool
	}
	return findings.PropText
}

// limited is a findings call refused for its rate: RESOURCE_EXHAUSTED saying
// how long to wait.
func limited(err error) error {
	var l *foundrystore.FoundryFindingCallLimited
	if !errors.As(err, &l) {
		return nil
	}
	return status.Errorf(codes.ResourceExhausted, "too many %s requests: try again in %s", l.Kind, l.Retry.Round(time.Second))
}

// findingsOff refuses findings' work where they are switched off, for the
// whole deployment or this workspace.
func (s *Service) findingsOn(ctx context.Context, workspaceID string) (*foundrymodel.FoundryFindingsSettings, bool, error) {
	set, err := s.deps.DB.GetFoundryFindingsSettings(ctx, workspaceID)
	if err != nil {
		return nil, false, status.Errorf(codes.Internal, "read the findings settings: %v", err)
	}
	return set, s.deps.Cfg.Foundry.Findings.Enabled && set.Enabled, nil
}

// segmentProto is one segment of words made by code.
func segmentProto(s findings.Segment) *foundryv1.FoundryFindingSegment {
	switch s := s.(type) {
	case findings.Text:
		return &foundryv1.FoundryFindingSegment{Part: &foundryv1.FoundryFindingSegment_Text{Text: s.S}}
	case findings.SegmentValue:
		return &foundryv1.FoundryFindingSegment{Part: &foundryv1.FoundryFindingSegment_Value{Value: &foundryv1.FoundryFindingSegmentValue{
			Display: s.Display, Slot: s.Slot, Evidence: string(s.E), Pointer: s.Pointer}}}
	}
	panic(fmt.Sprintf("api: segment %T", s)) // findings.Segment is closed
}

func segmentsOf(segs []findings.Segment) []*foundryv1.FoundryFindingSegment {
	out := make([]*foundryv1.FoundryFindingSegment, len(segs))
	for i, s := range segs {
		out[i] = segmentProto(s)
	}
	return out
}

// notFoundOr maps the store's ErrNotFound to NOT_FOUND saying what, and any
// other error to INTERNAL saying doing.
func notFoundOr(err error, what, doing string) error {
	if errors.Is(err, foundrystore.ErrNotFound) {
		return status.Error(codes.NotFound, what+" not found")
	}
	return status.Errorf(codes.Internal, "%s: %v", doing, err)
}
