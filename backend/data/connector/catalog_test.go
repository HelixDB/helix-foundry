package connector

import (
	"slices"
	"testing"

	"github.com/helixdb/helix-foundry/backend/config"
)

func TestCatalogOffers(t *testing.T) {
	catalog := NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{})
	// config can't import this package, so its list is kept in step here.
	t.Run("holds the kinds config names, in its order", func(t *testing.T) {
		var names []string
		for _, k := range catalog.Kinds() {
			names = append(names, k.Name())
		}
		if !slices.Equal(names, config.ConnectorKinds()) {
			t.Fatalf("the catalog holds %v, config.ConnectorKinds %v", names, config.ConnectorKinds())
		}
	})
	t.Run("offers every kind until a deployment names its own", func(t *testing.T) {
		for _, name := range config.ConnectorKinds() {
			if !catalog.Offers(name) {
				t.Fatalf("%s is off", name)
			}
		}
	})
	// A connector of a kind switched off is still described and deleted.
	t.Run("keeps a kind switched off", func(t *testing.T) {
		some := catalog.Offering([]string{"stripe"})
		if !some.Offers("stripe") || some.Offers("mysql") || !catalog.Offers("mysql") {
			t.Fatal("Offering([stripe]) must offer stripe alone and leave its catalog as it was")
		}
		if k, err := some.Kind("mysql"); err != nil || k.DisplayName() != "MySQL" {
			t.Fatalf("Kind(mysql) = %v, %v", k, err)
		}
		if again := some.Offering([]string{"mysql"}); again.Offers("stripe") || !again.Offers("mysql") {
			t.Fatal("a second list must replace the first")
		}
	})
	t.Run("stays switched off with Slack's feed and gateway pushes", func(t *testing.T) {
		some := catalog.Offering([]string{"stripe"}).WithSlackFeed(SlackFeedOptions{}).WithGatewayPushes(nil)
		if !some.Offers("stripe") || some.Offers("slack") || some.Offers("sharepoint_server") {
			t.Fatal("the deployment's list was lost")
		}
	})
}
