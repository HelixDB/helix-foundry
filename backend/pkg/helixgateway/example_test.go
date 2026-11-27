package helixgateway_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
)

// echo answers every query and prints the priority header it carried.
type echo struct{}

func (echo) Do(req *http.Request) (*http.Response, error) {
	fmt.Printf("%q\n", req.Header.Get(helixgateway.PriorityHeader))
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), ContentLength: 2}, nil
}

// Every query names its priority. Hosted, Foundry's own work carries the
// priority header and a person's never does; the gateway admits the former
// above a reserve and does not meter it.
func ExampleClient_Query() {
	c := helixgateway.Client{HTTP: echo{}, ProvisionerKey: "key", MaxResponseBytes: 1 << 10}
	for _, priority := range []helixgateway.Priority{helixgateway.Interactive, helixgateway.Background} {
		if _, err := c.Query(context.Background(), "https://gw.example/v2/query", "tenant", []byte(`{}`), nil, priority); err != nil {
			fmt.Println(err)
		}
	}
	// Output:
	// ""
	// "background"
}
