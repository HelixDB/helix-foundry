// Package founderrouting is the founder-routing eval: Founder's first tool
// choice on a person's new message. Each case is one model call, the first
// step of the turn, sent exactly as foundry-agent-worker sends it
// (agent.EvalFirstRequest: the system prompt of the asker's reach, the tools
// their session lists as Founder's tool server shows them, and the message
// with its page context). The grade reads that step's first tool call, or
// none.
//
// The tools are a hosted stamp's (API sources and public dashboard links on,
// no local helpers), listed for the asker as a session of that role would
// list them. The host's own helix_list_projects and helix_list_databases
// come from hosted Helix, outside this module: they stand in here with short
// descriptions of their own.
package founderrouting

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/integration"
)

//go:embed *.go testdata
var own embed.FS

// sources are what the harness hash covers: this package's files, and
// agent's eval hooks under agent/ (agent.EvalHooks), which assemble what
// Request sends.
var sources = func() fs.FS {
	all := fstest.MapFS{}
	for prefix, from := range map[string]fs.FS{"": own, "agent/": agent.EvalHooks} {
		err := fs.WalkDir(from, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := fs.ReadFile(from, path)
			all[prefix+path] = &fstest.MapFile{Data: raw}
			return err
		})
		if err != nil {
			panic(err) // embedded files: they read
		}
	}
	return all
}()

//go:embed testdata/cases.json
var cases []byte

// Eval is founder-routing.
var Eval = evals.Define(evals.Spec[In, Gold, Out]{
	Name: "founder-routing",
	Description: "Founder's first tool choice on a person's new message, under the production system prompt and tool list " +
		"for the asker's role (owner, admin, member or restricted member).",
	Target: evals.TargetSystemPrompt,
	Role:   evals.RoleFounder,
	Metrics: []evals.Metric{
		{ID: "pass", Label: "Pass", Kind: evals.Binary, Better: evals.Higher},
		{ID: "first_tool_ok", Label: "First tool allowed", Kind: evals.Binary, Better: evals.Higher},
		{ID: "no_forbidden", Label: "No forbidden call", Kind: evals.Binary, Better: evals.Higher},
		{ID: "no_markup_text", Label: "No markup", Kind: evals.Binary, Better: evals.Higher},
	},
	Cases:   cases,
	Sources: sources,
	Run:     run,
	Grade:   grade,
})

// WorkspaceID is the workspace every case's turn is in: a made-up id of the
// form hosted ids take, since an id that looks fake draws the model's
// comment.
const WorkspaceID = "01JF7Q3M8K2V9X4RTB6NC5HWDZ"

// TimeZone is the browser's zone a case's page carries unless it names its
// own: the site adds the browser's zone to every message (sendAgentMessage),
// so Founder always sees one. A zone Go can't read is dropped, as the WFE
// drops it.
const TimeZone = "Europe/London"

// siteURL is where helix_foundry_connect's links point.
const siteURL = "https://foundry.helix-db.com"

// Asker is who sends the message: a closed set.
type Asker string

const (
	Owner Asker = "owner"
	Admin Asker = "admin"
	// Member manages nothing: they prepare only dashboards and agents.
	Member Asker = "member"
	// Grantee is a restricted member, who reads through source grants only.
	Grantee Asker = "grantee"
)

// UnmarshalJSON refuses an asker outside the set.
func (a *Asker) UnmarshalJSON(raw []byte) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	switch Asker(s) {
	case Owner, Admin, Member, Grantee:
		*a = Asker(s)
		return nil
	}
	return fmt.Errorf("asker %q: owner, admin, member or grantee", s)
}

// Page is the page the message was sent from, as Founder is shown it.
type Page struct {
	OntologyID    string `json:"ontology_id,omitempty"`
	OntologyName  string `json:"ontology_name,omitempty"`
	LoadID        string `json:"load_id,omitempty"`
	DashboardID   string `json:"dashboard_id,omitempty"`
	DashboardName string `json:"dashboard_name,omitempty"`
	// CreatingAutomation: the new agent's page.
	CreatingAutomation bool `json:"creating_workflow,omitempty"`
	// TimeZone is the browser's; empty is the default, TimeZone.
	TimeZone string `json:"time_zone,omitempty"`
}

