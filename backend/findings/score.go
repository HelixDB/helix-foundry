package findings

import (
	"encoding/json"
	"math"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Scores are the four factors of a finding's score, each in [0,1], and their
// product. Open leads are ranked for caps on Score without Novelty (Ranked).
type Scores struct {
	Relevance, Magnitude, Confidence, Novelty float64
}

// Value is relevance × magnitude × confidence × novelty.
func (s Scores) Value() float64 { return s.Relevance * s.Magnitude * s.Confidence * s.Novelty }

// Ranked is the score without novelty: what caps and CrowdedOut rank open findings by,
// so a quiet old finding is not crowded out by a loud new one only for being old.
func (s Scores) Ranked() float64 { return s.Relevance * s.Magnitude * s.Confidence }

// Prior is what a finding's row held when it was last seen.
type Prior struct{ Magnitude float64 }

// ScoreCtx is what scoring needs besides the candidate.
type ScoreCtx struct {
	Goals   []Goal
	AskedOn Day
	// Prior is the finding's stored row; nil for a new or resurfaced one.
	Prior *Prior
	// Dismissed says the fingerprint is dismissed and nothing reopened it.
	Dismissed bool
}

// Score scores a candidate by §3's table:
//
//   - relevance 1 if the evidence touches an active goal's metric types or props, else 0.5;
//     1 when there are no goals; a lens may raise it, never lower it; leads 1;
//   - magnitude: the candidate's, by its family's rule (the Mag* functions);
//   - confidence: min(1, log10(n)/3) over the smallest MinSupport; ×0.5 if time-dependent;
//     ×0.7 if a source filling its types last synced over 7 days before it was asked; ×0.5
//     if challenged; ×0.5 if unseasoned; an emerging finding's is min(1, new points/20); a
//     lead's starts at 1, ×0.7 if documents alone back it, ×0.7 for a month or year date,
//     ×0.5 for an attribute success, ×0.5 if challenged;
//   - novelty 1 new, 0.6 if the magnitude moved by a quarter or more, 0.2 unchanged, 0 dismissed.
func Score(c Candidate, ctx ScoreCtx) Scores {
	s := Scores{Magnitude: clamp01(c.Magnitude), Relevance: relevance(c, ctx.Goals), Confidence: confidence(c, ctx.AskedOn)}
	switch {
	case ctx.Dismissed:
		s.Novelty = 0
	case ctx.Prior == nil:
		s.Novelty = 1
	case ctx.Prior.Magnitude == 0 && c.Magnitude != 0, ctx.Prior.Magnitude != 0 && math.Abs(c.Magnitude-ctx.Prior.Magnitude)/ctx.Prior.Magnitude >= 0.25:
		s.Novelty = 0.6
	default:
		s.Novelty = 0.2
	}
	return s
}

func relevance(c Candidate, goals []Goal) float64 {
	if _, lead := c.Body.(Lead); lead {
		return 1
	}
	active := 0
	touched := false
	types, props := candidateReads(c)
	for _, g := range goals {
		m, ok := g.Kind.(Metric)
		if !ok || g.Status != GoalActive {
			continue
		}
		active++
		gt, gp := queryNames(m.Query)
		for _, t := range types {
			if gt[t] {
				touched = true
			}
		}
		for _, p := range props {
			if gp[p] {
				touched = true
			}
		}
	}
	r := 0.5
	if active == 0 || touched {
		r = 1
	}
	return math.Max(r, c.Relevance)
}

// candidateReads are the types and props the candidate's evidence reads name.
func candidateReads(c Candidate) (types, props []string) {
	for _, ev := range c.Proof.Evidence {
		t, p := queryNames(ev.Read)
		for k := range t {
			types = append(types, k)
		}
		for k := range p {
			props = append(props, k)
		}
	}
	return types, props
}

// queryNames are the type names (start.type, steps[].to) and prop names (any "prop") in a read or query.
func queryNames(raw json.RawMessage) (types, props map[string]bool) {
	types, props = map[string]bool{}, map[string]bool{}
	var visit func(key string, v any)
	visit = func(key string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				visit(k, e)
			}
		case []any:
			for _, e := range v {
				visit(key, e)
			}
		case string:
			switch key {
			case "type", "to":
				types[v] = true
			case "prop":
				props[v] = true
			}
		}
	}
	var doc any
	if json.Unmarshal(raw, &doc) == nil {
		visit("", doc)
	}
	return types, props
}

func confidence(c Candidate, asked Day) float64 {
	if _, ok := c.Body.(Lead); ok {
		conf := 1.0
		if f := c.Facts; f != nil {
			if f.DocsOnly {
				conf *= 0.7
			}
			if f.Imprecise {
				conf *= 0.7
			}
			if f.AttributeSuccess {
				conf *= 0.5
			}
		}
		if c.Challenge == model.ChallengeChallenged {
			conf *= 0.5
		}
		return conf
	}
	conf := 1.0
	switch {
	case c.NewPoints > 0:
		conf = math.Min(1, float64(c.NewPoints)/20)
	default:
		if n, ok := minSupport(c.Proof); ok {
			conf = math.Min(1, math.Log10(math.Max(n, 1))/3)
		}
	}
	if c.TimeDep {
		conf *= 0.5
	}
	for _, s := range c.Sources {
		if asked.Sub(s.Synced) > 7 {
			conf *= 0.7
			break
		}
	}
	if c.Challenge == model.ChallengeChallenged {
		conf *= 0.5
	}
	if c.Unseasoned {
		conf *= 0.5
	}
	return conf
}

// minSupport is the smallest sample a proof's MinSupport claims show.
func minSupport(p Proof) (float64, bool) {
	least, found := math.Inf(1), false
	for _, cl := range p.Claims {
		ms, ok := cl.V.(MinSupport)
		if !ok {
			continue
		}
		v, err := Resolve(ms.N, p.Evidence)
		if err != nil {
			continue
		}
		if n, ok := v.(Num); ok {
			least, found = math.Min(least, n.D.InexactFloat64()), true
		}
	}
	return least, found
}

// The magnitude rules of §3, one per family of measure.

// MagRelChange is a relative change r: 1 − exp(−|r|/0.5).
func MagRelChange(r float64) float64 { return clamp01(1 - math.Exp(-math.Abs(r)/0.5)) }

// MagPoints is a share or mix shift in percentage points: pp/50.
func MagPoints(pp float64) float64 { return clamp01(math.Abs(pp) / 50) }

// MagBreaks is n breaks: min(1, n/50).
func MagBreaks(n float64) float64 { return clamp01(n / 50) }

// MagFreshness is days behind: min(1, days/90).
func MagFreshness(days float64) float64 { return clamp01(days / 90) }

// MagOutlier is a z score: min(1, |z|/6).
func MagOutlier(z float64) float64 { return clamp01(math.Abs(z) / 6) }

// MagLongTrend is an annual relative Sen slope: min(1, |s|/0.5).
func MagLongTrend(annual float64) float64 { return clamp01(math.Abs(annual) / 0.5) }

// MagEmerging is a relative slope per 30 days: min(1, |s|/0.25).
func MagEmerging(per30 float64) float64 { return clamp01(math.Abs(per30) / 0.25) }
