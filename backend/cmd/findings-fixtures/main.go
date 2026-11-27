// Command findings-fixtures writes the Foundry site's mock goldens that need
// the engine: the plan of what each mock version can be measured by.
//
//	go run ./cmd/findings-fixtures measures [--check] [--engine PATH]
//	go run ./cmd/findings-fixtures reads [--check]
//
// `measures` starts the ontology agent (its path from --engine, else
// $ONTOLOGY_AGENT_BIN, else ontology-agent on PATH), sends it a `measures`
// read for each version the mock serves (read with no store: the plan is of
// the version alone) and writes the answers to
// backend/findings/testdata/mock/measures.json. With --check it writes
// nothing and fails when the file is not what the engine says now, as CI does
// for every generated fixture. `reads` writes testdata/mock/reads.json, the
// reads of the mock's hunt and decision, from hunt.json.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "findings-fixtures:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: findings-fixtures measures|reads [--check]")
	}
	switch args[0] {
	case "measures":
		fs := flag.NewFlagSet("measures", flag.ContinueOnError)
		check := fs.Bool("check", false, "fail when the file is stale instead of writing it")
		engine := fs.String("engine", os.Getenv("ONTOLOGY_AGENT_BIN"), "the ontology agent binary")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *engine == "" {
			*engine = "ontology-agent"
		}
		out, err := measures(*engine)
		if err != nil {
			return err
		}
		return writeOrCheck(filepath.Join("backend", "findings", "testdata", "mock", "measures.json"), out, *check)
	case "reads":
		fs := flag.NewFlagSet("reads", flag.ContinueOnError)
		check := fs.Bool("check", false, "fail when the file is stale instead of writing it")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		out, err := reads()
		if err != nil {
			return err
		}
		return writeOrCheck(filepath.Join("backend", "findings", "testdata", "mock", "reads.json"), out, *check)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// repoRoot is the site's root: the directory above the backend module.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "backend", "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no backend/go.mod above %s", dir)
		}
		dir = parent
	}
}

// writeOrCheck writes data to path (below the root), or with check says
// whether the file already holds it.
func writeOrCheck(path string, data []byte, check bool) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	full := filepath.Join(root, path)
	if check {
		have, err := os.ReadFile(full)
		if err != nil || !bytes.Equal(have, data) {
			return fmt.Errorf("%s is stale: run `go run ./cmd/findings-fixtures measures` or `reads` in backend/", path)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, data, 0o644)
}