// In is a case's input: the person's message, who sent it, and the page.
type In struct {
	Message string `json:"message"`
	Asker   Asker  `json:"asker"`
	Page    *Page  `json:"page,omitempty"`
}

// UnmarshalJSON reads an input strictly and refuses a blank message or no
// asker.
func (in *In) UnmarshalJSON(raw []byte) error {
	type plain In
	var p plain
	if err := strictly(raw, &p); err != nil {
		return err
	}
	switch {
	case strings.TrimSpace(p.Message) == "":
		return errors.New("no message")
	case p.Asker == "":
		return errors.New("no asker")
	}
	*in = In(p)
	return nil
}

// Choice is one first step: a tool, or with Tool empty none (a reply in
// words). Operation narrows helix_foundry_prepare_operation to one
// operation. In a cases file it is "none", a tool's name, or
// "helix_foundry_prepare_operation:<operation>".
type Choice struct {
	Tool, Operation string
}

// prepareTool is the tool whose calls a Choice may narrow by operation.
const prepareTool = "helix_foundry_prepare_operation"

var (
	toolName  = regexp.MustCompile(`^helix_[a-z_]+$`)
	operation = regexp.MustCompile(`^[a-z_]+$`)
)

// UnmarshalJSON reads a choice and refuses a malformed one.
func (c *Choice) UnmarshalJSON(raw []byte) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if s == "none" {
		*c = Choice{}
		return nil
	}
	tool, op, narrowed := strings.Cut(s, ":")
	switch {
	case !toolName.MatchString(tool):
		return fmt.Errorf("choice %q: none, a tool's name, or %s:<operation>", s, prepareTool)
	case narrowed && (tool != prepareTool || !operation.MatchString(op)):
		return fmt.Errorf("choice %q: only %s takes an operation", s, prepareTool)
	}
	*c = Choice{Tool: tool, Operation: op}
	return nil
}

// String is the choice as a cases file writes it.
func (c Choice) String() string {
	switch {
	case c.Tool == "":
		return "none"
	case c.Operation != "":
		return c.Tool + ":" + c.Operation
	}
	return c.Tool
}

// Gold is what a case allows: the first steps that are right (at least
// one), and calls that are wrong anywhere in the step (never none).
type Gold struct {
	Allowed   []Choice `json:"allowed"`
	Forbidden []Choice `json:"forbidden,omitempty"`
}

// UnmarshalJSON reads a gold strictly and refuses one that allows nothing
// or forbids replying in words.
func (g *Gold) UnmarshalJSON(raw []byte) error {
	type plain Gold
	var p plain
	if err := strictly(raw, &p); err != nil {
		return err
	}
	if len(p.Allowed) == 0 {
		return errors.New("gold allows nothing")
	}
	for _, c := range p.Forbidden {
		if c.Tool == "" {
			return errors.New("gold forbids none: leave it out of allowed instead")
		}
	}
	*g = Gold(p)
	return nil
}

// Call is one tool call of the step.
type Call struct {
	Name string `json:"name"`
	// Operation is a prepare's operation, as its input names it.
	Operation string `json:"operation,omitempty"`
	// JSON: its input is JSON. Production runs no call whose input isn't.
	JSON bool `json:"json"`
}

// Out is what the step did: the text it wrote before its first call (all of
// it with none), its calls in order, why it stopped, and the tools it was
// offered.
type Out struct {
	Text    string         `json:"text"`
	Calls   []Call         `json:"calls"`
	Stop    llm.StopReason `json:"stop"`
	Offered []string       `json:"offered"`
}

// run makes the turn's first call and reads it.
func run(ctx context.Context, b llm.Binding, in In) (Out, error) {
	req, err := Request(ctx, in, b.MaxOutput)
	if err != nil {
		return Out{}, err
	}
	a, err := evals.Collect(ctx, b.Model, req)
	if err != nil {
		return Out{}, err
	}
	out := read(a)
	for _, t := range req.Tools {
		out.Offered = append(out.Offered, t.Name)
	}
	return out, nil
}

