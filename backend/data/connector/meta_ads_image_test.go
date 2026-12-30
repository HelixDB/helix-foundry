package connector

import (
	"context"
	"testing"
)

func TestMetaAdsImageVersions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		times  []string
		winner string
	}{
		{"newer_first", []string{"2025-01-01T01:00:00Z", "2025-01-01T00:00:00Z"}, "first"},
		{"missing_account", []string{"2025-01-01T00:00:00Z", "2025-01-01T01:00:00Z"}, "first"},
		{"empty_hash", []string{"2025-01-01T00:00:00Z", "2025-01-01T01:00:00Z"}, "first"},
		{"different_hash", []string{"2025-01-01T00:00:00Z", "2025-01-01T01:00:00Z"}, "first"},
		{"different_account", []string{"2025-01-01T00:00:00Z", "2025-01-01T01:00:00Z"}, "first"},
		{"newer_last", []string{"2025-01-01T00:00:00Z", "2025-01-01T01:00:00Z"}, "last"},
		{"equal_instant_first", []string{"2025-01-01T00:00:00Z", "2025-01-01T01:00:00+0100"}, "first"},
		{"unreadable_published", []string{"invalid", "2025-01-01T01:00:00Z"}, "first"},
		{"single_unchanged", []string{""}, "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMetaFake(t)
			for i, created := range tc.times {
				label := []string{"first", "last"}[i]
				account, hash := "1", "h1"
				if i == 1 && tc.name == "different_hash" {
					hash = "h2"
				}
				if i == 1 && tc.name == "different_account" {
					account = "2"
				}
				row := map[string]any{"id": "image-1", "account_id": account, "hash": hash, "created_time": created, "url_128": label}
				if tc.name == "missing_account" {
					delete(row, "account_id")
				}
				if tc.name == "empty_hash" {
					row["hash"] = ""
				}
				f.objects["1/adimages"] = append(f.objects["1/adimages"], row)
			}
			// Unkeyed distinct rows reach the writer unchanged, as they did on dev.
			f.objects["1/adimages"] = append(f.objects["1/adimages"], map[string]any{"account_id": "1", "url_128": "unkeyed-a"}, map[string]any{"account_id": "1", "url_128": "unkeyed-b"})
			var sink rowSink
			_, err := f.serve().Sync(context.Background(), metaSource(`{"history_start":"2024-12-14"}`), Table{Name: "ad_images"}, &sink)
			if err != nil {
				t.Fatal(err)
			}
			if len(sink.rows) != 3 || sink.rows[0]["url_128"] != "unkeyed-a" || sink.rows[1]["url_128"] != "unkeyed-b" {
				t.Fatal("unkeyed rows changed or keyed row count differs")
			}
			r := sink.rows[2]
			if r["image_id"] != "image-1" || (tc.name != "missing_account" && r["account_id"] != "1") || (tc.name != "empty_hash" && r["hash"] != "h1") || r["url_128"] != tc.winner {
				t.Fatal("image winner or key changed")
			}
		})
	}
}
