package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// paths are where the fixtures, the generators' truth and the recordings are, from the repository root.
type paths struct {
	root string
	// testdata is backend/findings/testdata: acme/ (no AI), acme-model/ and vc/ hold the recordings.
	testdata    string
	acmeEval    string
	vcPlanted   string
	vcPlanted5k string
}

func newPaths(root string) paths {
	return paths{root: root, testdata: filepath.Join(root, "backend", "findings", "testdata"), acmeEval: filepath.Join(root, "local", "acme", "eval"),
		vcPlanted: filepath.Join(root, "tests", "findings", "vc", "planted.json"), vcPlanted5k: filepath.Join(root, "tests", "findings", "vc", "5k", "planted.json")}
}

const recordHint = "not recorded yet: run scripts/findings-record.sh on the box"

// Gates runs every deterministic gate: the scorers over the recordings, the harnesses with a scripted model and, unless
// noGo, the Go tests that are gates (the mutation sweep, the leak matrix, the null and history goldens, the lead
// lifecycle and the spend gates).
func Gates(ctx context.Context, p paths, noGo bool) []score.Row {
	var rows []score.Row
	rows = append(rows, acmeRows(p)...)
	rows = append(rows, vcRows(p)...)
	rows = append(rows, SelfTest(ctx), HunterSelfTest(ctx, p.root))
	rows = append(rows, precisionGate(p)...)
	if noGo {
		for _, g := range []string{"Drafts, scripted drafter", "Drafts, recorded model", "Gate mutation", "UntiedNumber", "Leak matrix"} {
			rows = append(rows, score.Waiting(g, "100%", "skipped (--no-go)"))
		}
		for _, g := range goGates {
			rows = append(rows, score.Waiting(g.gate, g.threshold, "skipped (--no-go)"))
		}
		return rows
	}
	rows = append(rows, draftRows(ctx, p, "scripted")...)
	rows = append(rows, draftRows(ctx, p, "replay")...)
	rows = append(rows, mutationRows(ctx, p)...)
	rows = append(rows, leakRows(ctx, p)...)
	for _, g := range goGates {
		rows = append(rows, goRow(ctx, p, g))
	}
	return rows
}

// goGate is a gate that is Go tests: the tests of pkg that match run, which must all pass.
type goGate struct{ gate, threshold, pkg, run string }

var goGates = []goGate{
	{"Null fixtures: 0 findings shown", "0 findings on every null fixture", "./findings", "TestVolumeNulls|TestLongTrendNulls|TestAnalyzeLongNulls"},
	{"Null history: ≤ 1 promotion in 200, 0 on the rest, E1-null never", "≤ 1 in 200", "./findings", "TestNotebookNullsPromoteAtMostOnceInTwoHundred|TestNullSequencesAtTheStatsLevel|TestDriftFlatNullNeverRegisters"},
	{"Null crowding: a real drift registers within 5 runs", "registers", "./findings", "TestNullCrowding"},
	{"P15 emerging, E1 and E1-null (history goldens)", "registered by day 28, emerging at 42", "./findings", "TestHistoryGolden"},
	{"P16 recent departure", "registered on the anchor load, emerging when 3 months hold", "./findings", "TestP16RecentDeparture"},
	{"Detector goldens", "equal", "./findings", "TestDetectGolden"},
	{"Lead lifecycle: 100 open leads, 6 weekly runs", "0 NotRechecked, 0 repeat finding_opened, Acted on a closed gap", "./workers/foundry-findings-worker", "TestLeadLifecycleOnTheRealStore"},
	{"Spend: two replicas with a retried model overshoot by 0", "0", "./findings/swarm", "TestTwoReplicasWithRetriesNeverOvershoot"},
	{"Spend: 100-run soak", "≤ $2 a swarm run, ≤ $1.25 a hunt goal", "./findings/swarm", "TestSoakStaysWithinTheCaps"},
	{"Spend: the 60% split, no starvation either way", "hunts' due runs whole, swarm keeps 40%", "./findings/swarm", "TestTheSwarmAndTheHuntsShareTheMonthWithoutStarving"},
	{"Leak matrix: Founder threads (drew)", "no thread holds less than it drew", "./agent", "TestFounderThreadsHoldWhatFindingsDrewOn|TestAFindingTheAPIRefusesDrawsOnNothing|TestAGranteesThreadHoldsTheChannelsOfTheFindingsItRead"},
	{"Leak matrix: finding_opened trigger", "nothing hidden fires or is named; no words in the event", "./workers/foundry-automation-worker", "TestFindingOpened"},
}

