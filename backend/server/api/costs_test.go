package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/helixdb/helix-foundry/backend/config"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// Once the AI a plan includes decides, no answer says what work cost, however
// deep it sits; before that, and on an install, an answer is the handler's own.
func TestAnswersSayNoCostOnceTheAllowanceDecides(t *testing.T) {
	definition, err := structpb.NewStruct(map[string]any{"status": "done", "usage": map[string]any{"usd": 1.25}})
	if err != nil {
		t.Fatal(err)
	}
	answer := func() *foundryv1.ListFoundryQuestionsResponse {
		return &foundryv1.ListFoundryQuestionsResponse{
			Questions: []*foundryv1.FoundryQuestion{{Id: "q-1", Question: "Costs 5 usd?", UsdMicros: 7,
				ResultJson: `{"answer":{"text":"it has \"usage\""},"usage":{"usd":0.07}}`}},
			Budget: &foundryv1.FoundryQuestionBudget{HourlyLimit: 30, SpentUsdMicros: 9, MonthlyUsdMicros: 100},
		}
	}
	day := allowancetest.Billing()
	day.AllowanceFrom = time.Now().Add(time.Hour)
	install := allowancetest.Billing()
	install.Plans[1].AutumnPlanID = ""
	for name, c := range map[string]struct {
		billing config.Billing
		drops   bool
	}{"once it decides": {allowancetest.Billing(), true}, "before the day": {day, false}, "on an install": {install, false}} {
		s := &Service{deps: &runtimeDeps{Cfg: &config.Config{Billing: c.billing}}}
		want := answer()
		if c.drops {
			want.Questions[0].UsdMicros, want.Questions[0].ResultJson = 0, `{"answer":{"text":"it has \"usage\""}}`
			want.Budget.SpentUsdMicros, want.Budget.MonthlyUsdMicros = 0, 0
		}
		got, err := s.costless(context.Background(), nil, nil, func(context.Context, any) (any, error) { return answer(), nil })
		if err != nil || !proto.Equal(got.(proto.Message), want) {
			t.Errorf("%s = (%v, %v), want %v", name, got, err, want)
		}

		version := &foundryv1.OntologyVersion{Id: "v-1", Definition: proto.Clone(definition).(*structpb.Struct)}
		if _, err := s.costless(context.Background(), nil, nil, func(context.Context, any) (any, error) { return version, nil }); err != nil {
			t.Fatal(err)
		}
		if fields := version.GetDefinition().GetFields(); (fields["usage"] == nil) != c.drops || fields["status"].GetStringValue() != "done" {
			t.Errorf("%s: definition = %v", name, fields)
		}
	}

	s := &Service{deps: &runtimeDeps{Cfg: &config.Config{Billing: allowancetest.Billing()}}}
	refused := errors.New("refused")
	if got, err := s.costless(context.Background(), nil, nil, func(context.Context, any) (any, error) { return (*foundryv1.FoundryQuestion)(nil), refused }); !errors.Is(err, refused) || got.(*foundryv1.FoundryQuestion) != nil {
		t.Errorf("a refusal = (%v, %v)", got, err)
	}
	// What isn't the agent's JSON is left as it is.
	odd := &foundryv1.FoundryQuestion{ResultJson: "not json"}
	dropCosts(odd.ProtoReflect())
	if odd.GetResultJson() != "not json" {
		t.Errorf("result = %q", odd.GetResultJson())
	}
}

// Every amount of money an answer can hold is known by its name, so a new one
// is dropped as these are. An owner's own rates for a model are strings, and
// theirs to read.
func TestEveryCostInTheContractIsKnownByItsName(t *testing.T) {
	seen := map[protoreflect.FullName]bool{}
	var walk func(m protoreflect.MessageDescriptor)
	walk = func(m protoreflect.MessageDescriptor) {
		if seen[m.FullName()] {
			return
		}
		seen[m.FullName()] = true
		for i := range m.Fields().Len() {
			f := m.Fields().Get(i)
			if strings.Contains(string(f.Name()), "usd") && !isCost(f) && !strings.HasSuffix(string(f.Name()), "_usd_per_mtok") {
				t.Errorf("%s is left in an answer", f.FullName())
			}
			if f.Message() != nil {
				walk(f.Message())
			}
		}
	}
	methods := foundryv1.File_helix_foundry_v1_foundry_proto.Services().ByName("FoundryService").Methods()
	for i := range methods.Len() {
		walk(methods.Get(i).Output())
	}
	for name := range withUsage {
		d, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
		if err != nil {
			t.Errorf("withUsage names no field of the contract: %v", err)
			continue
		}
		if f := d.(protoreflect.FieldDescriptor); !seen[f.ContainingMessage().FullName()] || f.Kind() != protoreflect.StringKind && f.Message().FullName() != "google.protobuf.Struct" {
			t.Errorf("%s is no JSON in an answer", name)
		}
	}
}
