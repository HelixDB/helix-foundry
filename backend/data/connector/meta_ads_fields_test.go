package connector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// metaNewer is one of the newer fields each table asks for.
var metaNewer = map[string]string{"ad_accounts": "is_personal", "campaigns": "topline_id", "ad_sets": "value_rule_set_id",
	"ads": "display_sequence", "ad_creatives": "template_url_spec", "ad_images": "original_width", "ad_videos": "universal_video_id",
	"ads_pixels": "valid_entries", "ads_pixel_stats": "valid_entries"}

// metaFieldsFake is two accounts with every table the newer fields are of,
// their objects on two pages, one creative read by itself.
func metaFieldsFake(t *testing.T) *metaFake {
	f := newMetaFake(t)
	metaAccountObjects(f)
	for _, n := range []string{"1", "2", "3"} {
		f.objects["1/campaigns"] = append(f.objects["1/campaigns"], map[string]any{"id": "c" + n, "account_id": "1", "daily_budget": "5000"})
		f.objects["1/adsets"] = append(f.objects["1/adsets"], map[string]any{"id": "s" + n, "account_id": "1", "campaign_id": "c1"})
		f.objects["1/ads"] = append(f.objects["1/ads"], map[string]any{"id": "a" + n, "account_id": "1", "creative": map[string]any{"id": "cr" + n}})
		f.objects["1/adimages"] = append(f.objects["1/adimages"], map[string]any{"id": "1:x" + n, "account_id": "1", "hash": "x" + n})
		f.creatives["cr"+n] = map[string]any{"id": "cr" + n, "account_id": "1", "body": "Shop now"}
	}
	f.objects["2/campaigns"] = []map[string]any{{"id": "c4", "account_id": "2"}}
	f.bare = map[string]bool{"cr3": true}
	return f
}

// asks says whether a request's fields name field.
func asks(q url.Values, field string) bool {
	return slices.Contains(strings.FieldsFunc(q.Get("fields"), func(r rune) bool { return strings.ContainsRune(",{}", r) }), field)
}