// goTest runs `go test -v` of pkg in backend/ and returns its output and whether it passed.
func goTest(ctx context.Context, p paths, pkg, run string) (string, bool) {
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-run", run, pkg)
	cmd.Dir = filepath.Join(p.root, "backend")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err == nil
}

// goRow runs a Go gate: it passes when every test that matches passed and at least one ran; one that skips (the real
// store's need MySQL: env/dddb) leaves the row pending.
func goRow(ctx context.Context, p paths, g goGate) score.Row {
	out, ok := goTest(ctx, p, g.pkg, g.run)
	top := regexp.MustCompile(`(?m)^--- PASS: `).FindAllString(out, -1)
	if strings.Contains(out, "\n--- SKIP:") || strings.HasPrefix(out, "--- SKIP:") {
		return score.Waiting(g.gate, g.threshold, "skipped: needs the test database (HELIX_TEST_ROOT_DSN, env/dddb)")
	}
	sub := strings.Count(out, "\n    --- PASS:")
	return score.Verdict(g.gate, g.threshold, fmt.Sprintf("%d tests pass, %d subtests", len(top), sub), ok && len(top) > 0, failedLines(out)...)
}

var mutationTotal = regexp.MustCompile(`GATE-MUTATION-TOTAL (\d+)/(\d+)`)

// mutationRows are the sweep's: every mutation rejected, and, of its categories, the free text's (a digit, a number
// word or an answer label no read ties to: UntiedNumber) with no pass at all.
func mutationRows(ctx context.Context, p paths) []score.Row {
	const gate, threshold = "Gate mutation (findings.Verify rejects)", "100% of mutations"
	const untied = "UntiedNumber: no number in free text passes"
	out, ok := goTest(ctx, p, "./findings", "TestGateMutationSweep")
	m := mutationTotal.FindStringSubmatch(out)
	if m == nil {
		return []score.Row{score.Verdict(gate, threshold, "did not run", false, tail(out, 15)...), score.Verdict(untied, "0 accepted", "did not run", false)}
	}
	rejected, _ := strconv.Atoi(m[1])
	total, _ := strconv.Atoi(m[2])
	var detail []string
	var free []string
	freeRejected, freeTotal := 0, 0
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "GATE-MUTATION ") {
			detail = append(detail, strings.TrimPrefix(l, "GATE-MUTATION "))
			var r, t int
			var name string
			if _, err := fmt.Sscanf(strings.TrimPrefix(l, "GATE-MUTATION "), "%d/%d %s", &r, &t, &name); err == nil && strings.Contains(l, "free text") {
				freeRejected, freeTotal = freeRejected+r, freeTotal+t
				free = append(free, strings.TrimPrefix(l, "GATE-MUTATION "))
			}
		}
		if strings.HasPrefix(l, "GATE-MUTATION-ACCEPTED ") {
			detail = append(detail, "ACCEPTED "+strings.TrimPrefix(l, "GATE-MUTATION-ACCEPTED "))
		}
	}
	return []score.Row{
		score.Verdict(gate, threshold, fmt.Sprintf("%d/%d (%.2f%%)", rejected, total, 100*float64(rejected)/float64(total)), ok && rejected == total, detail...),
		score.Verdict(untied, "0 accepted", fmt.Sprintf("%d/%d rejected", freeRejected, freeTotal), freeTotal > 0 && freeRejected == freeTotal, free...),
	}
}

// leakRows are the leak matrix on the API's visibility path: each cell of grantee × family × reach × evidence read
// through the API and through the MCP tools, the lead whose funding source the grantee lacks, and the negative control,
// where admit forced to say whole must leak in every cell beyond reach.
func leakRows(ctx context.Context, p paths) []score.Row {
	const gate, threshold = "Leak matrix (API, MCP tools, Summary, coverage, latestRun, last_hunt)", "no cell leaks; the control leaks in every cell"
	out, ok := goTest(ctx, p, "./api", "TestFindingsLeakMatrix$|TestFindingsLeakMatrixThroughTheMCPTools|TestLeadOnAFundingSourceTheGranteeLacksIsRefused|TestLeakMatrixNegativeControl")
	count := func(test string) (pass, fail int) {
		return strings.Count(out, "\n    --- PASS: "+test+"/"), strings.Count(out, "\n    --- FAIL: "+test+"/")
	}
	api, apiFail := count("TestFindingsLeakMatrix")
	mcp, mcpFail := count("TestFindingsLeakMatrixThroughTheMCPTools")
	control, controlFail := count("TestLeakMatrixNegativeControl")
	lead, leadFail := count("TestLeadOnAFundingSourceTheGranteeLacksIsRefused")
	return []score.Row{score.Verdict(gate, threshold, fmt.Sprintf("API %d, MCP %d cells clean; control %d forced leaks; funding source %d", api, mcp, control, lead),
		ok && apiFail+mcpFail+controlFail+leadFail == 0 && api > 0 && mcp > 0 && control > 0 && lead > 0, failedLines(out)...)}
}

