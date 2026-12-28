package config

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

var updateReference = flag.Bool("update", false, "rewrite reference.yaml from the config types and Defaults")

const referenceFile = "reference.yaml"

const referenceHeader = `# Every setting Helix Foundry's backend reads, at the key a deployment sets it
# under, with its default. A setting with no default is shown empty ("", 0,
# false, [] or {}): set it where the feature it belongs to is used.
#
# This file is written from the config package's types and Defaults():
#
#   go test ./config -run TestReference -update
#
# TestReference fails while it differs, so it is never out of date. It is a
# reference, not a file to deploy: a deployment sets only what it changes.
# The standalone install's own defaults, which differ for a few settings, are
# in cmd/foundry/foundry.yaml.
#
# A duration is written as Go writes one ("2m0s"). An environment variable
# overrides a key: HELIX_ and the key in capitals, its dots as two
# underscores (foundry.sync.lease is HELIX_FOUNDRY__SYNC__LEASE).
`

// referenceRoot is the settings as both hosts key them: the foundry block,
// the plans under billing.autumn.foundry, and the foundry-read client under
// backend.foundry_read.
type referenceRoot struct {
	Foundry Foundry `koanf:"foundry"`
	Billing struct {
		Autumn struct {
			Foundry Billing `koanf:"foundry"`
		} `koanf:"autumn"`
	} `koanf:"billing"`
	Backend struct {
		FoundryRead ReadClient `koanf:"foundry_read"`
	} `koanf:"backend"`
}

func referenceDefaults() referenceRoot {
	d := Defaults()
	var root referenceRoot
	root.Foundry = d.Foundry
	root.Billing.Autumn.Foundry = d.Billing
	root.Backend.FoundryRead = d.Read
	return root
}

// TestReference holds reference.yaml to the config types and their defaults:
// the file is what the generator writes, and loading it as a deployment
// loads its configuration gives the defaults back.
func TestReference(t *testing.T) {
	docs, err := fieldDocs(".")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.WriteString(referenceHeader)
	if err := writeStruct(&b, reflect.ValueOf(referenceDefaults()), docs, 0); err != nil {
		t.Fatal(err)
	}
	want := b.Bytes()
	if *updateReference {
		if err := os.WriteFile(referenceFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(referenceFile)
	if err != nil {
		t.Fatalf("read %s: %v (run `go test ./config -run TestReference -update`)", referenceFile, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the config types and Defaults(): run `go test ./config -run TestReference -update`", referenceFile)
	}

	k := koanf.New(".")
	if err := k.Load(file.Provider(referenceFile), yaml.Parser()); err != nil {
		t.Fatalf("%s is not YAML: %v", referenceFile, err)
	}
	var loaded referenceRoot
	if err := k.UnmarshalWithConf("", &loaded, koanf.UnmarshalConf{Tag: "koanf", DecoderConfig: &mapstructure.DecoderConfig{
		Result: &loaded, TagName: "koanf", WeaklyTypedInput: true, ErrorUnused: true,
		DecodeHook: mapstructure.ComposeDecodeHookFunc(mapstructure.StringToTimeDurationHookFunc(), mapstructure.StringToSliceHookFunc(",")),
	}}); err != nil {
		t.Fatalf("load %s: %v", referenceFile, err)
	}
	if want := referenceDefaults(); !reflect.DeepEqual(normal(loaded), normal(want)) {
		t.Fatalf("%s loads as other than the defaults", referenceFile)
	}
}

// normal renders a value with empty slices and maps as nil ones, so a
// default of none and a loaded "[]" compare equal.
func normal(v any) string {
	return strings.NewReplacer("[]string{}", "[]string(nil)", "map[string]config.AIExtra{}", "map[string]config.AIExtra(nil)").Replace(fmt.Sprintf("%#v", v))
}

// fieldDocs is each struct type's fields' doc comments in dir's non-test Go
// files, by type and field name.
func fieldDocs(dir string) (map[string]map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	docs := map[string]map[string]string{}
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
			docs[spec.Name.Name] = fields
			return true
		})
	}
	return docs, nil
}

// writeStruct writes v's settings as YAML at depth: each field with a koanf
// key, under its doc comment, a nested block for a struct and its value
// otherwise.
func writeStruct(b *bytes.Buffer, v reflect.Value, docs map[string]map[string]string, depth int) error {
	indent := strings.Repeat("  ", depth)
	t := v.Type()
	first := true
	for i := range t.NumField() {
		f := t.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
		if key == "" || key == "-" {
			continue
		}
		if !first && depth <= 1 {
			b.WriteString("\n")
		}
		first = false
		for _, line := range strings.Split(docs[t.Name()][f.Name], "\n") {
			if line = strings.TrimSpace(line); line != "" {
				fmt.Fprintf(b, "%s# %s\n", indent, line)
			}
		}
		fv := v.Field(i)
		switch {
		case fv.Kind() == reflect.Struct:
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
				body := strings.TrimPrefix(lines[0], indent+"    ")
				fmt.Fprintf(b, "%s  - %s\n", indent, body)
				if len(lines) > 1 {
					b.WriteString(lines[1])
				}
			}
		case fv.Kind() == reflect.Map:
			if fv.Len() != 0 {
				return fmt.Errorf("%s.%s: a default map with entries is not written", t.Name(), f.Name)
			}
			fmt.Fprintf(b, "%s%s: {}\n", indent, key)
		default:
			s, err := scalar(fv)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", t.Name(), f.Name, err)
			}
			fmt.Fprintf(b, "%s%s: %s\n", indent, key, s)
		}
	}
	return nil
}

// scalar is v as a YAML value on one line.
func scalar(v reflect.Value) (string, error) {
	if d, ok := v.Interface().(time.Duration); ok {
		return d.String(), nil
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
