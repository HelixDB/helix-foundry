package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"testing"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"

	foundryconfig "github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/local"
	localmail "github.com/helixdb/helix-foundry/backend/host/local/mail"
	"github.com/helixdb/helix-foundry/backend/internal/configref"
)

var updateReference = flag.Bool("update", false, "rewrite reference.yaml from the install's Config and defaults")

const referenceFile = "reference.yaml"

const referenceHeader = `# Every setting a standalone or team install of Helix Foundry reads, at the
# key it is set under, with the install's default. A setting with no default
# is shown empty ("", 0, false, null, [] or {}): set it where the feature it
# belongs to is used.
#
# The foundry, billing and backend blocks are every deployment's (their
# reference, with the defaults of a deployment that isn't an install, is
# config/reference.yaml). db, aws, local and log are an install's own: its
# database, where its site is, sign-in for a team install, mail and storage.
#
# This file is written from the binary's Config type and its defaults():
#
#   go test ./cmd/foundry -run TestReference -update
#
# TestReference fails while it differs, so it is never out of date. It is a
# reference, not a file to deploy: foundry.yaml beside it is what the image
# ships, and an install sets only what it changes, in that file or in the
# environment.
#
# A duration is written as Go writes one ("2m0s"). An environment variable
# overrides a key: HELIX_ and the key in capitals, its dots as two
# underscores (local.site_origin is HELIX_LOCAL__SITE_ORIGIN). Secrets are
# better kept out of this file: local.secrets_dir, local.aws_secrets and
# local.azure_key_vault say where an install reads them from.
`

// TestReference holds reference.yaml to the install's Config and defaults():
// the file is what the generator writes, and loading it as the binary loads
// its configuration gives the defaults back.
func TestReference(t *testing.T) {
	docs, err := configref.FieldDocs(map[string]string{
		reflect.TypeFor[Config]().PkgPath():                ".",
		reflect.TypeFor[foundryconfig.Foundry]().PkgPath(): "../../config",
		reflect.TypeFor[local.S3]().PkgPath():              "../../host/local",
		reflect.TypeFor[localmail.Config]().PkgPath():      "../../host/local/mail",
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := configref.Write(referenceHeader, defaults(), docs)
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
		t.Fatalf("read %s: %v (run `go test ./cmd/foundry -run TestReference -update`)", referenceFile, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from Config and defaults(): run `go test ./cmd/foundry -run TestReference -update`", referenceFile)
	}

	k := koanf.New(".")
	if err := k.Load(file.Provider(referenceFile), yaml.Parser()); err != nil {
		t.Fatalf("%s is not YAML: %v", referenceFile, err)
	}
	var loaded Config
	if err := k.UnmarshalWithConf("", &loaded, koanf.UnmarshalConf{Tag: "koanf", DecoderConfig: &mapstructure.DecoderConfig{
		Result: &loaded, TagName: "koanf", WeaklyTypedInput: true, ErrorUnused: true,
		DecodeHook: mapstructure.ComposeDecodeHookFunc(mapstructure.StringToTimeDurationHookFunc(), mapstructure.StringToSliceHookFunc(",")),
	}}); err != nil {
		t.Fatalf("load %s: %v", referenceFile, err)
	}
	if got, want := sameEmpty(loaded), sameEmpty(defaults()); got != want {
		t.Fatalf("%s loads as other than the defaults", referenceFile)
	}
}

// emptyValue is a slice or map with nothing in it, as %#v writes one.
var emptyValue = regexp.MustCompile(`((?:\[\]|map\[)[\w.\[\]*]+)\{\}`)

// sameEmpty renders v with its empty slices and maps as nil ones, so a
// default of none and a loaded "[]" or "{}" compare equal.
func sameEmpty(v any) string {
	return emptyValue.ReplaceAllString(fmt.Sprintf("%#v", v), "$1(nil)")
}
