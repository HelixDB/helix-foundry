package graphproxy_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/helixdb/helix-foundry/backend/graphproxy"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
)

// gateway answers every query and says whose it was.
type gateway struct{}

func (gateway) Query(_ context.Context, _, _ string, _ []byte, _ http.Header, priority helixgateway.Priority) (helixgateway.Response, error) {
	name := "interactive"
	if priority == helixgateway.Background {
		name = "background"
	}
	return helixgateway.Response{StatusCode: 200, Body: []byte(name)}, nil
}

// A read call's lane, chosen where it is registered, says whose its queries
// are. The agent behind the proxy can't choose: a priority header from it is
// refused, so Foundry's own reads can't be passed off as a person's.
func ExampleReadProxy_Register() {
	proxy, err := graphproxy.ServeReadOnly(gateway{}, 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = proxy.Close() }()
	binding := graphproxy.Binding{OntologyID: "ont", TenantID: "tenant", Endpoint: "https://gw.example/v2/query"}
	for _, lane := range []graphproxy.Lane{graphproxy.Interactive, graphproxy.Background} {
		token, err := proxy.Register(context.Background(), binding, lane, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		for _, header := range []string{"", "interactive"} {
			req, _ := http.NewRequest(http.MethodPost, proxy.URL()+graphproxy.QueryPath, strings.NewReader(`{"request_type":"read"}`))
			req.Header.Set("Authorization", "Bearer "+token)
			if header != "" {
				req.Header.Set("X-Helix-Priority", header)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				fmt.Println(err)
				return
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			fmt.Println(resp.StatusCode, strings.TrimSpace(string(body)))
		}
	}
	// Output:
	// 200 interactive
	// 400 the proxy chooses the database; X-Helix-Priority is not accepted
	// 200 background
	// 400 the proxy chooses the database; X-Helix-Priority is not accepted
}
