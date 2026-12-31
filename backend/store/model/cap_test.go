package model

import (
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// 30 questions an hour: the 30th is asked, the 31st isn't. An install with
// no cap takes either.
func ExampleCap() {
	hour := Cap(30)
	fmt.Println(hour.Allows(29+1), hour.Allows(30+1), hour.Left(12), *hour.Limit())
	fmt.Println(NoCap.Allows(30+1), NoCap.Limit())
	// Output:
	// true false 18 30
	// true <nil>
}

func TestCap(t *testing.T) {
	var unset Cap
	assert.False(t, unset.Allows(1), "a cap nobody set allows nothing")
	assert.True(t, unset.Allows(0), "but nothing itself")
	assert.Zero(t, unset.Left(0))
	assert.EqualValues(t, 0, *unset.Limit(), "0 is a limit, not the lack of one")

	assert.True(t, Cap(5).Allows(4))
	assert.True(t, Cap(5).Allows(5), "exactly at the cap")
	assert.False(t, Cap(5).Allows(6), "one past it")
	assert.False(t, Cap(5).Allows(math.MaxInt64))
	assert.EqualValues(t, 1, Cap(5).Left(4))
	assert.EqualValues(t, 0, Cap(5).Left(5))
	assert.EqualValues(t, -2, Cap(5).Left(7), "past the cap nothing is left")

	assert.True(t, NoCap.Allows(math.MaxInt64))
	assert.EqualValues(t, math.MaxInt64, NoCap.Left(0))
	assert.EqualValues(t, math.MaxInt64, NoCap.Left(math.MaxInt64), "whatever was spent")
	assert.Nil(t, NoCap.Limit(), "a client never reads -1")

	// No other negative is no cap: such a value refuses, as 0 does.
	assert.False(t, Cap(-2).Allows(1))
}

// Work no person started stops a job's worth short of the month, and never at
// a month that has no cap, or reads as having none.
func TestFoundryGraphBudgetCapFor(t *testing.T) {
	person := "user-1"
	none := FoundryGraphBudget{CapMicros: NoCap, ReserveMicros: 10_000_000}
	assert.Equal(t, NoCap, none.CapFor(nil))
	assert.Equal(t, NoCap, none.CapFor(&person))
	// A reserve one past the cap would leave -1.
	small := FoundryGraphBudget{CapMicros: 9_999_999, ReserveMicros: 10_000_000}
	assert.Equal(t, Cap(0), small.CapFor(nil))
	assert.Equal(t, Cap(9_999_999), small.CapFor(&person))
}
