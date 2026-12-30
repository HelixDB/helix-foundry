package connector

import (
	"context"
	"testing"
)

func TestMetaAdsImageVersions(t *testing.T) {
	for _, scenario := range []string{"older_first", "newer_first", "identical_tie", "conflicting_tie", "different_hash", "foreign_account", "equivalent_time"} {
		t.Run(scenario, func(t *testing.T) {
			f := newMetaFake(t)
			old := map[string]any{"id": "image-1", "account_id": "1", "hash": "h1", "created_time": "2025-01-01T00:00:00+0000", "url_128": "old"}
			newer := map[string]any{"id": "image-1", "account_id": "1", "hash": "h1", "created_time": "2025-01-01T01:00:00Z", "url_128": "new"}
			switch scenario {
			case "newer_first":
				old, newer = newer, old
			case "identical_tie":
				old = newer
			case "conflicting_tie":
				old["created_time"] = "2025-01-01T02:00:00+0100"
			case "foreign_account":
				old["account_id"], newer["account_id"] = "2", "2"
			case "equivalent_time":
				old["created_time"], old["url_128"] = "2025-01-01T02:00:00+0100", "new"
			case "different_hash":
				old["hash"] = "other"
			}
			f.objects["1/adimages"] = []map[string]any{old, {"id": "image-2", "account_id": "1", "hash": "h2"}, newer}
			var sink rowSink
			_, err := f.serve().Sync(context.Background(), metaSource(`{"history_start":"2024-12-14"}`), Table{Name: "ad_images"}, &sink)
			if scenario == "conflicting_tie" || scenario == "different_hash" || scenario == "foreign_account" {
				if err == nil || len(sink.rows) != 0 {
					t.Fatal("ambiguous image identity/version must fail before writing")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(sink.rows) != 2 {
				t.Fatalf("got %d image rows, want 2", len(sink.rows))
			}
			r := sink.rows[0]
			if r["image_id"] != "image-1" || r["account_id"] != "1" || r["hash"] != "h1" || r["url_128"] != "new" || sink.rows[1]["image_id"] != "image-2" || sink.rows[1]["hash"] != "h2" {
				t.Fatal("image winner or join key changed")
			}
		})
	}
}
