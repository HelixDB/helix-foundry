package findings

import (
	"fmt"
	"strings"
)

// threshold is a named constant claims compare against: the value it opens a finding at,
// and whether keeping an open one needs only half of it (hysteresis).
type threshold struct {
	open float64
	half bool
}

// thresholds is every constant a detector's or an agent's claim may hold, by name.
// A claim's Const must carry one of these names with exactly its value (the gate's check),
// so no number in a claim comes from anywhere else. Values are §5's.
var thresholds = map[string]threshold{
	"zero":       {0, false},
	"one":        {1, false},
	"half":       {0.5, false},
	"n_min":      {NMin, false},     // no statistic below 30 observations
	"group_min":  {GroupMin, false}, // a smaller group is pooled as "other"
	"alpha_keep": {AlphaKeep, false},
	// a notebook hypothesis is promoted at one look's level, and an emerging finding stays while it holds at twice the promotion level
	"alpha_checkpoint": {AlphaCheckpoint, false},
	"alpha_recheck":    {2 * AlphaPromote, false},
	"z_keep":           {2, false},

	"volume.rel":     {0.2, true},
	"volume.abs":     {10, true},
	"volume.k":       {3, false},
	"breaks.share":   {0.05, true},
	"breaks.count":   {5, true},
	"breaks.rel":     {0.10, true},
	"breaks.delta":   {5, true},
	"mix.tv":         {0.10, true},
	"mix.shift":      {0.10, true},
	"mix.n":          {100, false},
	"trend.count":    {5, false},
	"fresh.days":     {30, false},
	"coverage.share": {0.2, true},
	"coverage.count": {10, true},
	"flags.share":    {0.1, true},
	"flags.count":    {5, true},
	"conc.top1":      {0.30, true},
	"conc.top5":      {0.70, true},
	"conc.groups":    {10, false},
	"conc.shift":     {0.10, true},
	"outlier.z":      {4, true},
	"outlier.groups": {3, false},
	"cycle.rel":      {0.25, true},
	"cycle.days":     {2, true},
	"hub.top1":       {0.20, true},
	"hub.groups":     {20, false},
	"hub.shift":      {0.10, true},
	"gap.share":      {0.1, true},
	"gap.count":      {10, true},
	"cohort.pp":      {10, true},
	"long.slope":     {0.10, true},
	"long.floor":     {10, true},
	"long.change":    {0.20, true},
	"project.min":    {MinProjectPoints, false},
	"bulk.share":     {0.05, false},
	"bulk.count":     {20, false},
	"miss.leads":     {5, false},
	"miss.ratio":     {1, false},
	"emerging.min":   {14, false},
	// a recent departure is confirmed by three buckets that completed after it
	"emerging.buckets": {3, false},
	"season.band":      {0.10, false},
	"confound.share":   {0.80, false},
}

// ConstValue is the value a named constant must hold in a run that made m tests (the
// family-wise z and alpha move with it). A name ending in ".keep" is the hysteresis half.
func ConstValue(name string, m int) (Num, bool) {
	m = min(max(m, 1), 65535)
	switch name {
	case "z_open":
		return NumFloat(ZOpen(uint16(m))), true
	case "alpha_open":
		return NumFloat(0.01 / float64(m)), true
	}
	base, keep := strings.CutSuffix(name, ".keep")
	t, ok := thresholds[base]
	if !ok || (keep && !t.half) {
		return Num{}, false
	}
	if keep {
		return NumFloat(t.open / 2), true
	}
	return NumFloat(t.open), true
}

// Thresholds hands out constants for one strength and one run's test count.
type Thresholds struct {
	Strength Strength
	M        int
}

// C is the named constant at this strength: opening values for Opens, the lower
// keeping values for Keeps. An unknown name is a bug in a detector and panics.
func (t Thresholds) C(name string) Const {
	if name == "z_open" || name == "alpha_open" {
		if _, keeps := t.Strength.(Keeps); keeps {
			name = map[string]string{"z_open": "z_keep", "alpha_open": "alpha_keep"}[name]
		}
	} else if _, keeps := t.Strength.(Keeps); keeps && thresholds[name].half {
		name += ".keep"
	}
	v, ok := ConstValue(name, t.M)
	if !ok {
		panic(fmt.Sprintf("findings: unknown threshold %q", name))
	}
	return Const{Name: name, V: v}
}
