package integration

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// What work cost is said where the host shows costs (an install), a 0 included, and nowhere
// else: every result that could say it leaves it out, with the usage of an engine's result.
func TestCostsAreSaidOnlyWhereTheHostShowsThem(t *testing.T) {
	definition, err := structpb.NewStruct(map[string]any{"status": "done", "usage": map[string]any{"input": 12.0, "usd": 0.5}})
	require.NoError(t, err)
	version := &foundryv1.OntologyVersion{Id: "version-1", Format: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE, Definition: definition}
	// The result, and the field that says its cost.
	for name, tc := range map[string]struct {
		of    func(s *Service) any
		field string
	}{
		"a question": {func(s *Service) any {
			return s.FoundryQuestion(&foundryv1.FoundryQuestion{Id: "question-1", UsdMicros: 1_250_000,
				ResultJson: `{"status":"answered","queries":[],"usage":{"input":12,"usd":0.25}}`})
		}, `"usd_micros":1250000`},
		"a question charged nothing": {func(s *Service) any { return s.FoundryQuestion(&foundryv1.FoundryQuestion{Id: "question-1"}) }, `"usd_micros":0`},
		"a load": {func(s *Service) any {
			return s.FoundryLoad("workspace-1", "ontology-1", &foundryv1.FoundryLoad{UsdMicros: 7})
		}, `"usd_micros":7`},
		"a document's reading": {func(s *Service) any {
			return s.FoundryDocument(&foundryv1.FoundryDocument{Extraction: &foundryv1.FoundryDocumentExtraction{UsdMicros: 7}})
		}, `"usd_micros":7`},
		"a workflow's run": {func(s *Service) any {
			return s.FoundryAutomationRun("workspace-1", &foundryv1.FoundryAutomationRun{UsdMicros: 7})
		}, `"usd_micros":7`},
		"a use case run's assessment": {func(s *Service) any {
			return s.FoundryWorkflowRun(&foundryv1.FoundryWorkflowRun{Assessment: &foundryv1.FoundryWorkflowAssessment{UsdMicros: 7,
				AssessmentJson: `{"verdict":"helpful","usage":{"usd":0.1}}`}})
		}, `"usd_micros":7`},
		"a version's definition": {func(s *Service) any { return s.FoundryVersion("workspace-1", "ontology-1", version, true) }, `"usd":0.5`},
		"a revision's result": {func(s *Service) any {
			return s.FoundryGeneration("workspace-1", "ontology-1", &foundryv1.OntologyGeneration{
				Revision: &foundryv1.OntologyRevision{Result: &foundryv1.OntologyRevision_ResultJson{ResultJson: `{"status":"done","usage":{"usd":0.5}}`}}})
		}, `"usd":0.5`},
	} {
		assert.Contains(t, mustJSON(t, tc.of(&Service{ShowsCosts: true})), tc.field, name)
		hidden := mustJSON(t, tc.of(&Service{}))
		assert.NotContains(t, hidden, "usd", name)
		assert.NotContains(t, hidden, `"usage"`, name)
	}

	// The questions' limits are their counts alone, metered or not, and a draft says no spend.
	args := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1"}
	for _, unmetered := range []bool{false, true} {
		listed := called(t, &Service{Foundry: &questionsBackend{budget: &foundryv1.FoundryQuestionBudget{
			MonthlyUsdMicros: 30_000_000, SpentUsdMicros: 1_250_000, ReservedUsdMicros: 500_000, QuestionUsdMicros: 500_000,
			MaxSteps: 20, MaxWallSecs: 299, ConcurrentLimit: 2, HourlyLimit: 30, Unmetered: unmetered,
		}}}, toolFoundryListQuestions, args)
		assert.Equal(t, map[string]any{"max_steps": 20.0, "max_wall_secs": 299.0, "concurrent_limit": 2.0, "hourly_limit": 30.0}, listed["budget"])
	}
	draft := called(t, &Service{Foundry: &generationBackend{version: draftVersion(t, definition.AsMap()), generation: &foundryv1.OntologyGeneration{
		Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_SUCCEEDED, ResultVersionId: "version-1"}}},
		toolFoundryGetGeneration, generationArgs)["generation"].(map[string]any)["draft"]
	assert.Contains(t, draft, "status")
	assert.NotContains(t, draft, "usd")
}

// No tool of a host that shows no costs names one: not in what it does, takes or returns, a
// month's budget or an amount included.
func TestToolsNameNoCostWhereTheHostShowsNone(t *testing.T) {
	money := regexp.MustCompile(`(?i)usd|dollar|\$\d|\bcents?\b|priced model|spen[dt]|month's budget`)
	s := &Service{Foundry: &generationBackend{}, Workflows: &workflowBackend{}, FoundryURL: "https://foundry.example.com", Events: true, SignIn: true, PublicDashboards: true}
	tools, err := connect(t, s, everyTool()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	require.Greater(t, len(tools.Tools), 30)
	for _, tool := range tools.Tools {
		for part, text := range map[string]string{"description": tool.Description, "input": mustJSON(t, tool.InputSchema), "output": mustJSON(t, tool.OutputSchema)} {
			// The engine's name for the limit that ended a question isn't an amount.
			text = strings.ReplaceAll(text, "names the cap that ended it: spend, steps", "")
			assert.Empty(t, money.FindAllString(text, -1), "%s's %s", tool.Name, part)
		}
	}
}
