package main

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
)

// infoAgent answers GetInfo with info, or with err.
type infoAgent struct {
	agentv1.UnimplementedAgentServer
	info *agentv1.GetInfoResponse
	err  error
}

func (a infoAgent) GetInfo(context.Context, *agentv1.GetInfoRequest) (*agentv1.GetInfoResponse, error) {
	return a.info, a.err
}

func TestCheckAgentContract(t *testing.T) {
	for name, tc := range map[string]struct {
		agent infoAgent
		want  []string
	}{
		"matching": {infoAgent{info: &agentv1.GetInfoResponse{ContractVersion: ontologyagent.ContractVersion}},
			[]string{"level=INFO", "contract matches", "contract=" + ontologyagent.ContractVersion}},
		"another contract": {infoAgent{info: &agentv1.GetInfoResponse{ContractVersion: "0.0.1", Build: "abc123"}},
			[]string{"level=ERROR", "agent_contract=0.0.1", "foundry_contract=" + ontologyagent.ContractVersion, "agent_build=abc123"}},
		"no contract": {infoAgent{info: &agentv1.GetInfoResponse{}},
			[]string{"level=ERROR", `agent_contract=""`}},
		"refusing": {infoAgent{err: status.Error(codes.Unimplemented, "no GetInfo")},
			[]string{"level=WARN", "not answering", "Unimplemented"}},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			srv := grpc.NewServer()
			agentv1.RegisterAgentServer(srv, tc.agent)
			go func() { _ = srv.Serve(ln) }()
			t.Cleanup(srv.Stop)
			var logs bytes.Buffer
			checkAgentContract(context.Background(), ln.Addr().String(), slog.New(slog.NewTextHandler(&logs, nil)))
			for _, want := range tc.want {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("logs %q lack %q", logs.String(), want)
				}
			}
		})
	}
}

// An install shutting down while the agent is still starting logs nothing.
func TestCheckAgentContractStopsWithTheInstall(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var logs bytes.Buffer
	go func() {
		checkAgentContract(ctx, addr, slog.New(slog.NewTextHandler(&logs, nil)))
		close(done)
	}()
	cancel()
	<-done
	if logs.Len() != 0 {
		t.Fatalf("logged %q", logs.String())
	}
}
