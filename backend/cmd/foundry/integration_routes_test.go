package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/server/endpoint"
)

// GET /v1/ontologies reaches the integration handler through the REST
// listener's mux, without a redirect, as the paths under it and the other
// integration routes do.
func TestLocalOntologyListRouteIsMounted(t *testing.T) {
	rest := freeAddr(t)
	ep, err := endpoint.New(endpoint.Options{
		Name: "foundry", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Health: newProbes(nil, slog.New(slog.NewTextHandler(io.Discard, nil))),
		GRPC: endpoint.GRPC{Listen: freeAddr(t)}, HTTP: endpoint.HTTP{Listen: rest},
		BuildGateway: true, NoProbes: true,
	})
	require.NoError(t, err)
	mountIntegrations(ep, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "integrations "+r.URL.Path)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = ep.Serve(ctx); close(done) }()
	t.Cleanup(func() {
		_ = ep.GracefulStop(context.Background())
		cancel()
		<-done
	})

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/v1/ontologies", "/v1/ontologies/ontology-1", "/mcp", "/agent-host/pair"} {
		resp, err := client.Get("http://" + rest + path)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: Location %q", path, resp.Header.Get("Location"))
		assert.Equal(t, "integrations "+path, string(body), path)
	}
}
