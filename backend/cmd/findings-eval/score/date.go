package score

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// dateOperand is the value of a condition on a date or datetime prop, as the engine reads it (extraction's
// typed::value): a day, or today plus a signed number of days. Nothing else is an operand; it is parsed once.
type dateOperand interface {
	// text is the operand as the fixture's stored values compare with it, as of today: a day for a date prop, that
	// day's midnight UTC for a datetime prop.
	text(today findings.Day, datetime bool) string
	isDateOperand()
}

// absoluteDay is an ISO day (2026-03-14).
type absoluteDay string

// todayPlus is `today`, `today-30d` or `today+7d`: days from the day the engine is asked on.
type todayPlus int

func (d absoluteDay) text(_ findings.Day, _ bool) string { return string(d) }
func (n todayPlus) text(today findings.Day, datetime bool) string {
	day := today.Add(int(n)).String()
	if datetime {
		return day + "T00:00:00Z"
	}
	return day
}
func (absoluteDay) isDateOperand() {}
func (todayPlus) isDateOperand()   {}

// parseDateOperand reads a condition's value of a date prop. Anything but an ISO day, `today`, `today-Nd` or
// `today+Nd` (N digits only, no other unit) is refused with an error that names it.
//
//	parseDateOperand("today-180d") // todayPlus(-180)
//	parseDateOperand("2026-03-14") // absoluteDay("2026-03-14")
func parseDateOperand(v any) (dateOperand, error) {
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("%v is not a day: send an ISO day (\"2026-03-14\"), or \"today\" or \"today-30d\"", v)
	}
	if rest, ok := strings.CutPrefix(s, "today"); ok {
		if rest == "" {
			return todayPlus(0), nil
		}
		digits, hasD := strings.CutSuffix(rest[1:], "d")
		n, err := strconv.ParseUint(digits, 10, 32)
		if sign := rest[:1]; err != nil || !hasD || sign != "+" && sign != "-" {
			return nil, fmt.Errorf("%q is not a day: after today only +Nd or -Nd (days) are read", s)
		}
		if rest[0] == '-' {
			return todayPlus(-int(n)), nil
		}
		return todayPlus(n), nil
	}
	if _, err := time.Parse(time.DateOnly, s); err != nil {
		return nil, fmt.Errorf("%q is not a day: send an ISO day (\"2026-03-14\"), or \"today\" or \"today-30d\"", s)
	}
	return absoluteDay(s), nil
}
