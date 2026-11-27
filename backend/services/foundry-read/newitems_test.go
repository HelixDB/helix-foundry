package foundryread

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
)

// The reads of contract 4.36.0 and their answers, as the engine's own tests
// send and see them.
const (
	findingsReads = `[{"measures":{"syncs":{"stripe":"2026-10-10"}}},` +
		`{"impact":{"change":{"remove":[{"link":"signed_by","subject":{"type":"Contract","id":"msa"},"object":{"type":"Person","id":"ann"}}]},"watch":"constraints"}},` +
		`{"sections":{"text":"signed","scope":{"set":"set_1"}}},` +
		`{"sections":{"spans":[{"document":"contracts","section":0,"start":4,"end":7}]}}]`
	findingsAnswers = `{"ok":{"kind":"measures","measures":[],"preds":[],"fills":{},"ends":{},"left_out":0,"refused":[]}},` +
		`{"ok":{"kind":"impact","opened":[{"constraint":"must_sign","severity":"warn","entities":[{"type":"Contract","id":"msa"}]}],"resolved":[],"gained":[],"lost":[]}},` +
		`{"ok":{"kind":"sections","hits":[],"read":{"documents":1,"sections":3,"too_long":0,"bytes":120}}},` +
		`{"ok":{"kind":"spans","spans":[{"document":"contracts","section":0,"start":4,"end":7,"text":"abc"}]}}`
	admitReads   = `[{"admit":{"items":[{"view":{}},{"entity":{"type":"Customer","id":"scus_1"}}]}}]`
	admitAnswers = `{"ok":{"kind":"admit","verdicts":[{"verdict":"whole"},{"verdict":"narrowed","why":{"cause":"documents"}}]}}`
)

// resultOf is a Read result of answers whose reads sent Helix these requests.
func resultOf(answers string, helix uint64, requests ...string) string {
	return `{"asked_at":"2026-10-20","results":[` + answers + `],"stats":{"instances":0,"wall_ms":1,"helix_requests":` +
		strconv.FormatUint(helix, 10) + `,"requests":[` + strings.Join(requests, ",") + `]}}`
}

