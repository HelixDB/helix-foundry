package ai

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
)

// TestAzureEndpoints reads every URL of the table the site's tests read too
// (testdata/azure_endpoints.json) as parseAzure and AzureEndpoint do: an
// endpoint and the deployment its path names, or the refusal, worded.
func TestAzureEndpoints(t *testing.T) {
	raw, err := os.ReadFile("testdata/azure_endpoints.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Vectors []struct {
			Input      string       `json:"input"`
			Endpoint   string       `json:"endpoint"`
			Deployment string       `json:"deployment"`
			Refusal    azureRefusal `json:"refusal"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Vectors) == 0 {
		t.Fatalf("read the table: %v", err)
	}
	seen := map[azureRefusal]bool{}
	for _, v := range table.Vectors {
		seen[v.Refusal] = true
		if (v.Endpoint == "") == (v.Refusal == azureOK) {
			t.Fatalf("%q: a vector has an endpoint or a refusal, not both", v.Input)
		}
		endpoint, deployment, refusal := parseAzure(v.Input)
		if endpoint != v.Endpoint || deployment != v.Deployment || refusal != v.Refusal {
			t.Errorf("parseAzure(%q) = %q, %q, %q; want %q, %q, %q", v.Input, endpoint, deployment, refusal, v.Endpoint, v.Deployment, v.Refusal)
		}
		got, err := AzureEndpoint(v.Input)
		var bad *Invalid
		switch {
		case v.Refusal == azureOK && (err != nil || got != v.Endpoint):
			t.Errorf("AzureEndpoint(%q) = %q, %v", v.Input, got, err)
		case v.Refusal != azureOK && (!errors.As(err, &bad) || bad.Field != "provider.endpoint" || bad.Reason != azureReasons[v.Refusal]):
			t.Errorf("AzureEndpoint(%q) = %q, %v; want %s's reason", v.Input, got, err, v.Refusal)
		}
	}
	// Every refusal is in the table, and worded.
	for _, r := range []azureRefusal{azureOK, azureShape, azureGateway, azureServerless, azureSovereign, azureOther} {
		if !seen[r] || (r != azureOK && azureReasons[r] == "") {
			t.Errorf("refusal %q: in the table %v, worded %q", r, seen[r], azureReasons[r])
		}
	}
}
