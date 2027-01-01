package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

const shopifyTestComponents = "product_variant_components"

// shopifyTestBundle are the lines of a product with one bundle variant, whose
// components are given as "variant quantity".
func shopifyTestBundle(product, variant int, components ...string) string {
	lines := []string{fmt.Sprintf(`{"__typename":"Product","id":"gid://shopify/Product/%d"}`, product),
		fmt.Sprintf(`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/%d","__parentId":"gid://shopify/Product/%d"}`, variant, product)}
	for i, c := range components {
		id, quantity, _ := strings.Cut(c, " ")
		lines = append(lines, fmt.Sprintf(`{"__typename":"ProductVariantComponent","id":"gid://shopify/ProductVariantComponent/%d%03d","quantity":%s,`+
			`"productVariant":{"id":"gid://shopify/ProductVariant/%s"},"__parentId":"gid://shopify/ProductVariant/%d"}`, variant, i, quantity, id, variant))
	}
	return shopifyLines(lines...)
}

func TestShopifyBundles(t *testing.T) {
	t.Run("the table", func(t *testing.T) {
		got, _ := json.Marshal(shopifyTableNamed(shopifyTestComponents).table())
		want, _ := json.Marshal(Table{Name: shopifyTestComponents, Dense: true,
			PrimaryKey: []string{"product_variant_id", "component_variant_id", "id"},
			Columns: []Column{{Name: "id", Type: "string"}, {Name: "product_variant_id", Type: "string"}, {Name: "component_variant_id", Type: "string"},
				{Name: "quantity", Type: "number", Nullable: true}},
			ForeignKeys: []ForeignKey{foreignKey("product_variant_id", "product_variants", "id"),
				foreignKey("component_variant_id", "product_variants", "id")}})
		if string(got) != string(want) {
			t.Errorf("table = %s\nwant %s", got, want)
		}
	})
	t.Run("a bundle that holds one variant as two components", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.bulk[shopifyTestComponents] = shopifyTestBundle(1, 11, "12 1", "13 1", "12 2")
		got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), shopifyTestComponents)
		if err != nil {
			t.Fatal(err)
		}
		quantities := map[any][]string{}
		for _, row := range got[shopifyTestComponents] {
			quantities[row["component_variant_id"]] = append(quantities[row["component_variant_id"]], fmt.Sprint(row["id"], " ", row["quantity"]))
		}
		want := map[any][]string{
			"gid://shopify/ProductVariant/12": {"gid://shopify/ProductVariantComponent/11000 1", "gid://shopify/ProductVariantComponent/11002 2"},
			"gid://shopify/ProductVariant/13": {"gid://shopify/ProductVariantComponent/11001 1"},
		}
		if !maps.EqualFunc(quantities, want, slices.Equal) {
			t.Errorf("components = %v, want %v", quantities, want)
		}
	})
	t.Run("a row for every component of a bundle variant", func(t *testing.T) {
		s := shopifyFullStore(t)
		// More components than a page of any read holds, of one bundle; a
		// variant two bundles hold; and a variant of a bundle product that
		// holds none.
		var many []string
		for i := range 300 {
			many = append(many, fmt.Sprintf("%d %d", 1000+i, i%7+1))
		}
		s.bulk[shopifyTestComponents] = shopifyTestBundle(1, 11, many...) + shopifyTestBundle(2, 21, "1000 12") + shopifyTestBundle(3, 31)
		got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), shopifyTestComponents)
		if err != nil {
			t.Fatal(err)
		}
		rows := got[shopifyTestComponents]
		if len(rows) != 301 {
			t.Fatalf("%d rows, want 301", len(rows))
		}
		for i, row := range rows {
			want := fmt.Sprintf("map[component_variant_id:gid://shopify/ProductVariant/%d id:gid://shopify/ProductVariantComponent/11%03d product_variant_id:gid://shopify/ProductVariant/11 quantity:%d]", 1000+i, i, i%7+1)
			if i == 300 {
				want = "map[component_variant_id:gid://shopify/ProductVariant/1000 id:gid://shopify/ProductVariantComponent/21000 product_variant_id:gid://shopify/ProductVariant/21 quantity:12]"
			}
			if fmt.Sprint(row) != want {
				t.Fatalf("row %d = %v, want %s", i, row, want)
			}
		}
		// Only the products that hold a bundle are read: it costs a store
		// without any next to nothing.
		const asked = `{ products(query: "has_variant_with_components:true") { edges { node { __typename id ` +
			`variants { edges { node { __typename id productVariantComponents { edges { node { __typename id ` +
			`productVariant { id } quantity } } } } } } } } } }`
		if len(s.started) != 1 || s.started[0].query != asked {
			t.Errorf("asked %v\nwant %s", s.started, asked)
		}
	})
	t.Run("a store of products without a bundle", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.bulk[shopifyTestComponents], s.firstNode["products"] = "", true
		got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "product_variants", shopifyTestComponents)
		if err != nil || len(got[shopifyTestComponents]) != 0 || len(got["product_variants"]) != 1 {
			t.Fatalf("rows = %v, %v", got, err)
		}
	})
	t.Run("whether a variant is sold with components", func(t *testing.T) {
		for given, want := range map[string]any{`"requiresComponents":true,`: true, `"requiresComponents":false,`: false,
			`"requiresComponents":null,`: nil, "": nil} {
			s := shopifyFullStore(t)
			s.bulk["products"] = strings.Replace(s.bulk["products"], `"requiresComponents":true,`, given, 1)
			got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "product_variants")
			if err != nil || len(got["product_variants"]) != 1 {
				t.Fatalf("%s: rows = %v, %v", given, got, err)
			}
			if row := got["product_variants"][0]; row["requires_components"] != want {
				t.Errorf("%s: requires_components = %v, want %v", given, row["requires_components"], want)
			}
			if !strings.Contains(s.started[0].query, " requiresComponents ") {
				t.Errorf("the variants' read doesn't ask for it: %s", s.started[0].query)
			}
		}
	})
}

