package config

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"

	"github.com/helixdb/helix-foundry/backend/internal/configref"
)

var updateReference = flag.Bool("update", false, "rewrite reference.yaml from the config types and Defaults")

const referenceFile = "reference.yaml"

const referenceHeader = `# Every setting this module reads, at the key a deployment sets it under,
# with its default. A setting with no default is shown empty ("", 0, false,
# null, [] or {}): set it where the feature it belongs to is used.
#
# These are the settings every deployment has. A standalone or team install
# has more of its own (its database, its site, sign-in, mail, storage) and a
# few defaults that differ: cmd/foundry/reference.yaml lists all of its.
#
# This file is written from the config package's types and Defaults():
#
#   go test ./config -run TestReference -update
#
# TestReference fails while it differs, so it is never out of date. It is a
# reference, not a file to deploy: a deployment sets only what it changes.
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
	docs, err := configref.FieldDocs(map[string]string{reflect.TypeFor[Foundry]().PkgPath(): "."})
	if err != nil {
		t.Fatal(err)
	}
	want, err := configref.Write(referenceHeader, referenceDefaults(), docs)
	if err != nil {
		t.Fatal(err)
	}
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
