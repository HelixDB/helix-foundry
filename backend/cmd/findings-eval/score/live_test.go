package score

import (
	"strings"
	"testing"
)

func TestLivePlantsAreThePublishedFindingsThatCarryTheNumbers(t *testing.T) {
	plants := []Plant{
		{ID: "P1", Snapshot: "anchor", Numbers: []string{"38%", "Growth"}},
		{ID: "P2", Snapshot: "anchor", Numbers: []string{"240 in 30 days"}},
		{ID: "P4", Snapshot: "anchor"},
		{ID: "P3", Snapshot: "anchor+7d", Numbers: []string{"Enterprise"}},
	}
	pub := []Published{
		{Status: "new", Text: "Growth holds 38% of the seats."},
		{Status: "stale", Text: "overdue Invoice: 240 in 30 days against 150 expected."},
		{Status: "new", Text: "38% of the seats are Enterprise."},
	}
	live := LivePlants(plants, "anchor", pub)
	if len(live) != 2 || !live["P1"] || live["P2"] {
		t.Fatalf("a stale finding is not live, a plant with no number is left out, another snapshot's is not read: %v", live)
	}
	share, missing := LiveShare(live, []string{"P1", "P2", "P4"})
	if share != "1/2" || len(missing) != 1 || missing[0] != "P2" {
		t.Fatalf("%s %v", share, missing)
	}
	if share, _ := LiveShare(live, []string{"P4"}); share != "" {
		t.Fatalf("nothing to compare: %q", share)
	}
}

func TestLiveSeriesReadsTheWordsOfEachCheck(t *testing.T) {
	live := LiveSeries([]Published{
		{Status: "new", Family: "long_trend", Text: "All Deal stepped up around 2023-06."},
		{Status: "dismissed", Family: "cohort", Text: "The 2021 cohort stands out."},
		{Status: "new", Family: "long_trend", Text: "History starts 2019-07."},
	})
	if !live["T2"] || !live["T5"] || live["T3"] || live["T1"] || live["T6"] {
		t.Fatalf("%v", live)
	}
}

func TestPrintShowsTheLiveColumn(t *testing.T) {
	var b strings.Builder
	row := Verdict("recall", "100%", "9/10", false)
	row.Live = "7/9"
	Print(&b, []Row{row, Verdict("other", "1", "1", true)})
	lines := strings.Split(b.String(), "\n")
	if !strings.HasSuffix(lines[0], "result   live") || !strings.HasSuffix(lines[2], "FAIL     7/9") || !strings.HasSuffix(lines[3], "PASS") {
		t.Fatalf("\n%s", b.String())
	}
}
