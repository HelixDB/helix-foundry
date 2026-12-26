package model

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // the zones, on a host that has none
)

// NextDailySync is the first time after after that daily, "HH:MM Area/City",
// comes round. A time the clocks skip in spring runs an hour off that day.
func NextDailySync(daily string, after time.Time) (time.Time, error) {
	clock, zone, _ := strings.Cut(daily, " ")
	at, err := time.Parse("15:04", clock)
	// "" and "Local" load too, but name no zone of the owner's.
	if err != nil || len(clock) != 5 || zone == "" || zone == "Local" {
		return time.Time{}, fmt.Errorf("%q is not HH:MM and an IANA time zone, such as \"02:30 Europe/Berlin\"", daily)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, fmt.Errorf("unknown time zone %q", zone)
	}
	y, m, d := after.In(loc).Date()
	next := time.Date(y, m, d, at.Hour(), at.Minute(), 0, 0, loc)
	for !next.After(after) {
		d++
		next = time.Date(y, m, d, at.Hour(), at.Minute(), 0, 0, loc)
	}
	return next, nil
}

// NextDailyRun is the first daily time after now that is also gap, the plan's
// or the kind's shortest interval, after lastStart, when the last sync
// started. A 24th of gap, at most an hour, is let off, so a late start or a
// spring time change doesn't skip a day.
func NextDailyRun(daily string, now time.Time, lastStart *time.Time, gap time.Duration) (time.Time, error) {
	if lastStart != nil {
		if earliest := lastStart.Add(gap - min(gap/24, time.Hour)); earliest.After(now) {
			now = earliest.Add(-time.Nanosecond)
		}
	}
	return NextDailySync(daily, now)
}