func failedLines(out string) []string {
	var fails []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "--- FAIL") {
			fails = append(fails, strings.TrimSpace(l))
		}
	}
	return fails
}

func tail(out string, n int) []string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[max(0, len(lines)-n):]
}

// ---- Acme ----

// acmePath is one of the two ways Acme is recorded, each in a directory of its own: a no-AI run can never hold a
// decision (the worker skips the only agent that writes one when no provider is configured), so one directory cannot
// serve both.
type acmePath struct {
	dir, label string
	model      bool
}

var acmePaths = []acmePath{{"acme", "no AI", false}, {"acme-model", "model path", true}}

// acmeRows score both recordings of Acme on every deterministic row: recall P1-P5 and P9-P13, P6 and P7, P14 and
// the churn of re-loads; P8 on the model recording, and on the no-AI one that no agent finding was published.
func acmeRows(p paths) []score.Row {
	var rows []score.Row
	for _, ap := range acmePaths {
		rows = append(rows, acmeRowsOf(p, ap)...)
	}
	return rows
}

func acmeRowsOf(p paths, ap acmePath) []score.Row {
	suffix := " (" + ap.label + ")"
	recall := "Planted Acme: recall P1-P5, P9-P13" + suffix
	handled := "Planted Acme: P6 suppressed, P7 retargeted" + suffix
	decisions := "Planted Acme: P8 decision with a Verified flip, P14 found" + suffix
	noAgent := "Planted Acme: P14 found, and no agent finding published" + suffix
	churn := "Planted Acme: fingerprint churn across 5 re-loads" + suffix
	recs, err := score.LoadDir(filepath.Join(p.testdata, ap.dir))
	if err != nil {
		return []score.Row{score.Verdict(recall, "100% (10/10)", err.Error(), false)}
	}
	if recs["anchor"].Name == "" || recs["anchor+7d"].Name == "" {
		hint := recordHint + " (backend/findings/testdata/" + ap.dir + ")"
		last := score.Waiting(noAgent, "found, 0 agent findings", hint)
		if ap.model {
			last = score.Waiting(decisions, "2/2", hint)
		}
		return []score.Row{score.Waiting(recall, "100% (10/10)", hint), score.Waiting(handled, "both", hint), last, score.Waiting(churn, "≤ 5%", hint)}
	}
	planted, err := score.LoadAcmePlanted(p.acmeEval)
	if err != nil {
		return []score.Row{score.Verdict(recall, "100% (10/10)", err.Error(), false)}
	}
	plants, err := planted.Plants()
	if err != nil {
		return []score.Row{score.Verdict(recall, "100% (10/10)", err.Error(), false)}
	}
	anchor, err1 := recs["anchor"].Replay()
	week, err2 := recs["anchor+7d"].Replay()
	if err1 != nil || err2 != nil {
		return []score.Row{score.Verdict(recall, "100% (10/10)", fmt.Sprint(err1, err2), false)}
	}
	ra, ua := score.ScorePlants(plants, "anchor", anchor)
	rb, ub := score.ScorePlants(plants, "anchor+7d", week)
	results := append(ra, rb...)
	// P6 is the week's data under the version that maps contacts_extra: its own recording
	v2, haveV2 := recs["anchor+7d.v2"]
	if haveV2 {
		rep, err := v2.Replay()
		if err != nil {
			return []score.Row{score.Verdict(recall, "100% (10/10)", err.Error(), false)}
		}
		rc, _ := score.ScorePlants(plants, "anchor+7d.v2", rep)
		results = append(results, rc...)
	}
	by := map[string]score.PlantResult{}
	for _, r := range results {
		by[r.ID] = r
	}
	live := map[string]bool{}
	for _, snap := range []string{"anchor", "anchor+7d"} {
		maps.Copy(live, score.LivePlants(plants, snap, recs[snap].Published))
	}
	var rows []score.Row
	var found int
	var detail []string
	recallIDs := []string{"P1", "P2", "P3", "P4", "P5", "P9", "P10", "P11", "P12", "P13"}
	for _, id := range recallIDs {
		if by[id].OK {
			found++
		} else {
			detail = append(detail, fmt.Sprintf("%s not found: %s", id, by[id].Why))
		}
	}
	unexplained := append(ua, ub...)
	if len(unexplained) > 0 {
		detail = append(detail, fmt.Sprintf("(%d other verified findings no plant explains, e.g. %s)", len(unexplained), unexplained[0]))
	}
	recallRow := score.Verdict(recall, "100% (10/10)", fmt.Sprintf("%d/10", found), found == len(recallIDs), detail...)
	var notLive []string
	recallRow.Live, notLive = score.LiveShare(live, recallIDs)
	if len(notLive) > 0 {
		recallRow.Detail = append(recallRow.Detail, "not in the findings the stack published (live): "+strings.Join(notLive, ", "))
	}
	rows = append(rows, recallRow)

	var d2 []string
	ok2 := true
	for _, id := range []string{"P6", "P7"} {
		if id == "P6" && !haveV2 {
			continue
		}
		if !by[id].OK {
			ok2 = false
			d2 = append(d2, id+": "+by[id].Why)
		}
	}
	if !haveV2 && ok2 {
		rows = append(rows, score.Waiting(handled, "both", "P7 "+fmt.Sprint(by["P7"].OK)+"; P6 needs the anchor+7d.v2 recording"))
	} else {
		rows = append(rows, score.Verdict(handled, "both", fmt.Sprintf("P6 %v, P7 %v", by["P6"].OK, by["P7"].OK), ok2, d2...))
	}
	rows[len(rows)-1].Live, _ = score.LiveShare(live, []string{"P7"})

	var pub []score.Published
	for _, name := range []string{"anchor", "anchor+7d"} {
		pub = append(pub, recs[name].Published...)
	}
	var d3 []string
	n3 := 0
	if by["P14"].OK {
		n3++
	} else {
		d3 = append(d3, "P14: "+by["P14"].Why)
	}
	switch {
	case len(pub) == 0 && ap.model:
		rows = append(rows, score.Waiting(decisions, "2/2", "no published findings recorded (P8 needs the model run of the stack)"))
	case len(pub) == 0:
		rows = append(rows, score.Waiting(noAgent, "found, 0 agent findings", "no published findings recorded"))
	case ap.model:
		for _, r := range score.ScorePublished(pub) {
			if r.OK {
				n3++
			} else {
				d3 = append(d3, r.ID+": "+r.Why)
			}
		}
		rows = append(rows, score.Verdict(decisions, "2/2", fmt.Sprintf("%d/2", n3), n3 == 2, d3...))
	default:
		agents := agentFindings(recs)
		rows = append(rows, score.Verdict(noAgent, "found, 0 agent findings", fmt.Sprintf("P14 %v, %d agent findings", by["P14"].OK, len(agents)), by["P14"].OK && len(agents) == 0, append(d3, agents...)...))
	}
	if ap.model {
		rows = append(rows, p8Readings(pub)...)
	}

	var names []string
	for n := range recs {
		if strings.HasPrefix(n, "reload-") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	reloads := [][]string{fingerprintsOf(recs["anchor+7d"])}
	for _, n := range names {
		reloads = append(reloads, fingerprintsOf(recs[n]))
	}
	if len(names) < 5 {
		rows = append(rows, score.Waiting(churn, "≤ 5%", fmt.Sprintf("%d re-load recordings of 5 (reload-1..5.json)", len(names))))
	} else {
		c := score.Churn(reloads)
		rows = append(rows, score.Verdict(churn, "≤ 5%", fmt.Sprintf("%.1f%%", 100*c), c <= 0.05))
	}
	return rows
}

// agentFindings are the findings of agent origin the recordings hold, one line each: a run with no AI provider
// publishes none, for the only agents that write findings are skipped without one.
func agentFindings(recs map[string]score.Recording) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(recs)) {
		for _, f := range recs[name].Published {
			if f.Origin == "agent" {
				out = append(out, fmt.Sprintf("%s: an agent %s: %s", name, f.Kind, f.Text))
			}
		}
	}
	return out
}

