package model

import (
	"context"
	"errors"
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