// TestMetaAdsRefusedFields: a table whose newer fields Meta refuses is read
// with the fields it had before them, whole and each row once; a refusal
// that isn't of the fields is never answered so.
func TestMetaAdsRefusedFields(t *testing.T) {
	metaClock(t)
	ctx := context.Background()
	src := metaSource(`{"history_start":"2026-11-01"}`)
	read := func(t *testing.T, f *metaFake, table string) []map[string]any {
		t.Helper()
		var sink rowSink
		if _, err := f.serve().Sync(ctx, src, Table{Name: table}, &sink); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if len(sink.rows) == 0 {
			t.Fatalf("%s: no rows", table)
		}
		return sink.rows
	}
	t.Run("a field or permission refusal reads the fields before", func(t *testing.T) {
		for table, field := range metaNewer {
			want := read(t, metaFieldsFake(t), table)
			for _, e := range []struct{ status, code, subcode int }{{400, 100, 0}, {400, 100, 1234567}, {400, 100, 33}, {403, 3, 0}, {403, 10, 0},
				{400, 12, 0}, {403, 200, 0}, {400, 299, 0}} {
				f, refused := metaFieldsFake(t), 0
				f.refuse = func(_ string, q url.Values) (int, string) {
					if !asks(q, field) {
						return 0, ""
					}
					refused++
					return e.status, metaError(e.code, e.subcode, "(#"+fmt.Sprint(e.code)+") "+field)
				}
				if got := read(t, f, table); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s refused with %v: rows = %v, want %v", table, e, got, want)
				}
				if refused != 1 {
					t.Fatalf("%s refused with %v: asked for %s %d times, want once a read", table, e, field, refused)
				}
			}
		}
	})
	t.Run("a refusal part way goes on from its page", func(t *testing.T) {
		for _, table := range []string{"ad_accounts", "campaigns", "ad_sets", "ads", "ad_creatives", "ad_images"} {
			whole := metaFieldsFake(t)
			whole.pageSize = 1
			want := read(t, whole, table)
			f, first := metaFieldsFake(t), 0
			f.pageSize = 1
			f.refuse = func(_ string, q url.Values) (int, string) {
				switch {
				case !asks(q, metaNewer[table]):
				case q.Get("after") != "":
					return http.StatusForbidden, metaError(200, 0, "Permissions error")
				default:
					first++
				}
				return 0, ""
			}
			if got := read(t, f, table); !reflect.DeepEqual(got, want) || first != 1 {
				t.Fatalf("%s: rows = %v after %d first pages, want %v", table, got, first, want)
			}
		}
	})
	t.Run("a creative read by itself falls back too", func(t *testing.T) {
		want := read(t, metaFieldsFake(t), "ad_creatives")
		f := metaFieldsFake(t)
		f.refuse = func(path string, q url.Values) (int, string) {
			if path == "/cr3" && asks(q, "template_url_spec") {
				return http.StatusBadRequest, metaError(100, 0, "Tried accessing nonexisting field (template_url_spec)")
			}
			return 0, ""
		}
		if got := read(t, f, "ad_creatives"); !reflect.DeepEqual(got, want) {
			t.Fatalf("rows = %v, want %v", got, want)
		}
	})
	t.Run("a refusal of the fields before too is the read's, as it was", func(t *testing.T) {
		for table, edge := range map[string]string{"campaigns": "campaigns", "ad_sets": "adsets", "ads": "ads", "ad_creatives": "ads"} {
			name := strings.ReplaceAll(table, "_", " ")
			for body, want := range map[string]string{
				metaError(200, 0, "Permissions error"): "the system user can't read the " + name + " of ad account act_1; assign it the account " +
					"with View performance or Full control in Business settings › Accounts › Ad accounts",
				metaError(100, 0, "Invalid parameter"): "Meta refused reading the " + name + " of ad account act_1: Invalid parameter"} {
				f := metaFieldsFake(t)
				f.refuse = func(path string, _ url.Values) (int, string) {
					if path != "/act_1/"+edge {
						return 0, ""
					}
					return http.StatusBadRequest, body
				}
				var alone *TableLimitError
				if _, err := f.serve().Sync(ctx, src, Table{Name: table}, &rowSink{}); metaRefusal(err) != want || errors.As(err, &alone) {
					t.Fatalf("%s: err = %#v, want %s", table, err, want)
				}
			}
		}
	})
	t.Run("a token, a limit, a block and an outage are never the fields'", func(t *testing.T) {
		for _, e := range []struct{ status, code int }{{400, 190}, {400, 102}, {400, 368}, {400, 4}, {400, 17}, {400, 32}, {400, 613}, {400, 80000},
			{400, 80002}, {403, 80004}, {500, 2}, {503, 0}, {500, 100}, {500, 200}} {
			for table, field := range metaNewer {
				f, before := metaFieldsFake(t), 0
				f.refuse = func(path string, q url.Values) (int, string) {
					switch {
					case asks(q, field):
						return e.status, metaError(e.code, 0, "no")
					// a pixel's or creative's ids alone, and the accounts a table is read of, aren't its fields
					case strings.HasPrefix(path, "/act_1/") && asks(q, "name"), table == "ad_accounts" && path == "/me/adaccounts":
						before++
					}
					return 0, ""
				}
				if _, err := f.serve().Sync(ctx, src, Table{Name: table}, &rowSink{}); err == nil || before != 0 {
					t.Fatalf("%s answered %v: err %v, asked for the fields before %d times", table, e, err, before)
				}
			}
		}
	})
	t.Run("a test and a sync's discovery keep every table", func(t *testing.T) {
		for _, forSync := range []bool{false, true} {
			src := src
			src.ForSync = forSync
			want, err := metaFieldsFake(t).serve().Discover(ctx, src)
			if err != nil || len(want.Unavailable) != 0 {
				t.Fatalf("unavailable %v, err %v", want.Unavailable, err)
			}
			for table, field := range metaNewer {
				f := metaFieldsFake(t)
				f.refuse = func(_ string, q url.Values) (int, string) {
					if asks(q, field) {
						return http.StatusForbidden, metaError(200, 0, "Permissions error")
					}
					return 0, ""
				}
				if d, err := f.serve().Discover(ctx, src); err != nil || !reflect.DeepEqual(d, want) {
					t.Fatalf("%s (ForSync=%t): unavailable %v, err %v", table, forSync, d.Unavailable, err)
				}
			}
		}
	})
	t.Run("monthly invoices fall back too", func(t *testing.T) {
		src := metaSource(`{"history_start":"2026-11-01","ad_account_ids":["1"],"monthly_invoices":true}`)
		f := metaFieldsFake(t)
		f.refuse = func(path string, q url.Values) (int, string) {
			switch {
			case path != "/77/business_invoices":
				return 0, ""
			case asks(q, "payment_term"):
				return http.StatusBadRequest, metaError(100, 0, "Tried accessing nonexisting field (payment_term)")
			}
			return http.StatusOK, `{"data":[{"id":"30` + map[string]string{"INV": "1", "CM": "2"}[q.Get("type")] + `","ad_account_ids":["1"],"amount":"119.90"}]}`
		}
		k := f.serve()
		d, err := k.Discover(ctx, src)
		if err != nil || len(d.Unavailable) != 0 {
			t.Fatalf("unavailable %v, err %v", d.Unavailable, err)
		}
		var sink rowSink
		if _, err := k.Sync(ctx, src, findTable(t, d, "ad_invoices"), &sink); err != nil || len(sink.rows) != 2 || sink.rows[0]["amount"] != "119.90" ||
			sink.rows[0]["payment_term"] != nil {
			t.Fatalf("rows %v, err %v", sink.rows, err)
		}
	})
}