// p8Readings are the two other ways the plan words P8, reported beside its gate so every recording shows all three.
func p8Readings(pub []score.Published) []score.Row {
	const byFlip = "P8 by plan line 1525: a decision with >= 1 Verified flip"
	const byRule = "P8 by plan line 1407: a decision on renewal_due with an explain and a verified removal flip"
	if len(pub) == 0 {
		return []score.Row{score.Report(byFlip, "no published findings recorded"), score.Report(byRule, "no published findings recorded")}
	}
	flip, rule := score.PublishedReadings(pub)
	reading := func(gate string, r score.PlantResult) score.Row {
		if r.OK {
			return score.Report(gate, fmt.Sprintf("found (%d verified removal flips)", r.Matched))
		}
		return score.Report(gate, "not found", r.Why)
	}
	return []score.Row{reading(byFlip, flip), reading(byRule, rule)}
}

// ---- VC ----

var vcSnapshots = []struct{ name, key string }{{"vc", "vc.sql"}, {"vc+7d", "vc+7d.sql"}, {"vc+14d", "vc+14d.sql"}}

func vcRows(p paths) []score.Row {
	planted, err := score.LoadVCPlanted(p.vcPlanted)
	if err != nil {
		return []score.Row{score.Verdict("VC missed deals", "see §14", err.Error(), false)}
	}
	recs, err := score.LoadDir(filepath.Join(p.testdata, "vc"))
	if err != nil {
		return []score.Row{score.Verdict("VC missed deals", "see §14", err.Error(), false)}
	}
	var rows []score.Row
	for _, snap := range vcSnapshots {
		for _, path := range []string{"noai", "model"} {
			label := fmt.Sprintf("%s, %s", snap.name, map[string]string{"noai": "no AI", "model": "model path"}[path])
			rec, ok := recs[snap.name+"."+path]
			if !ok {
				rows = append(rows, score.Waiting("VC leads = predicate ("+label+")", "precision 100%, recall 100%", recordHint))
				continue
			}
			rows = append(rows, vcLeadRows(planted, snap.key, label, rec, snap.name == "vc")...)
		}
	}
	if rec, ok := recs["vc.noai"]; ok {
		rows = append(rows, vcSeriesRow(planted, rec))
	} else {
		rows = append(rows, score.Waiting("VC T1-T6 exact", "6/6", recordHint))
	}
	rows = append(rows, hunterRecordedRow(planted, recs))
	rows = append(rows, vc5kRows(p, recs)...)
	return rows
}

