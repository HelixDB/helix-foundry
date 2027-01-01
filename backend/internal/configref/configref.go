// Package configref writes a settings struct as a YAML reference: every
// field under its koanf key, with its Go doc comment and its value. The
// config package and the standalone binary each keep a reference.yaml that
// a test of theirs writes with it and holds to the code.
package configref

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Docs are struct fields' doc comments, by the struct's package path, its
// name and the field's name.
type Docs map[string]map[string]map[string]string

// FieldDocs reads the doc comment of every struct field declared in the
// non-test Go files of dirs, which maps a package's import path to its
// directory.
func FieldDocs(dirs map[string]string) (Docs, error) {
	docs := Docs{}
	for pkg, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		docs[pkg] = map[string]map[string]string{}
		fset := token.NewFileSet()
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.ParseComments)
			if err != nil {
				return nil, err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				spec, ok := n.(*ast.TypeSpec)
				if !ok {
					return true
				}
				st, ok := spec.Type.(*ast.StructType)
				if !ok {
					return true
				}
				fields := map[string]string{}
				for _, f := range st.Fields.List {
					for _, name := range f.Names {
						fields[name.Name] = strings.TrimSpace(f.Doc.Text())
					}
				}
				docs[pkg][spec.Name.Name] = fields
				return true
			})
		}
	}
	return docs, nil
}

// Write is header followed by v, a struct, as YAML: each exported field
// under its koanf key and its doc comment, a nested block for a struct and
// its value otherwise. An exported field with no koanf key is an error, so a
// setting added without one can't be left out unnoticed; `koanf:"-"` leaves
// one out on purpose.
func Write(header string, v any, docs Docs) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(header)
	if err := writeStruct(&b, reflect.ValueOf(v), docs, 0); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func writeStruct(b *bytes.Buffer, v reflect.Value, docs Docs, depth int) error {
	indent := strings.Repeat("  ", depth)
	t := v.Type()
	first := true
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		key, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
		if key == "-" {
			continue
		}
		if key == "" {
			return fmt.Errorf("%s.%s has no koanf key: give it one, or `koanf:\"-\"` to leave it out of the reference", t, f.Name)
		}
		if !first && depth <= 1 {
			b.WriteString("\n")
		}
		first = false
		for line := range strings.SplitSeq(docs[t.PkgPath()][t.Name()][f.Name], "\n") {
			if line = strings.TrimSpace(line); line != "" {
				fmt.Fprintf(b, "%s# %s\n", indent, line)
			}
		}
		fv := v.Field(i)
		if fv.Kind() == reflect.Pointer {
			// A setting behind a pointer is shown as its zero value.
			if fv.IsNil() {
				fv = reflect.Zero(fv.Type().Elem())
			} else {
				fv = fv.Elem()
			}
		}
		switch {
		case fv.Kind() == reflect.Struct && fv.Type() != reflect.TypeFor[time.Time]():
			fmt.Fprintf(b, "%s%s:\n", indent, key)
			if err := writeStruct(b, fv, docs, depth+1); err != nil {
				return err
			}
		case fv.Kind() == reflect.Slice && fv.Type().Elem().Kind() == reflect.Struct:
			if fv.Len() == 0 {
				fmt.Fprintf(b, "%s%s: []\n", indent, key)
				continue
			}
			fmt.Fprintf(b, "%s%s:\n", indent, key)
			for j := range fv.Len() {
				var item bytes.Buffer
				if err := writeStruct(&item, fv.Index(j), docs, depth+2); err != nil {
					return err
				}
				// The item's first line carries the list dash.
				lines := strings.SplitN(item.String(), "\n", 2)
				fmt.Fprintf(b, "%s  - %s\n", indent, strings.TrimPrefix(lines[0], indent+"    "))
				if len(lines) > 1 {
					b.WriteString(lines[1])
				}
			}
		case fv.Kind() == reflect.Map:
			if fv.Len() != 0 {
				return fmt.Errorf("%s.%s: a default map with entries is not written", t, f.Name)
			}
			fmt.Fprintf(b, "%s%s: {}\n", indent, key)
		default:
			s, err := scalar(fv)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", t, f.Name, err)
			}
			fmt.Fprintf(b, "%s%s: %s\n", indent, key, s)
		}
	}
	return nil
}

// scalar is v as a YAML value on one line.
func scalar(v reflect.Value) (string, error) {
	if d, ok := reflect.TypeAssert[time.Duration](v); ok {
		return d.String(), nil
	}
	if at, ok := reflect.TypeAssert[time.Time](v); ok {
		if at.IsZero() {
			return "null", nil
		}
		return at.UTC().Format(time.RFC3339Nano), nil
	}
	switch v.Kind() {
	case reflect.String:
		return strconv.Quote(v.String()), nil
	case reflect.Bool:
		return strconv.FormatBool(v.Bool()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'f', -1, 64), nil
	case reflect.Slice:
		items := make([]string, v.Len())
		for i := range items {
			s, err := scalar(v.Index(i))
			if err != nil {
				return "", err
			}
			items[i] = s
		}
		return "[" + strings.Join(items, ", ") + "]", nil
	}
	return "", fmt.Errorf("a %s is not written", v.Kind())
}
