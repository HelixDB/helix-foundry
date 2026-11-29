package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// enginePlans asks an ontology agent binary for the catalogue (`measures` read) of a version, as the findings worker
// does at the start of a run. The engine plans it "from its version alone, with no read of the graph" (agent-server
// read/measures.rs), so the answer is a function of the version's two TOMLs, the day asked and the syncs: asked here
// from what the stack's MySQL held, by the same agent build the stack ran, with the same typed builder the worker
// uses. A read checks the load's marker first, which a one-marker Helix stand-in answers. The stack serves this read
// to no REST client (ReadFoundryGraph leaves the version's mappings out of the request, and `measures` refuses a
// request without them), so the recorder cannot ask it there.
//
// The engine starts at the first plan asked; stop ends it (and does nothing when none was asked).
func enginePlans(engine string) (plan score.PlanReader, stop func()) {
	var client *ontologyagent.Client
	var helixURL string
	var stopEngine func()
	start := func() error {
		var err error
		client, helixURL, stopEngine, err = startEngine(engine)
		return err
	}
	plan = func(v score.PlanVersion, asked string, syncs map[string]string) (json.RawMessage, error) {
		if client == nil {
			if err := start(); err != nil {
				return nil, err
			}
		}
		reads, err := ontologyagent.NewReads(ontologyagent.MeasuresRead{Syncs: syncs})
		if err != nil {
			return nil, err
		}
		request, err := engineRequest(v, helixURL, asked, reads)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		result, err := client.Read(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("the catalogue of %s: %w", asked, err)
		}
		var parsed struct {
			Results []struct {
				OK    json.RawMessage `json:"ok"`
				Error json.RawMessage `json:"error"`
			} `json:"results"`
		}
		if err := json.Unmarshal(result, &parsed); err != nil || len(parsed.Results) != 1 {
			return nil, fmt.Errorf("the catalogue's result does not read: %s", result)
		}
		if len(parsed.Results[0].OK) == 0 {
			return nil, fmt.Errorf("the engine refused the catalogue: %s", parsed.Results[0].Error)
		}
		return parsed.Results[0].OK, nil
	}
	return plan, func() {
		if stopEngine != nil {
			stopEngine()
		}
	}
}

// engineRequest is a read request of reads over a version, against a Helix stand-in at helixURL.
func engineRequest(v score.PlanVersion, helixURL, asked string, reads ontologyagent.Reads) ([]byte, error) {
	return json.Marshal(ontologyagent.ReadRequest{
		RequestID: "record-" + asked, Database: "record", Load: "load_record",
		OntologyTOML: v.OntologyTOML, OntologyVersion: "draft", MappingsTOML: v.MappingsTOML,
		Helix:   ontologyagent.HelixTarget{URL: helixURL, Token: "none", MaxRequestBytes: 1 << 20, TimeoutSecs: 5},
		AskedAt: asked,
		Budget:  ontologyagent.ReadBudget{Rounds: 64, Facts: 200000, PerList: 10000, Instances: 2000000, ScanEntities: 20000, WallMS: 60000},
		Reads:   reads,
	})
}

// dockerEngine is the prefix of an engine named by an image: `docker:<image>` runs the agent of that image in a
// container on the host's network, so the build the stack ran serves the recorder whatever libc this machine has.
const dockerEngine = "docker:"

// startEngine starts the ontology agent on a free port, with a one-marker Helix stand-in (a read checks the load's
// marker first), and returns its client, the stand-in's URL and a stop that ends both (safe to call twice). engine is
// a binary on this machine or `docker:<image>`. The server takes a moment to listen.
func startEngine(engine string) (client *ontologyagent.Client, helixURL string, stop func(), err error) {
	var cleanup []func()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			for i := len(cleanup) - 1; i >= 0; i-- {
				cleanup[i]()
			}
		})
	}
	defer func() {
		if err != nil {
			stop()
		}
	}()
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"m": []any{map[string]any{
			"ontology_version": "draft", "node_labels": []string{}, "edge_labels": []string{}, "deleting": false, "indexes": nil,
		}}})
	}))
	cleanup = append(cleanup, helix.Close)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", stop, err
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		return nil, "", stop, err
	}
	if image, ok := strings.CutPrefix(engine, dockerEngine); ok {
		name := fmt.Sprintf("findings-eval-engine-%d", os.Getpid())
		out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "--network", "host", "--entrypoint", "ontology-agent",
			image, "serve", "--files-root", "/data", "--addr", addr).CombinedOutput()
		if err != nil {
			return nil, "", stop, fmt.Errorf("docker run %s: %w: %s", image, err, out)
		}
		cleanup = append(cleanup, func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	} else {
		files, err := os.MkdirTemp("", "findings-eval-engine-")
		if err != nil {
			return nil, "", stop, err
		}
		cleanup = append(cleanup, func() { os.RemoveAll(files) })
		cmd := exec.Command(engine, "serve", "--files-root", files, "--addr", addr)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			return nil, "", stop, fmt.Errorf("start %s: %w (record needs the ontology agent the stack ran: --engine or FINDINGS_RECORD_ENGINE)", engine, err)
		}
		cleanup = append(cleanup, func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	c, err := ontologyagent.Dial(addr)
	if err != nil {
		return nil, "", stop, err
	}
	cleanup = append(cleanup, func() { _ = c.Close() })
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = c.Info(ctx)
		cancel()
		if err == nil {
			return c, helix.URL, stop, nil
		}
		if time.Now().After(deadline) {
			return nil, "", stop, fmt.Errorf("the ontology agent did not come up: %w", err)
		}
	}
}
