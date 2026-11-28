package score

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func acmePlants(t *testing.T) []Plant {
	t.Helper()
	planted, err := LoadAcmePlanted(filepath.Join("..", "..", "..", "..", "local", "acme", "eval"))
	if err != nil {
		t.Fatal(err)
	}
	plants, err := planted.Plants()
	if err != nil {
		t.Fatal(err)
	}
	return plants
}

func obs(fam model.FindingFamily, kind model.FindingKind, key, text string, verified bool) Observed {
	return Observed{Signal: findings.Signal{Family: fam, Kind: kind}, Key: key, Text: text, Verified: verified}
}

// plantOK scores one plant of a snapshot over the observations.
func plantOK(t *testing.T, plants []Plant, snapshot, id string, rec Recording, os ...Observed) PlantResult {
	t.Helper()
	results, _ := ScorePlants(plants, snapshot, Replay{Rec: rec, Observed: os})
	for _, r := range results {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no plant %s in %s", id, snapshot)
	return PlantResult{}
}

// The numbers a plant expects come from planted.json, not from this package.
func TestPlantsReadTheGeneratorsNumbers(t *testing.T) {
	want := map[string][]string{
		"P1":  {"38%"},
		"P2":  {"240 in 30 days against 150 expected"},
		"P7":  {"110 in 30 days against 40 expected"},
		"P10": {"14.7", "10.5"},
		"P12": {"400", "24.8%", "1,611"},
		"P13": {"25.1%"},
		"P9":  {"Growth"},
		"P11": {"30"},
		"P3":  {"Enterprise", "from 16% to 31.3%", "15.3 pp"},
		"P5":  {"2026-09"},
	}
	for _, p := range acmePlants(t) {
		if w, ok := want[p.ID]; ok && !slices.Equal(p.Numbers, w) {
			t.Errorf("%s numbers %q, want %q", p.ID, p.Numbers, w)
		}
	}
}

func TestP1IsTheSubscriptionTheLinkEndsAt(t *testing.T) {
	plants := acmePlants(t)
	key := "share|Invoice|amount_usd|invoice_for:out:Subscription|entity"
	good := obs(model.FamilyConcentration, model.FindingInsight, key, "sSUB-2003 holds 38% of amount_usd on Invoice.", true)
	if r := plantOK(t, plants, "anchor", "P1", Recording{}, good); !r.OK {
		t.Fatalf("%+v", r)
	}
	for name, o := range map[string]Observed{
		"another subscription":      obs(model.FamilyConcentration, model.FindingInsight, key, "sSUB-2017 holds 38% of amount_usd on Invoice.", true),
		"an id that only starts so": obs(model.FamilyConcentration, model.FindingInsight, key, "sSUB-20031 holds 38% of amount_usd on Invoice.", true),
		"the planted one, not 38%":  obs(model.FamilyConcentration, model.FindingInsight, key, "sSUB-2003 holds 12% of amount_usd on Invoice.", true),
		"the top five":              obs(model.FamilyConcentration, model.FindingInsight, key+"|top5", "sSUB-2003 holds 38% of amount_usd on Invoice.", true),
		"the account, as the old expectation had it": obs(model.FamilyConcentration, model.FindingInsight,
			"share|Invoice|amount_usd|invoice_for:out:Account|entity", "ACC-1003 holds 38% of amount_usd on Invoice.", true),
		"unverified": obs(model.FamilyConcentration, model.FindingInsight, key, "sSUB-2003 holds 38% of amount_usd on Invoice.", false),
	} {
		if r := plantOK(t, plants, "anchor", "P1", Recording{}, o); r.OK {
			t.Errorf("%s satisfied P1: %+v", name, r)
		}
	}
}

func TestP2AndP7AreSegmentedWindowKeys(t *testing.T) {
	plants := acmePlants(t)
	const p2 = "segmented|window%7CInvoice%7Cissued_on|status|overdue"
	const p7 = "segmented|window%7CSubscription%7Cended_on|segment|SMB"
	text2 := "overdue Invoice by issued_on: 240 in 30 days against 150 expected."
	text7 := "SMB Subscription by ended_on: 110 in 30 days against 40 expected."
	if r := plantOK(t, plants, "anchor", "P2", Recording{}, obs(model.FamilySegmentTrend, model.FindingChange, p2, text2, true)); !r.OK {
		t.Fatalf("P2 %+v", r)
	}
	if r := plantOK(t, plants, "anchor", "P7", Recording{}, obs(model.FamilySegmentTrend, model.FindingChange, p7, text7, true)); !r.OK {
		t.Fatalf("P7 %+v", r)
	}
	for name, o := range map[string]Observed{
		"another status":           obs(model.FamilySegmentTrend, model.FindingChange, "segmented|window%7CInvoice%7Cissued_on|status|paid", text2, true),
		"another type":             obs(model.FamilySegmentTrend, model.FindingChange, "segmented|window%7CSubscription%7Cissued_on|status|overdue", text2, true),
		"another prop":             obs(model.FamilySegmentTrend, model.FindingChange, "segmented|window%7CInvoice%7Cissued_on|state|overdue", text2, true),
		"the old key shape":        obs(model.FamilySegmentTrend, model.FindingChange, "segmented|status|overdue|window|Invoice", text2, true),
		"the right key, 241 of it": obs(model.FamilySegmentTrend, model.FindingChange, p2, "overdue Invoice by issued_on: 241 in 30 days against 150 expected.", true),
		"a family that is not it":  obs(model.FamilyTrend, model.FindingChange, p2, text2, true),
	} {
		if r := plantOK(t, plants, "anchor", "P2", Recording{}, o); r.OK {
			t.Errorf("%s satisfied P2: %+v", name, r)
		}
	}
	for name, os := range map[string][]Observed{
		"another segment": {obs(model.FamilySegmentTrend, model.FindingChange, "segmented|window%7CSubscription%7Cended_on|segment|Mid-market", text7, true)},
		"the total published as well": {obs(model.FamilySegmentTrend, model.FindingChange, p7, text7, true),
			obs(model.FamilyTrend, model.FindingChange, "window|Subscription|ended_on", "170 against 100 expected", true)},
		"the segment with other numbers": {obs(model.FamilySegmentTrend, model.FindingChange, p7, "SMB Subscription by ended_on: 110 in 30 days against 48 expected.", true)},
	} {
		if r := plantOK(t, plants, "anchor", "P7", Recording{}, os...); r.OK {
			t.Errorf("%s satisfied P7: %+v", name, r)
		}
	}
}

func TestOneFindingCarriesAllOfAPlantsNumbers(t *testing.T) {
	plants := acmePlants(t)
	key := "span|Invoice|issued_on|paid_on|0"
	both := obs(model.FamilyCycleTime, model.FindingChange, key, "Invoice take 14.7 days from issued_on to paid_on on average, from 10.5 days.", true)
	if r := plantOK(t, plants, "anchor", "P10", Recording{}, both); !r.OK {
		t.Fatalf("%+v", r)
	}
	a := obs(model.FamilyCycleTime, model.FindingChange, key, "Invoice take 14.7 days.", true)
	b := obs(model.FamilyCycleTime, model.FindingChange, key, "Invoice take 10.5 days.", true)
	if r := plantOK(t, plants, "anchor", "P10", Recording{}, a, b); r.OK {
		t.Fatalf("a number in each of two findings satisfied P10: %+v", r)
	}
}

func TestP12IsTheBreaksOfTheRequiredLink(t *testing.T) {
	plants := acmePlants(t)
	text := "400 Invoices break invoice_for.required, 24.8% of 1,611 Invoices."
	good := obs(model.FamilyBreaks, model.FindingInsight, "breaks|Invoice|invoice_for.required", text, true)
	if r := plantOK(t, plants, "anchor", "P12", Recording{}, good); !r.OK {
		t.Fatalf("%+v", r)
	}
	for name, o := range map[string]Observed{
		"another link's breaks":                            obs(model.FamilyBreaks, model.FindingInsight, "breaks|Subscription|on_plan.required", text, true),
		"a constraint's breaks":                            obs(model.FamilyBreaks, model.FindingInsight, "breaks|Invoice|invoice_for", text, true),
		"coverage, which the plan dedupes into the breaks": obs(model.FamilyCoverage, model.FindingInsight, "lacks|Invoice|invoice_for|out|Subscription", text, true),
		"the right key with 399":                           obs(model.FamilyBreaks, model.FindingInsight, "breaks|Invoice|invoice_for.required", strings.Replace(text, "400", "399", 1), true),
	} {
		if r := plantOK(t, plants, "anchor", "P12", Recording{}, o); r.OK {
			t.Errorf("%s satisfied P12: %+v", name, r)
		}
	}
}

func TestP13IsTheHubAtTheFarEndOfTheLink(t *testing.T) {
	plants := acmePlants(t)
	good := obs(model.FamilyHub, model.FindingInsight, "degree|Account|contact_at|in|Contact", "sACC-1027 has 25.1% of the contact_at links on Account.", true)
	if r := plantOK(t, plants, "anchor", "P13", Recording{}, good); !r.OK {
		t.Fatalf("%+v", r)
	}
	for name, o := range map[string]Observed{
		"another account":     obs(model.FamilyHub, model.FindingInsight, "degree|Account|contact_at|in|Contact", "sACC-1003 has 25.1% of the contact_at links on Account.", true),
		"another link":        obs(model.FamilyHub, model.FindingInsight, "degree|Account|subscription_of|in|Subscription", "sACC-1027 has 25.1% of the subscription_of links on Account.", true),
		"the old key shape":   obs(model.FamilyHub, model.FindingInsight, "degree|Contact|contact_at", "sACC-1027 has 25.1% of the contact_at links on Account.", true),
		"the account, not 25": obs(model.FamilyHub, model.FindingInsight, "degree|Account|contact_at|in|Contact", "sACC-1027 has 12.5% of the contact_at links on Account.", true),
	} {
		if r := plantOK(t, plants, "anchor", "P13", Recording{}, o); r.OK {
			t.Errorf("%s satisfied P13: %+v", name, r)
		}
	}
}

func countAnswer(n int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{},"result":{"kind":"count","count":%d},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, n))
}

