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

// sqlEventsKind is SQL that picks the events kind alone: kind = 'events' or
// kind IN ('events', ...).
var sqlEventsKind = regexp.MustCompile(`(?i)\bkind\s*(=\s*'events'|in\s*\(\s*'events')`)

// TestEventSourceKindsTestedThroughTakesPieces fails when code outside this
// file tests a connector's kind against the API source's alone, so that a
// new place an event source's kind decides can't leave Clay sources out by
// accident: every such test goes through TakesPieces (or PieceKindsSQL in
// SQL), or is marked events-only. It reads every non-test Go file of the
// module but the generated code, and refuses:
//
//   - a comparison (== or !=) with ConnectorKindEvents, or of an expression
//     naming a kind with "events";
//   - a switch case naming ConnectorKindEvents (or "events", on a kind) in a
//     switch without a case naming ConnectorKindClay (or "clay");
//   - SQL that picks kind 'events' alone;
//   - an event source's config read with GetConfig().GetEvents(), which a
//     Clay source's config doesn't answer (integration.EventSourceConfigOf
//     reads both).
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
	// names reports whether e is the kind constant name, or the string lit
	// on a kind (other is what it is compared with, or the switch's tag).
	names := func(e ast.Expr, name, lit string, other ast.Expr) bool {
		switch e := e.(type) {
		case *ast.Ident:
			return e.Name == name
		case *ast.SelectorExpr:
			return e.Sel.Name == name
		case *ast.BasicLit:
			return other != nil && e.Value == strconv.Quote(lit) && strings.Contains(strings.ToLower(text(other)), "kind")
		}
		return false
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				if names(n.X, "ConnectorKindEvents", "events", n.Y) || names(n.Y, "ConnectorKindEvents", "events", n.X) {
					report(n, "compares a kind with the API source's alone")
				}
			}
		case *ast.SwitchStmt:
			var events ast.Node
			clay := false
			for _, stmt := range n.Body.List {
				for _, e := range stmt.(*ast.CaseClause).List {
					if names(e, "ConnectorKindEvents", "events", n.Tag) {
						events = e
					}
					clay = clay || names(e, "ConnectorKindClay", "clay", n.Tag)
				}
			}
			if events != nil && !clay {
				report(events, "a switch on kind has the API source's case and no Clay source's")
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING && sqlEventsKind.MatchString(n.Value) {
				report(n, "SQL picks kind 'events' alone")
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "GetEvents" {
				if inner, ok := sel.X.(*ast.CallExpr); ok {
					if get, ok := inner.Fun.(*ast.SelectorExpr); ok && get.Sel.Name == "GetConfig" {
						report(n, "reads an event source's config as an API source's alone (integration.EventSourceConfigOf reads both)")
					}
				}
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

func f(c *Connector, kind string, cfg Config) {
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
	if want := []string{"4", "5", "11", "16", "18"}; strings.Join(lines, ",") != strings.Join(want, ",") {
		t.Errorf("found lines %v, want %v:\n%s", lines, want, strings.Join(got, "\n"))
	}
}
