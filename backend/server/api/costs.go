package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
)

// costless runs a call and takes what work cost out of its answer once the AI
// a workspace's plan includes decides what runs (Billing.AllowanceDecides):
// beside the percent of it that is used, the cost of a question or a load
// would say how much a plan includes. Until then, and on an install, whose
// work is paid for by whoever runs it, an answer is the handler's own.
func (s *Service) costless(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	resp, err := handler(ctx, req)
	if answer, ok := resp.(proto.Message); ok && err == nil && s.deps.Cfg.Billing.AllowanceDecides(time.Now()) {
		dropCosts(answer.ProtoReflect())
	}
	return resp, err
}

// withUsage are the fields holding what the ontology agent wrote, whose
// "usage" says what its model calls cost and how many tokens they took.
var withUsage = map[protoreflect.FullName]bool{
	"helix.foundry.v1.OntologyVersion.definition":                true,
	"helix.foundry.v1.OntologyGeneration.proposal":               true,
	"helix.foundry.v1.FoundryQuestion.result_json":               true,
	"helix.foundry.v1.FoundryQuestionEvent.event_json":           true,
	"helix.foundry.v1.FoundryWorkflowAssessment.assessment_json": true,
}

// dropCosts clears every amount of money in m, however deep: the fields named
// in US dollars, and the agent's usage (withUsage). An owner's own rates for a
// model are strings, and stay.
func dropCosts(m protoreflect.Message) {
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case withUsage[f.FullName()] && f.Kind() == protoreflect.StringKind:
			var said map[string]json.RawMessage
			if json.Unmarshal([]byte(v.String()), &said) != nil || said["usage"] == nil {
				return true
			}
			delete(said, "usage")
			if kept, err := json.Marshal(said); err == nil {
				m.Set(f, protoreflect.ValueOfString(string(kept)))
			}
		case withUsage[f.FullName()]:
			if said, ok := v.Message().Interface().(*structpb.Struct); ok {
				delete(said.Fields, "usage")
			}
		case isCost(f):
			m.Clear(f)
		case f.IsMap():
			if f.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, v protoreflect.Value) bool {
					dropCosts(v.Message())
					return true
				})
			}
		case f.Message() == nil:
		case f.IsList():
			for i := range v.List().Len() {
				dropCosts(v.List().Get(i).Message())
			}
		default:
			dropCosts(v.Message())
		}
		return true
	})
}

// isCost reports whether f is an amount in US dollars: a number with "usd"
// as a word of its name, as every one of the contract's is called.
func isCost(f protoreflect.FieldDescriptor) bool {
	return (f.Kind() == protoreflect.Int64Kind || f.Kind() == protoreflect.DoubleKind) && slices.Contains(strings.Split(string(f.Name()), "_"), "usd")
}
