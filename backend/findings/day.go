// Package findings is Foundry's decision discovery, pure: it plans nothing,
// reads nothing and calls no model. State arrives as arguments (the engine's
// recorded Read answers, stored measures, goals, dismissals) and verdicts
// come back as values, so every rule is a table-driven test over
// hand-written answers.
//
// The pipeline is Planned (the engine's catalogue) → Measure (+ history
// points) → Signal → Candidate → Gate → Finding, re-checked every run
// (Recheck). Every number, noun and entity name in a finding comes from an
// engine answer a claim cites; claims are typed and evaluated here
// (Proof.Check, Gate); text is rendered once, from templates (Rendered).
// Hunts derive leads from owner-confirmed Criteria; the notebook promotes
// hypotheses that hold out of sample to emerging findings.
package findings

import (
	"fmt"
	"time"
)

// Day is a UTC calendar day, as days since 1970-01-01. The zero Day is the
// epoch; a missing day is a *Day.
type Day int32

const secondsPerDay = 24 * 60 * 60

// DayOf is t's day in UTC.
func DayOf(t time.Time) Day {
	u := t.UTC()
	return Day(time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).Unix() / secondsPerDay)
}

// ParseDay reads a day written YYYY-MM-DD.
//
//	ParseDay("2026-10-27") // Day for 27 October 2026
//	ParseDay("2026-10")    // error
func ParseDay(s string) (Day, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil || t.Format(time.DateOnly) != s {
		return 0, fmt.Errorf("%q is not a day, YYYY-MM-DD", s)
	}
	return DayOf(t), nil
}

// MustDay is ParseDay for literals.
func MustDay(s string) Day {
	d, err := ParseDay(s)
	if err != nil {
		panic(err)
	}
	return d
}

// Time is the day's midnight UTC.
func (d Day) Time() time.Time { return time.Unix(int64(d)*secondsPerDay, 0).UTC() }

// String is YYYY-MM-DD.
func (d Day) String() string { return d.Time().Format(time.DateOnly) }

// Add is n days later (earlier if negative).
func (d Day) Add(n int) Day { return d + Day(n) }

// Sub is the days from o to d.
func (d Day) Sub(o Day) int { return int(d - o) }

// Weekday is 0 for Sunday.
func (d Day) Weekday() int { return int(d.Time().Weekday()) }

// Period is the days a date value covers, Start to End inclusive: one day
// for a day or an instant, a month or a year for a value written to that
// precision.
type Period struct{ Start, End Day }

// ParsePeriod reads a date value as the engine answers it: YYYY-MM-DD, an
// RFC 3339 instant (a one-day period, in UTC), YYYY-MM or YYYY.
//
//	ParsePeriod("2024-03")              // 2024-03-01 to 2024-03-31
//	ParsePeriod("2024-03-18T10:00:00Z") // 2024-03-18 to 2024-03-18
func ParsePeriod(s string) (Period, error) {
	switch len(s) {
	case 4:
		t, err := time.Parse("2006", s)
		if err != nil {
			break
		}
		return Period{DayOf(t), DayOf(t.AddDate(1, 0, -1))}, nil
	case 7:
		t, err := time.Parse("2006-01", s)
		if err != nil {
			break
		}
		return Period{DayOf(t), DayOf(t.AddDate(0, 1, -1))}, nil
	case 10:
		d, err := ParseDay(s)
		if err != nil {
			break
		}
		return Period{d, d}, nil
	default:
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			break
		}
		d := DayOf(t)
		return Period{d, d}, nil
	}
	return Period{}, fmt.Errorf("%q is not a date, a month, a year or an instant", s)
}

// OnDay is the period of one day.
func OnDay(d Day) Period { return Period{d, d} }

// After reports whether p lies wholly after o: Compare{p, >, o}. A month
// after a day-precise date holds only if it starts after that day, so an
// overlap is not provable.
func (p Period) After(o Period) bool { return p.Start > o.End }

// Before reports whether p lies wholly before o.
func (p Period) Before(o Period) bool { return p.End < o.Start }

// Precise reports whether p is one day.
func (p Period) Precise() bool { return p.Start == p.End }

func (p Period) String() string {
	if p.Precise() {
		return p.Start.String()
	}
	return p.Start.String() + ".." + p.End.String()
}
