package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// planDays are the days the plans are asked on, a run's reads being of one
// day: a base run just after the Stripe rows end (2026-03-29), and the next
// run a week on, over a load that holds the next month's invoices.
var planDays = []string{"2026-04-03", "2026-04-10"}

// measures asks the engine for the catalogue of each mock version.
func measures(engine string) ([]byte, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(root, "mock", "fixtures", "agent-bundle-contracts.json"))
	if err != nil {
		return nil, err
	}
	var bundle struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return nil, fmt.Errorf("the contracts bundle: %w", err)
	}
	// The engine refuses a rule nothing reads, which the mock's ontology holds
	// (contract_invoices): plan the version without it.
	ontology := dropTable(bundle.OntologyTOML, "rules.contract_invoices")
	// A plan reads no graph, but a read checks its load's marker first: a Helix
	// that holds one marker, of the version, answers it.
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"m": []any{map[string]any{
			"ontology_version": "draft", "node_labels": []string{}, "edge_labels": []string{}, "deleting": false, "indexes": nil,
		}}})
	}))
	defer helix.Close()
	client, stop, err := startEngine(engine)
	if err != nil {
		return nil, err
	}
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := client.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("the engine's info: %w", err)
	}
	reads, err := ontologyagent.NewReads(ontologyagent.MeasuresRead{})
	if err != nil {
		return nil, err
	}
	days := map[string]json.RawMessage{}
	for _, day := range planDays {
		request, err := json.Marshal(ontologyagent.ReadRequest{
			RequestID: "mock-" + day, Database: "mock", Load: "load_mock",
			OntologyTOML: ontology, OntologyVersion: "draft", MappingsTOML: bundle.MappingsTOML,
			Helix:   ontologyagent.HelixTarget{URL: helix.URL, Token: "none", MaxRequestBytes: 1 << 20, TimeoutSecs: 5},
			AskedAt: day,
			Budget:  ontologyagent.ReadBudget{Rounds: 64, Facts: 200000, PerList: 10000, Instances: 2000000, ScanEntities: 20000, WallMS: 60000},
			Reads:   reads,
		})
		if err != nil {
			return nil, err
		}
		result, err := client.Read(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("measures of %s: %w", day, err)
		}
		var parsed struct {
			Results []struct {
				OK    json.RawMessage `json:"ok"`
				Error json.RawMessage `json:"error"`
			} `json:"results"`
		}
		if err := json.Unmarshal(result, &parsed); err != nil || len(parsed.Results) != 1 {
			return nil, fmt.Errorf("measures of %s: the result does not read: %s", day, result)
		}
		if len(parsed.Results[0].OK) == 0 {
			return nil, fmt.Errorf("measures of %s: refused: %s", day, parsed.Results[0].Error)
		}
		plan := map[string]json.RawMessage{}
		if err := json.Unmarshal(parsed.Results[0].OK, &plan); err != nil {
			return nil, err
		}
		delete(plan, "kind")
		if days[day], err = json.Marshal(plan); err != nil {
			return nil, err
		}
	}
	sum := sha256.Sum256([]byte(bundle.OntologyTOML + "\x00" + bundle.MappingsTOML))
	out, err := json.Marshal(map[string]any{
		"about":         "The engine's plan of what the mock's contracts bundle can be measured by on each day (go run ./cmd/findings-fixtures measures): the answer of a `measures` read, less its kind. The mock serves it for that read of any version holding the bundle (bundle_sha256: its ontology_toml, a NUL and its mappings_toml), and the findings goldens are built over it.",
		"contract":      info.GetContractVersion(),
		"bundle_sha256": hex.EncodeToString(sum[:]),
		"days":          days,
	})
	if err != nil {
		return nil, err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, out, "", " "); err != nil {
		return nil, err
	}
	pretty.WriteByte('\n')
	return pretty.Bytes(), nil
}

// startEngine runs the ontology agent on a free loopback port and dials it.
func startEngine(engine string) (*ontologyagent.Client, func(), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		return nil, nil, err
	}
	files, err := os.MkdirTemp("", "findings-fixtures-")
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(engine, "serve", "--files-root", files, "--addr", addr)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		os.RemoveAll(files)
		return nil, nil, fmt.Errorf("start %s: %w", engine, err)
	}
	client, err := ontologyagent.Dial(addr)
	if err != nil {
		_ = cmd.Process.Kill()
		os.RemoveAll(files)
		return nil, nil, err
	}
	return client, func() {
		_ = client.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		os.RemoveAll(files)
	}, nil
}

// dropTable removes a table of a TOML document: its header and the lines up to
// the next table.
func dropTable(doc, name string) string {
	var out []string
	skip := false
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "[") {
			skip = line == "["+name+"]"
		}
		if !skip {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