func TestShopifyBundlesUnavailable(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*shopifyStore)
		want []string
	}{
		"no products scope": {func(s *shopifyStore) {
			s.scopes = slices.DeleteFunc(slices.Clone(shopifyAllScopes), func(have string) bool { return have == "write_products" })
		}, []string{"product_variant_components", "product_variants", "products"}},
		"Shopify denies them":              {func(s *shopifyStore) { s.deniedTransfers = shopifyTestComponents }, []string{shopifyTestComponents}},
		"no readable answer":               {func(s *shopifyStore) { s.brokenTransfers = shopifyTestComponents }, []string{shopifyTestComponents}},
		"every scope, nothing denied":      {func(*shopifyStore) {}, nil},
		"a store of products, no bundle":   {func(s *shopifyStore) { s.firstNode["products"] = true }, nil},
		"a preview with an unusable first": {func(s *shopifyStore) { s.paged[shopifyTestComponents] = []string{shopifyTestBundlePage("null")} }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			for _, forSync := range []bool{false, true} {
				s := shopifyFullStore(t)
				c.set(s)
				src := shopifySource(s)
				src.ForSync = forSync
				d, err := shopifyTestKind(t, s).Discover(t.Context(), src)
				if err != nil {
					t.Fatalf("for a sync %t: %v", forSync, err)
				}
				var got []string
				for _, u := range d.Unavailable {
					if strings.HasPrefix(u.Name, "product") {
						got = append(got, u.Name)
						if u.Reason == "" {
							t.Errorf("%s is unavailable without a reason", u.Name)
						}
					}
				}
				if slices.Sort(got); !slices.Equal(got, c.want) || !slices.Contains(tableNames(d), "orders") {
					t.Fatalf("for a sync %t: unavailable = %v, want %v; tables = %v", forSync, got, c.want, tableNames(d))
				}
			}
		})
	}
	t.Run("a test shows the first components", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.paged[shopifyTestComponents] = []string{shopifyTestBundlePage(`{"id":"gid://shopify/ProductVariant/102"}`)}
		d, err := shopifyTestKind(t, s).Discover(t.Context(), shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		const want = `[{"component_variant_id":"gid://shopify/ProductVariant/102","id":"gid://shopify/ProductVariantComponent/103","product_variant_id":"gid://shopify/ProductVariant/101","quantity":2}]`
		if got, _ := json.Marshal(findTable(t, d, shopifyTestComponents).Preview); string(got) != want {
			t.Errorf("preview = %s, want %s", got, want)
		}
	})
}