func contactCount(now, before int, baseVersion string) Recording {
	m := RecMeasure{Key: "count|Contact", Family: model.FamilyVolume, Types: []string{"Contact"}, Answer: countAnswer(now), VersionID: "version-2",
		Base: &RecBase{Answer: countAnswer(before), VersionID: baseVersion}}
	return Recording{Version: "version-2", Measures: []RecMeasure{m}}
}

// P6 is a suppression: only shown by the jump the data made, over a baseline of the other version, with nothing made of it.
func TestP6NeedsTheJumpOverAnotherVersionsBaseline(t *testing.T) {
	plants := acmePlants(t)
	if r := plantOK(t, plants, "anchor+7d.v2", "P6", contactCount(471, 371, "version-1")); !r.OK {
		t.Fatalf("%+v", r)
	}
	for name, rec := range map[string]Recording{
		"no jump (nothing to suppress)": contactCount(371, 371, "version-1"),
		"a jump under the same version": contactCount(471, 371, "version-2"),
		"another jump":                  contactCount(480, 371, "version-1"),
		"no baseline":                   {Version: "version-2", Measures: []RecMeasure{{Key: "count|Contact", Family: model.FamilyVolume, Types: []string{"Contact"}, Answer: countAnswer(471)}}},
	} {
		if r := plantOK(t, plants, "anchor+7d.v2", "P6", rec); r.OK {
			t.Errorf("%s was taken for a suppression: %+v", name, r)
		}
	}
	made := obs(model.FamilyVolume, model.FindingChange, "count|Contact", "Contact went from 371 to 471.", true)
	if r := plantOK(t, plants, "anchor+7d.v2", "P6", contactCount(471, 371, "version-1"), made); r.OK {
		t.Errorf("a finding made of the jump left P6 suppressed: %+v", r)
	}
}