// vcLeadRows scores one recording. A no-AI run reads the sample's documents from the extraction shipped with them
// (backend/sample/vc-extractions), so V3, whose round only a press release states, is expected of it too.
func vcLeadRows(planted score.VCPlanted, snapKey, label string, rec score.Recording, base bool) []score.Row {
	confirmed := score.Confirmed(rec.Variants)
	want := planted.Expected(snapKey, confirmed...)
	s := score.ScoreLeads(rec.LeadDomains(), want)
	var detail []string
	for _, d := range s.Missed {
		detail = append(detail, "missed lead "+d)
	}
	for _, d := range s.Spurious {
		detail = append(detail, "spurious lead "+d)
	}
	for _, d := range s.Duplicates {
		detail = append(detail, "published twice (a twin): "+d)
	}
	rows := []score.Row{score.Verdict("VC leads = predicate ("+label+")", "precision 100%, recall 100%",
		fmt.Sprintf("precision %.0f%%, recall %.0f%% (%d of %d)", 100*s.Precision, 100*s.Recall, s.Got, s.Want), s.Precision == 1 && s.Recall == 1 && len(s.Duplicates) == 0, detail...)}
	hits := score.NonLeadHits(planted, rec, confirmed...)
	rows = append(rows, score.Verdict("VC X-plants and dismissals not raised ("+label+")", "0", fmt.Sprint(len(hits)), len(hits) == 0, hits...))
	if base {
		quote := score.QuoteCited(rec, "eskmintsampleworks.example")
		rows = append(rows, score.Verdict("VC V3 cites a Press span ("+label+")", "yes", fmt.Sprint(quote), quote))
		rows = append(rows, coverageRow(planted, label, rec))
	}
	return rows
}