// TestMetaAdsHeavyFields: a table whose newer fields make its shortest page,
// or one object, too heavy for Meta is read with the fields before them; one
// too heavy without them too fails as it did.
func TestMetaAdsHeavyFields(t *testing.T) {
	metaClock(t)
	src := metaSource(`{"history_start":"2026-11-01"}`)
	for table, field := range metaNewer {
		for _, before := range []bool{true, false} {
			var want, got rowSink
			if _, err := metaFieldsFake(t).serve().Sync(context.Background(), src, Table{Name: table}, &want); err != nil {
				t.Fatal(err)
			}
			f := metaFieldsFake(t)
			var limits []string
			f.refuse = func(path string, q url.Values) (int, string) {
				switch {
				case asks(q, field):
					limits = append(limits, q.Get("limit"))
				case before || !asks(q, "name") && !asks(q, "title") || table != "ad_accounts" && path == "/me/adaccounts":
					return 0, ""
				}
				return http.StatusInternalServerError, metaError(1, 0, "Please reduce the amount of data you're asking for, then retry your request")
			}
			_, err := f.serve().Sync(context.Background(), src, Table{Name: table}, &got)
			if before && (err != nil || !reflect.DeepEqual(got.rows, want.rows)) || !before && !strings.Contains(metaRefusal(err), "Please reduce the amount of data") {
				t.Fatalf("%s (before=%t): rows = %v, want %v, err %v", table, before, got.rows, want.rows, err)
			}
			steps := []string{"500", "250", "125", "62", "31", "15"}
			if table == "ad_creatives" {
				steps = []string{"50", "25", ""}
			}
			if limits = slices.Compact(limits); !slices.Equal(limits, steps) {
				t.Fatalf("%s: asked for %s by %q, want %q", table, field, limits, steps)
			}
		}
	}
}

// TestMetaAdsHeavyCreatives: a page of creatives Meta finds too heavy is
// asked for again half as long before its creatives are read one by one.
func TestMetaAdsHeavyCreatives(t *testing.T) {
	metaClock(t)
	heavy := metaReply{status: 500, body: metaError(1, 0, "Please reduce the amount of data you're asking for, then retry your request")}
	for pages, want := range map[int][]string{1: {"50", "25"}, 2: {"50", "25", "50 by id", "25"}} {
		f := metaFieldsFake(t)
		f.replies["GET /act_1/ads"] = slices.Repeat([]metaReply{heavy}, pages*(maxRetries+1))
		var sink rowSink
		if _, err := f.serve().Sync(context.Background(), metaSource(`{"history_start":"2026-11-01"}`), Table{Name: "ad_creatives"}, &sink); err != nil || len(sink.rows) != 3 {
			t.Fatalf("rows %v, err %v", sink.rows, err)
		}
		var got []string
		for _, call := range f.calls {
			if path, query, _ := strings.Cut(call, "?"); path == "GET /act_1/ads" {
				q, _ := url.ParseQuery(query)
				limit := q.Get("limit")
				if q.Get("fields") == "creative{id}" {
					limit += " by id"
				}
				got = append(got, limit)
			}
		}
		if got = slices.Compact(got); !slices.Equal(got, want) {
			t.Fatalf("%d heavy pages: asked for %q, want %q", pages, got, want)
		}
	}
}