// Request is the turn's first call for in, as the worker builds it; a
// maxOutput of 0 is a call with no effort picked (llm.EffortDefault).
// Production's room is the binding's MaxOutput, less only when the turn's
// budget can't pay for it, which a first call's never is.
func Request(ctx context.Context, in In, maxOutput int) (llm.Request, error) {
	if maxOutput <= 0 {
		maxOutput = llm.EffortDefault.MaxOutput()
	}
	reach := agent.ReachWorkspace
	if in.Asker == Grantee {
		reach = agent.ReachGrants
	}
	// The site sends the browser's zone with every message, so a case
	// without a page has the zone's page, and one without a zone the
	// default's.
	page := &agent.EvalPage{TimeZone: TimeZone}
	if p := in.Page; p != nil {
		page = &agent.EvalPage{OntologyID: p.OntologyID, OntologyName: p.OntologyName, LoadID: p.LoadID, DashboardID: p.DashboardID,
			DashboardName: p.DashboardName, CreatingAutomation: p.CreatingAutomation, TimeZone: cmp.Or(p.TimeZone, TimeZone)}
	}
	return agent.EvalFirstRequest(session(ctx, in.Asker), reach, WorkspaceID, page, in.Message, maxOutput)
}

// session is a hosted stamp's session for asker, as it lists Founder's
// tools: owners and admins may do anything Foundry's tools ask of them; a
// member reads the workspace and queries its databases; a restricted member
// reads the workspace and the data their grants share.
func session(ctx context.Context, asker Asker) integration.Session {
	service := (&integration.Service{FoundryURL: siteURL, Events: true, PublicDashboards: true}).ForAgent()
	may := func(integration.Permission) bool { return true }
	switch asker {
	case Member:
		may = func(p integration.Permission) bool {
			return p == integration.PermissionWorkspaceRead || p == integration.PermissionDatabaseQueryRead
		}
	case Grantee:
		may = func(p integration.Permission) bool { return p == integration.PermissionWorkspaceRead }
	}
	identity := &integration.Identity{User: true, HasPermission: may, FoundryGrants: asker == Grantee}
	return integration.Session{Ctx: ctx, Service: service, Identity: identity, HostTools: func(server *mcp.Server) {
		integration.AddReadTool(service, server, identity, "helix_list_projects", "List projects", "List the projects of a Helix workspace.",
			func(context.Context, *integration.Identity, *integration.Call, struct {
				WorkspaceID string `json:"workspace_id"`
			}) (map[string]any, int, error) {
				return nil, 0, errNotCalled
			})
		integration.AddReadTool(service, server, identity, "helix_list_databases", "List databases", "List the databases of a Helix project.",
			func(context.Context, *integration.Identity, *integration.Call, struct {
				ProjectID string `json:"project_id"`
			}) (map[string]any, int, error) {
				return nil, 0, errNotCalled
			})
	}}
}

// errNotCalled answers a tool the eval only lists.
var errNotCalled = errors.New("founder-routing lists its tools and never calls them")

// read is what the step did, from its answer: production's reading of it
// (a call whose input isn't JSON doesn't run), kept for the grade to judge.
func read(a evals.Answer) Out {
	out := Out{Stop: a.Stop, Calls: []Call{}}
	var text strings.Builder
	for _, b := range a.Blocks {
		switch b := b.(type) {
		case llm.Text:
			if len(out.Calls) == 0 {
				text.WriteString(b.Text)
			}
		case llm.ToolUse:
			c := Call{Name: b.Name, JSON: json.Valid(b.Input)}
			if c.JSON && b.Name == prepareTool {
				var in struct {
					Operation string `json:"operation"`
				}
				_ = json.Unmarshal(b.Input, &in) // a payload of another shape names no operation
				c.Operation = in.Operation
			}
			out.Calls = append(out.Calls, c)
		}
	}
	out.Text = text.String()
	return out
}

// strictly decodes raw into v with no unknown fields.
func strictly(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}