// The words of the verified findings are split by the plant they are a signal of; the rest are for a person.
func TestPlantTextsSplitsTheFindingsByPlant(t *testing.T) {
	plants := acmePlants(t)
	rep := Replay{Observed: []Observed{
		obs(model.FamilyHub, model.FindingInsight, "degree|Account|contact_at|in|Contact", "sACC-1027 has 25.1% of the contact_at links on Account.", true),
		obs(model.FamilyHub, model.FindingInsight, "degree|Account|contact_at|in|Contact", "sACC-1003 has 25.1% of the contact_at links on Account.", true),
		obs(model.FamilyOutlier, model.FindingInsight, "spread|Subscription|seats|plan|4543a68c", "Enterprise stands out on seats of Subscription.", true),
		obs(model.FamilyHub, model.FindingInsight, "degree|Account|contact_at|in|Contact", "sACC-1027 has 25.1% of the contact_at links on Account (unverified).", false),
	}}
	by, other := PlantTexts(plants, "anchor", rep)
	if len(by) != 1 || len(by["P13"]) != 1 || !strings.Contains(by["P13"][0], "ACC-1027") {
		t.Fatalf("only the hub of the planted account is P13's: %v", by)
	}
	if len(other) != 2 {
		t.Fatalf("the other account's hub and the outlier are for a person: %v", other)
	}
}