// shopifyTestBundlePage is a test's page of one bundle with one component of variant.
func shopifyTestBundlePage(variant string) string {
	return `{"products":{"edges":[{"node":{"__typename":"Product","id":"gid://shopify/Product/100","variants":{"edges":[{"node":` +
		`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/101","productVariantComponents":{"edges":[{"node":` +
		`{"__typename":"ProductVariantComponent","id":"gid://shopify/ProductVariantComponent/103","quantity":2,"productVariant":` + variant +
		`}}]}}}]}}}],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`
}

// A read of the components that fails, takes too long or holds what can't be
// one row a component fails its table alone: the variants and transfers are written.
func TestShopifyBundlesFailAlone(t *testing.T) {
	for name, c := range map[string]struct {
		set func(*shopifyStore)
		why string
	}{
		"refused": {func(s *shopifyStore) { s.ends[shopifyTestComponents] = []string{"FAILED:ACCESS_DENIED"} }, "refused the app"},
		"an outage": {func(s *shopifyStore) { s.ends[shopifyTestComponents] = slices.Repeat([]string{"502"}, 50) },
			"can't be synced"},
		"too slow":                         {func(s *shopifyStore) { s.ends[shopifyTestComponents] = []string{"RUNNING"} }, "took longer"},
		"components missing from the file": {func(s *shopifyStore) { s.objects[shopifyTestComponents] = 5 }, "holds 3 of its 5"},
		"no bundle read while the store has one": {func(s *shopifyStore) {
			s.bulk[shopifyTestComponents], s.firstNode[shopifyTestComponents] = "", true
		}, "found none while the store has some"},
		"a component without its bundle": {func(s *shopifyStore) {
			s.bulk[shopifyTestComponents] = strings.Replace(shopifyTestBundle(1, 11, "12 1"), `"__parentId":"gid://shopify/ProductVariant/11"`,
				`"__parentId":"gid://shopify/ProductVariant/99"`, 1)
		}, "under the wrong parent"},
		"a component under a product": {func(s *shopifyStore) {
			s.bulk[shopifyTestComponents] = strings.Replace(shopifyTestBundle(1, 11, "12 1"), `"__parentId":"gid://shopify/ProductVariant/11"`,
				`"__parentId":"gid://shopify/Product/1"`, 1)
		}, "under the wrong parent"},
		"a component that names no variant": {func(s *shopifyStore) {
			s.bulk[shopifyTestComponents] = strings.Replace(shopifyTestBundle(1, 11, "12 1"), `{"id":"gid://shopify/ProductVariant/12"}`, "null", 1)
		}, "without its component_variant_id"},
		"a component listed twice": {func(s *shopifyStore) {
			s.bulk[shopifyTestComponents] = strings.Replace(shopifyTestBundle(1, 11, "12 1", "13 1", "12 1"), "ProductVariantComponent/11002", "ProductVariantComponent/11000", 1)
		}, "listed gid://shopify/ProductVariant/11 with gid://shopify/ProductVariant/12 with gid://shopify/ProductVariantComponent/11000 twice"},
	} {
		t.Run(name, func(t *testing.T) {
			s := shopifyFullStore(t)
			c.set(s)
			names := append([]string{"products", "product_variants", shopifyTestComponents}, shopifyTransferTables...)
			var tables []Table
			sinks, rows := map[string]*failingSink{}, map[string]RowWriter{}
			for _, name := range names {
				tables = append(tables, shopifyTableNamed(name).table())
				sinks[name] = &failingSink{}
				rows[name] = sinks[name]
			}
			ctx := t.Context()
			if name == "too slow" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
			}
			if _, err := shopifyTestKind(t, s).SyncPass(ctx, shopifySource(s), tables, rows, noDocuments{}); err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				why := sinks[name].why
				switch {
				case name != shopifyTestComponents && (why != nil || len(sinks[name].rows) == 0):
					t.Errorf("%s failed with %v, %d rows", name, why, len(sinks[name].rows))
				case name == shopifyTestComponents && (why == nil || !strings.Contains(why.Message, "table "+name+" ") || !strings.Contains(why.Message, c.why)):
					t.Errorf("why = %v, want one that says %q", why, c.why)
				}
			}
		})
	}
}
