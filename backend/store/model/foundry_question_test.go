package model

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestFoundryQuestionLimitsHeldByMoney(t *testing.T) {
	ctx := context.Background()
	asked := 0
	limits := func(free bool, err error) FoundryQuestionLimits {
		return FoundryQuestionLimits{Unmetered: func(context.Context, string) (bool, error) {
			asked++
			return free, err
		}}
	}
	cases := []struct {
		name   string
		limits FoundryQuestionLimits
		over   bool
		want   bool
		asks   int
	}{
		{"within the cap asks nothing", limits(false, nil), false, false, 0},
		{"over without a callback holds", FoundryQuestionLimits{}, true, true, 0},
		{"over on a priced model holds", limits(false, nil), true, true, 1},
		{"over on a free model holds nothing", limits(true, nil), true, false, 1},
		{"a failed read holds as metered", limits(true, errors.New("down")), true, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			asked = 0
			if got := tc.limits.HeldByMoney(ctx, "ws", tc.over); got != tc.want || asked != tc.asks {
				t.Fatalf("held %v after %d reads, want %v after %d", got, asked, tc.want, tc.asks)
			}
		})
	}
}

func ExampleNewQuestionGrade() {
	g, err := NewQuestionGrade(4)
	fmt.Println(g.Int(), err)
	_, err = NewQuestionGrade(6)
	fmt.Println(err)
	// Output:
	// 4 <nil>
	// a rating is 1 to 5, not 6
}

func ExampleParseFoundryQuestionOrigin() {
	o, err := ParseFoundryQuestionOrigin("founder")
	fmt.Println(o == FoundryQuestionOriginFounder, o, err)
	_, err = ParseFoundryQuestionOrigin("slack")
	fmt.Println(err)
	// Output:
	// true founder <nil>
	// unknown foundry question origin "slack"
}

// Every origin reads back as itself from its column's value, the zero value
// is unknown, and a value past the set names itself without parsing.
func TestFoundryQuestionOrigin(t *testing.T) {
	if FoundryQuestionOrigin(0) != FoundryQuestionOriginUnknown {
		t.Fatal("the zero origin isn't unknown")
	}
	seen := map[string]bool{}
	for o := FoundryQuestionOriginUnknown; o <= FoundryQuestionOriginAutomation; o++ {
		got, err := ParseFoundryQuestionOrigin(o.String())
		if err != nil || got != o || seen[o.String()] || len(o.String()) > 16 {
			t.Errorf("origin %d: %q parses as %v, %v", o, o, got, err)
		}
		seen[o.String()] = true
	}
	past := FoundryQuestionOriginAutomation + 1
	if _, err := ParseFoundryQuestionOrigin(past.String()); err == nil || past.String() != "FoundryQuestionOrigin(6)" {
		t.Errorf("an origin past the set: %q, %v", past, err)
	}
	if _, err := ParseFoundryQuestionOrigin(""); err == nil {
		t.Error("an empty origin parsed")
	}
}

func TestNewQuestionGrade(t *testing.T) {
	for n := int32(-1); n <= 7; n++ {
		g, err := NewQuestionGrade(n)
		if valid := n >= 1 && n <= 5; valid != (err == nil) || valid && g.Int() != n || !valid && g != (QuestionGrade{}) {
			t.Errorf("NewQuestionGrade(%d) = %v, %v", n, g, err)
		}
	}
}

func TestRateable(t *testing.T) {
	want := map[FoundryQuestionStatus]bool{
		FoundryQuestionQueued: false, FoundryQuestionRunning: false, FoundryQuestionAnswered: true,
		FoundryQuestionCannotAnswer: true, FoundryQuestionFailed: false, FoundryQuestionCancelled: false,
	}
	for status, rateable := range want {
		if status.Rateable() != rateable {
			t.Errorf("%s.Rateable() = %v", status, !rateable)
		}
	}
}