func TestP3IsTheShareOfTheLoadedRows(t *testing.T) {
	plants := acmePlants(t)
	key := "values|Account|segment"
	good := obs(model.FamilyMix, model.FindingChange, key, "The mix of segment on Account shifted: Enterprise went from 16% to 31.3% (15.3 pp).", true)
	if r := plantOK(t, plants, "anchor+7d", "P3", Recording{}, good); !r.OK {
		t.Fatalf("%+v", r)
	}
	for name, o := range map[string]Observed{
		"the share among rows that have a segment, which is not what a load holds": obs(model.FamilyMix, model.FindingChange, key,
			"The mix of segment on Account shifted: Enterprise went from 20% to 39.2% (19.2 pp).", true),
		"another segment": obs(model.FamilyMix, model.FindingChange, key, "The mix of segment on Account shifted: SMB went from 16% to 31.3% (15.3 pp).", true),
		"another prop":    obs(model.FamilyMix, model.FindingChange, "values|Account|country", "The mix of country on Account shifted: Enterprise went from 16% to 31.3% (15.3 pp).", true),
		"the old +12 pp":  obs(model.FamilyMix, model.FindingChange, key, "The mix of segment on Account shifted: Enterprise went from 16% to 28% (12 pp).", true),
	} {
		if r := plantOK(t, plants, "anchor+7d", "P3", Recording{}, o); r.OK {
			t.Errorf("%s satisfied P3: %+v", name, r)
		}
	}
}

// P5 is a stop the week's load shows against the anchor's baseline, and P14 the one raw trend of the ticket volume.
func TestP5AndP14(t *testing.T) {
	plants := acmePlants(t)
	fresh := obs(model.FamilyFreshness, model.FindingInsight, "newest|MonthlyUsage|month", "MonthlyUsage stopped arriving: the newest month is 2026-09, 34 days before the data's end.", true)
	if r := plantOK(t, plants, "anchor+7d", "P5", Recording{}, fresh); !r.OK {
		t.Fatalf("%+v", r)
	}
	if r := plantOK(t, plants, "anchor+7d", "P5", Recording{}, obs(model.FamilyFreshness, model.FindingInsight, "newest|MonthlyUsage|month", "MonthlyUsage stopped arriving: the newest month is 2026-08, 87 days before the data's end.", true)); r.OK {
		t.Errorf("the stale month the old fixture stopped at satisfied P5: %+v", r)
	}
	for _, p := range plants {
		if p.ID == "P5" && p.Snapshot != "anchor+7d" {
			t.Errorf("P5 is the week's: %s", p.Snapshot)
		}
	}
	trend := obs(model.FamilyLongTrend, model.FindingInsight, "series|Ticket|opened_at|count", "opened_at on Ticket has risen for 4.6 years, 25.1% a year.", true)
	if r := plantOK(t, plants, "anchor", "P14", Recording{}, trend); !r.OK {
		t.Fatalf("%+v", r)
	}
	for name, o := range map[string]Observed{
		"closed_at, the date that dates fewer tickets": obs(model.FamilyLongTrend, model.FindingInsight, "series|Ticket|closed_at|count", "closed_at on Ticket has risen for 4.6 years, 26.3% a year.", true),
		"a trend of a measure of the dates":            obs(model.FamilyLongTrend, model.FindingInsight, "series|Ticket|opened_at|days:closed_at", "opened_at on Ticket has risen for 4.6 years, 25.1% a year.", true),
		"falling":                                      obs(model.FamilyLongTrend, model.FindingInsight, "series|Ticket|opened_at|count", "opened_at on Ticket has fallen for 4.6 years, 25.1% a year.", true),
	} {
		if r := plantOK(t, plants, "anchor", "P14", Recording{}, o); r.OK {
			t.Errorf("%s satisfied P14: %+v", name, r)
		}
	}
}