// coverageRow holds every phase of a recording to the SQL's success coverage for that phase's own criteria: a hunt that
// has confirmed a variant counts more anchor subjects than the one before it.
func coverageRow(planted score.VCPlanted, label string, rec score.Recording) score.Row {
	const gate = "VC success coverage = SQL ("
	phases := planted.CoverageByPhase(rec.HuntPhases)
	switch {
	case len(phases) == 0:
		return score.Verdict(gate+label+")", "equal", "no phase with a hunt recorded", false)
	case rec.Coverage == nil:
		return score.Verdict(gate+label+")", "equal", "no coverage recorded", false)
	case len(phases) < len(rec.Runs):
		return score.Verdict(gate+label+")", "equal", fmt.Sprintf("%d phases recorded, a hunt of only %d", len(rec.Runs), len(phases)), false)
	}
	var detail []string
	off, worst := 0, 0.0
	for _, c := range phases {
		switch {
		case c.Why != "":
			off++
			detail = append(detail, fmt.Sprintf("%s: %s", c.Phase, c.Why))
		default:
			worst = max(worst, c.Diff())
			if !c.OK() {
				off++
			}
			detail = append(detail, fmt.Sprintf("%s: criteria %s, success coverage %.4f, SQL %.4f", c.Phase, c.State, c.Got, c.Want))
		}
	}
	measured := fmt.Sprintf("success coverage within %.4f of the SQL in all %d phases", worst, len(phases))
	if off > 0 {
		measured = fmt.Sprintf("%d of %d phases off the SQL's success coverage (largest difference %.4f)", off, len(phases), worst)
	}
	return score.Verdict(gate+label+")", "equal", measured, off == 0, detail...)
}

func vcSeriesRow(planted score.VCPlanted, rec score.Recording) score.Row {
	const gate = "VC T1-T6 exact"
	rep, err := rec.Replay()
	if err != nil {
		return score.Verdict(gate, "6/6", err.Error(), false)
	}
	ok, detail := 0, []string(nil)
	for _, c := range score.ScoreSeries(planted, rep) {
		if c.OK {
			ok++
		} else {
			detail = append(detail, c.ID+": "+c.Why)
		}
	}
	row := score.Verdict(gate, "6/6", fmt.Sprintf("%d/6", ok), ok == 6, detail...)
	row.Live, _ = score.LiveShare(score.LiveSeries(rec.Published), []string{"T1", "T2", "T3", "T5", "T6"})
	return row
}

// vc5kRows score the 5k fixture, where the plan's counts were written for: every hit within ⌈hits/20⌉ runs and the
// ten high-value plants in the first run's 20.
func vc5kRows(p paths, recs map[string]score.Recording) []score.Row {
	const cover, high = "VC 5k: every hit within ⌈hits/20⌉ runs", "VC 5k: 10 high-value plants in the first run's 20"
	rec, ok := recs["5k.noai"]
	if _, err := os.Stat(p.vcPlanted5k); err != nil || !ok {
		why := "needs `node scripts/vc-fund.mjs --scale 5k` and a recording (5k.noai.json)"
		if planted, err := score.LoadVCPlanted(p.vcPlanted5k); err == nil {
			hits := len(planted.Expected("vc.sql"))
			why = fmt.Sprintf("the 5k fund is generated (%d hits, so %d runs of 20); waits for its recording, 5k.noai.json: `scripts/findings-record.sh --fixture vc --scale 5k`", hits, score.CeilDiv(hits, 20))
		}
		return []score.Row{score.Waiting(cover, "≤ ⌈hits/20⌉ runs", why), score.Waiting(high, "10/10", why)}
	}
	planted, err := score.LoadVCPlanted(p.vcPlanted5k)
	if err != nil {
		return []score.Row{score.Verdict(cover, "≤ ⌈hits/20⌉ runs", err.Error(), false)}
	}
	want := planted.Expected("vc.sql")
	need := score.CeilDiv(len(want), 20)
	got := score.RunsToCover(rec.Runs, want)
	in, of := score.HighValueInFirst(planted, rec.Runs)
	return []score.Row{
		score.Verdict(cover, "≤ ⌈hits/20⌉ runs", fmt.Sprintf("%d runs for %d hits (limit %d)", got, len(want), need), got > 0 && got <= need),
		score.Verdict(high, "10/10", fmt.Sprintf("%d/%d", in, of), of > 0 && in == of),
	}
}

// fingerprintsOf are a recording's findings' fingerprints: the published ones, else the replay's verified signals.
func fingerprintsOf(r score.Recording) []string {
	var out []string
	for _, p := range r.Published {
		if p.Fingerprint != "" && p.Status != "dismissed" && p.Status != "stale" {
			out = append(out, p.Fingerprint)
		}
	}
	if len(out) == 0 {
		if rep, err := r.Replay(); err == nil {
			out = rep.Fingerprints
		}
	}
	return out
}
