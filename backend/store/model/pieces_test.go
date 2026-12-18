package model

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestTakesPieces(t *testing.T) {
	for kind, want := range map[string]bool{
		ConnectorKindEvents: true, ConnectorKindClay: true,
		"sharepoint_server": false, "stripe": false, "": false, "Events": false,
	} {
		if got := TakesPieces(kind); got != want {
			t.Errorf("TakesPieces(%q) = %v, want %v", kind, got, want)
		}
	}
	quoted := make([]string, len(pieceKinds))
	for i, kind := range pieceKinds {
		quoted[i] = "'" + kind + "'"
	}
	if got := strings.Join(quoted, ", "); got != PieceKindsSQL {
		t.Errorf("PieceKindsSQL is %s; pieceKinds say %s", PieceKindsSQL, got)
	}
	kinds := PieceKinds()
	kinds[0] = "changed"
	if pieceKinds[0] != ConnectorKindEvents {
		t.Error("PieceKinds hands out pieceKinds itself")
	}
}

// eventsOnly marks a test of the events kind that is the API source's alone,
// on its line or the line above: a Clay source, also an event source, is
// left out there on purpose.
const eventsOnly = "events-only"

// sqlEventsKind is SQL that tests a kind column (kind, connector_kind,
// c.kind…) against 'events': kind = 'events', kind <> 'events', kind !=
// 'events', or kind IN (..., 'events', ...).
var sqlEventsKind = regexp.MustCompile(`(?i)kind\s*(=|<>|!=)\s*'events'|kind\s+in\s*\([^)]*'events'`)

// TestEventSourceKindsTestedThroughTakesPieces fails when code outside this
// file tests a connector's kind against the API source's alone, so that a
// new place an event source's kind decides can't leave Clay sources out by
// accident: every such test goes through TakesPieces (or PieceKindsSQL in
// SQL), or is marked events-only. It reads every non-test Go file of the
// module but the generated code, and refuses:
//
//   - any use of ConnectorKindEvents (a comparison, an argument, a map key, a
//     value) but a switch case whose switch also has ConnectorKindClay's;
//   - "events" compared (== or !=) with an expression naming a kind, or with
//     a Name() call (a Kind's name);
//   - "events" as an argument of a call, an index, or a composite literal's
//     key, where the call, the indexed expression, or the literal (its type,
//     or the name it is assigned to) names a kind;
//   - a switch case naming "events" on a kind in a switch without a case
//     naming "clay";
//   - a type switch with a case for ConnectorConfig_Events and none for
//     ConnectorConfig_Clay;
//   - SQL that tests a kind column against 'events';
//   - an event source's config read with GetEvents() of GetConfig(), or of an
//     expression naming a config (cfg, config), which a Clay source's config
//     doesn't answer (integration.EventSourceConfigOf reads both).
func TestEventSourceKindsTestedThroughTakesPieces(t *testing.T) {
	root := moduleRoot(t)
	var problems []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			if rel == filepath.Join("pb", "gen") || strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			rel == filepath.Join("store", "model", "foundry_event_sources.go") {
			return nil
		}
		problems = append(problems, eventsKindTests(t, root, rel)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// moduleRoot is the backend module's directory: the nearest go.mod above.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test")
		}
		dir = parent
	}
}