func TestReadNewItems(t *testing.T) {
	ctx := context.Background()
	findings := func(lane foundryreadv1.ReadLane) *foundryreadv1.ReadRequest {
		req := inLane(lane, "ws-1", "ont-1")
		req.ReadsJson, req.MappingsToml = findingsReads, "[[mappings]]\n"
		return req
	}
	zeros := []string{"0", "0", "0", "0"}

	// Every lane but admit takes the four reads, sends the agent the lane's
	// own budget, and relays the answers as written.
	for name, tc := range map[string]struct {
		lane foundryreadv1.ReadLane
		cap  uint64
	}{"interactive": {foundryreadv1.ReadLane_READ_LANE_INTERACTIVE, 0}, "background": {background, 2_000}} {
		t.Run(name+" takes measures, impact and sections", func(t *testing.T) {
			h := newHarness(t)
			want := resultOf(findingsAnswers, 0, zeros...)
			h.agent.result = func([]string) string { return want }
			resp, err := h.reader.Read(ctx, findings(tc.lane))
			if err != nil || resp.GetResultJson() != want {
				t.Fatalf("response = %s, %v", resp.GetResultJson(), err)
			}
			requests, _ := h.agent.calls()
			if requests[0].Budget.HelixRequests != tc.cap || requests[0].MappingsTOML != "[[mappings]]\n" {
				t.Fatalf("request = %+v", requests[0])
			}
			if err := contracttest.Validate(t, contracttest.Schema(t, "read_request.json"), []byte(h.agent.bodies[0])); err != nil {
				t.Fatalf("the request does not match read_request.json: %v", err)
			}
		})
	}

	t.Run("holds the agent to the lane's Helix request cap", func(t *testing.T) {
		for name, tc := range map[string]struct {
			lane   foundryreadv1.ReadLane
			result string
			code   codes.Code
		}{
			"background at its cap":         {background, resultOf(findingsAnswers, 2000, "0", "1999", "1", "0"), codes.OK},
			"the call's unmetered checks":   {background, resultOf(findingsAnswers, 2001, "0", "0", "1999", "0"), codes.OK},
			"reads together past the cap":   {background, resultOf(findingsAnswers, 2001, "0", "1000", "1001", "0"), codes.Internal},
			"a read past the cap":           {background, resultOf(findingsAnswers, 0, "0", "0", "2001", "0"), codes.Internal},
			"a measures read that read":     {background, resultOf(findingsAnswers, 1, "1", "0", "0", "0"), codes.Internal},
			"interactive past the default":  {foundryreadv1.ReadLane_READ_LANE_INTERACTIVE, resultOf(findingsAnswers, 0, "10001", "0", "0", "0"), codes.Internal},
			"an unknown read kind":          {background, strings.Replace(resultOf(findingsAnswers, 0, zeros...), `"kind":"impact"`, `"kind":"forecast"`, 1), codes.Internal},
			"an answer with an extra field": {background, strings.Replace(resultOf(findingsAnswers, 0, zeros...), `"left_out":0`, `"left_out":0,"extra":1`, 1), codes.Internal},
			"stats of the wrong reads":      {background, resultOf(findingsAnswers, 0, "0", "0"), codes.Internal},
			"a replay answered as a search": {background, strings.Replace(resultOf(findingsAnswers, 0, zeros...), `"kind":"spans","spans":[{"document":"contracts","section":0,"start":4,"end":7,"text":"abc"}]`, `"kind":"sections","hits":[],"read":{"documents":0,"sections":0,"too_long":0,"bytes":0}`, 1), codes.Internal},
		} {
			h := newHarness(t)
			h.agent.result = func([]string) string { return tc.result }
			if _, err := h.reader.Read(ctx, findings(tc.lane)); status.Code(err) != tc.code {
				t.Errorf("%s: %v, want %s", name, err, tc.code)
			}
		}
	})

	// A read the engine couldn't answer is an answer of its own class, and a
	// database that is starting or paused refuses the call with its class.
	t.Run("relays a read's failure with its class", func(t *testing.T) {
		failures := `{"error":{"code":"too_broad","message":"31,000 matches","limit":20000,"count":31000}},` +
			`{"error":{"code":"budget","message":"past helix_requests","limit":2000}},` +
			`{"error":{"code":"not_visible","message":"measures need the whole load"}},` +
			`{"error":{"code":"hub","message":"a list past per_list","limit":10000}}`
		h := newHarness(t)
		want := resultOf(failures, 0, zeros...)
		h.agent.result = func([]string) string { return want }
		if resp, err := h.reader.Read(ctx, findings(background)); err != nil || resp.GetResultJson() != want {
			t.Fatalf("response = %s, %v", resp.GetResultJson(), err)
		}
		for name, tc := range map[string]struct {
			err  error
			code codes.Code
		}{
			"a database starting": {status.Error(codes.Unavailable, "the database is starting"), codes.Unavailable},
			"a database paused":   {status.Error(codes.FailedPrecondition, "queries are paused"), codes.FailedPrecondition},
		} {
			h := newHarness(t)
			h.agent.err = tc.err
			if _, err := h.reader.Read(ctx, findings(background)); status.Code(err) != tc.code || status.Convert(err).Message() != status.Convert(tc.err).Message() {
				t.Errorf("%s: %v", name, err)
			}
		}
	})

	// What the engine would refuse as invalid never reaches it.
	t.Run("refuses a new read that isn't one", func(t *testing.T) {
		h := newHarness(t)
		for name, reads := range map[string]string{
			"an impact taking nothing": `[{"impact":{"change":{},"watch":"constraints"}}]`,
			"an admit of an admit":     `[{"admit":{"items":[{"admit":{"items":[{"view":{}}]}}]}}]`,
			"a search of no scope":     `[{"sections":{"text":"signed"}}]`,
			"a measures of no keys":    `[{"measures":{"keys":[]}}]`,
		} {
			req := findings(background)
			req.ReadsJson = reads
			if _, err := h.reader.Read(ctx, req); status.Code(err) != codes.InvalidArgument {
				t.Errorf("%s: %v", name, err)
			}
		}
		if requests, _ := h.agent.calls(); len(requests) != 0 {
			t.Fatalf("the agent read %d times", len(requests))
		}
	})

	t.Run("answers an admit read on its own lane, reading nothing", func(t *testing.T) {
		h := newHarness(t)
		want := resultOf(admitAnswers, 0, "0")
		h.agent.result = func([]string) string { return want }
		req := inLane(admit, "ws-1", "ont-1")
		req.ReadsJson, req.VisibilityJson, req.MappingsToml = admitReads, `{"sources":[],"documents":"all","sets":[],"enrichment":false,"withheld":[]}`, "[[mappings]]\n"
		resp, err := h.reader.Read(ctx, req)
		if err != nil || resp.GetResultJson() != want {
			t.Fatalf("response = %s, %v", resp.GetResultJson(), err)
		}
		requests, _ := h.agent.calls()
		if requests[0].Visibility == nil || requests[0].Budget.HelixRequests != 1 {
			t.Fatalf("request = %+v", requests[0])
		}
		// An agent that says it read Helix for an admit is not believed.
		h.agent.result = func([]string) string { return resultOf(admitAnswers, 1, "1") }
		if _, err := h.reader.Read(ctx, req); status.Code(err) != codes.Internal {
			t.Fatalf("an admit that sent a Helix request: %v", err)
		}
		// Neither is a measures or an impact read sent on that lane.
		for _, reads := range []string{`[{"measures":{}}]`, `[{"impact":{"change":{"unset":[{"entity":{"type":"A","id":"a"},"prop":"p"}]},"watch":"constraints"}}]`} {
			req.ReadsJson = reads
			if _, err := h.reader.Read(ctx, req); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("%s on the admit lane: %v", reads, err)
			}
		}
	})
}