// eventsKindTests are the events-alone kind tests of the file at rel, each
// as "file:line: what".
func eventsKindTests(t *testing.T, root, rel string) []string {
	t.Helper()
	fset := token.NewFileSet()
	src, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	marked := map[int]bool{}
	for _, group := range file.Comments {
		for _, c := range group.List {
			if strings.Contains(c.Text, eventsOnly) {
				line := fset.Position(c.Slash).Line
				marked[line], marked[line+1] = true, true
			}
		}
	}
	text := func(n ast.Node) string {
		return string(src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
	}
	var out []string
	report := func(n ast.Node, what string) {
		line := fset.Position(n.Pos()).Line
		if !marked[line] {
			out = append(out, rel+":"+strconv.Itoa(line)+": "+what+": use model.TakesPieces, or mark it "+eventsOnly)
		}
	}
	namesKind := func(n ast.Node) bool { return n != nil && strings.Contains(strings.ToLower(text(n)), "kind") }
	isLit := func(e ast.Expr, lit string) bool {
		b, ok := e.(*ast.BasicLit)
		return ok && b.Kind == token.STRING && b.Value == strconv.Quote(lit)
	}
	var isName func(e ast.Expr, name string) bool
	isName = func(e ast.Expr, name string) bool {
		switch e := e.(type) {
		case *ast.Ident:
			return e.Name == name
		case *ast.SelectorExpr:
			return e.Sel.Name == name
		case *ast.StarExpr:
			return isName(e.X, name)
		}
		return false
	}
	// A Name() call: a connector Kind's name.
	isNameCall := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		return ok && len(call.Args) == 0 && isName(call.Fun, "Name")
	}
	// allowed are the ConnectorKindEvents idents of a switch's cases where
	// the switch also has ConnectorKindClay's; kindKeyed the composite
	// literals assigned to a name that names a kind.
	allowed := map[*ast.Ident]bool{}
	kindKeyed := map[*ast.CompositeLit]bool{}
	assigned := func(names []ast.Expr, values []ast.Expr) {
		for _, name := range names {
			if !namesKind(name) {
				continue
			}
			for _, v := range values {
				if lit, ok := v.(*ast.CompositeLit); ok {
					kindKeyed[lit] = true
				}
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SwitchStmt:
			clay := false
			for _, stmt := range n.Body.List {
				for _, e := range stmt.(*ast.CaseClause).List {
					clay = clay || isName(e, "ConnectorKindClay") || isLit(e, "clay") && namesKind(n.Tag)
				}
			}
			if clay {
				for _, stmt := range n.Body.List {
					for _, e := range stmt.(*ast.CaseClause).List {
						ast.Inspect(e, func(m ast.Node) bool {
							if id, ok := m.(*ast.Ident); ok {
								allowed[id] = true
							}
							return true
						})
					}
				}
			}
		case *ast.AssignStmt:
			assigned(n.Lhs, n.Rhs)
		case *ast.ValueSpec:
			names := make([]ast.Expr, len(n.Names))
			for i, name := range n.Names {
				names[i] = name
			}
			assigned(names, n.Values)
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if n.Name == "ConnectorKindEvents" && !allowed[n] {
				report(n, "names the API source's kind alone")
			}
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				for _, pair := range [][2]ast.Expr{{n.X, n.Y}, {n.Y, n.X}} {
					if isLit(pair[0], "events") && (namesKind(pair[1]) || isNameCall(pair[1])) {
						report(n, "compares a kind with the API source's alone")
					}
				}
			}
		case *ast.CallExpr:
			for _, arg := range n.Args {
				if isLit(arg, "events") && namesKind(n) {
					report(arg, "passes the API source's kind alone")
				}
			}
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "GetEvents" {
				inner, ok := sel.X.(*ast.CallExpr)
				lower := strings.ToLower(text(sel.X))
				if ok && isName(inner.Fun, "GetConfig") || strings.Contains(lower, "config") || strings.Contains(lower, "cfg") {
					report(n, "reads an event source's config as an API source's alone (integration.EventSourceConfigOf reads both)")
				}
			}
		case *ast.IndexExpr:
			if isLit(n.Index, "events") && namesKind(n.X) {
				report(n, "looks up the API source's kind alone")
			}
		case *ast.CompositeLit:
			if namesKind(n.Type) || kindKeyed[n] {
				for _, elt := range n.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok && isLit(kv.Key, "events") {
						report(kv, "keys a value by the API source's kind alone")
					}
				}
			}
		case *ast.SwitchStmt:
			var events ast.Node
			clay := false
			for _, stmt := range n.Body.List {
				for _, e := range stmt.(*ast.CaseClause).List {
					if isLit(e, "events") && namesKind(n.Tag) {
						events = e
					}
					clay = clay || isName(e, "ConnectorKindClay") || isLit(e, "clay") && namesKind(n.Tag)
				}
			}
			if events != nil && !clay {
				report(events, "a switch on kind has the API source's case and no Clay source's")
			}
		case *ast.TypeSwitchStmt:
			var events ast.Node
			clay := false
			for _, stmt := range n.Body.List {
				for _, e := range stmt.(*ast.CaseClause).List {
					if isName(e, "ConnectorConfig_Events") {
						events = e
					}
					clay = clay || isName(e, "ConnectorConfig_Clay")
				}
			}
			if events != nil && !clay {
				report(events, "a type switch on a connector's config has the API source's case and no Clay source's")
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING && sqlEventsKind.MatchString(n.Value) {
				report(n, "SQL tests a kind against 'events' alone")
			}
		}
		return true
	})
	return out
}

// The guard finds each events-alone test it names, and none it is told is
// events-only or that goes through TakesPieces.
func TestEventsKindTestsFindsEach(t *testing.T) {
	dir := t.TempDir()
	src := `package x

func f(c *Connector, kind string, cfg Config, k Kind) {
	_ = c.Kind == model.ConnectorKindEvents
	_ = kind != "events"
	_ = c.TableName == "events"
	// events-only: create_event_source makes API sources.
	_ = c.Kind == model.ConnectorKindEvents
	_ = model.TakesPieces(c.Kind)
	switch kind {
	case model.ConnectorKindEvents:
	}
	switch kind {
	case model.ConnectorKindEvents, model.ConnectorKindClay:
	}
	_ = "SELECT id FROM connectors WHERE kind='events'"
	_ = "SELECT id FROM connectors WHERE kind IN (" + model.PieceKindsSQL + ")"
	_ = c.GetConfig().GetEvents()
	_ = response.GetEvents()
	db.QueryRow("SELECT id FROM connectors WHERE kind=?", model.ConnectorKindEvents)
	_ = limits[model.ConnectorKindEvents]
	_ = slices.Contains(kinds, "events")
	_ = strings.EqualFold(kind, "events")
	_ = "SELECT id FROM connectors WHERE kind <> 'events'"
	_ = "SELECT id FROM connectors WHERE kind != 'events'"
	_ = "SELECT id FROM connectors WHERE kind IN ('sharepoint_server', 'events')"
	_ = "SELECT id FROM t WHERE connector_kind='events'"
	_ = k.Name() == "events"
	_ = cfg.GetEvents()
	switch c.GetConfig().GetKind().(type) {
	case *foundryv1.ConnectorConfig_Events:
	}
	switch c.GetConfig().GetKind().(type) {
	case *foundryv1.ConnectorConfig_Events, *foundryv1.ConnectorConfig_Clay:
	}
	_ = byKind["events"]
	kinds := map[string]bool{"events": true}
	_ = map[string]int{"events": 1}
	w.Upsert("events", row)
	_ = url.Values{"events": types}
	switch kind {
	case "events":
	case "clay":
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got := eventsKindTests(t, dir, "x.go")
	var lines []string
	for _, p := range got {
		lines = append(lines, strings.SplitN(p, ":", 3)[1])
	}
	want := []string{"4", "5", "11", "16", "18", "20", "21", "22", "23", "24", "25", "26", "27", "28", "29", "31", "36", "37"}
	if strings.Join(lines, ",") != strings.Join(want, ",") {
		t.Errorf("found lines %v, want %v:\n%s", lines, want, strings.Join(got, "\n"))
	}
}
