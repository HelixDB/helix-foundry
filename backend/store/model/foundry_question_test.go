package model

import (
	"fmt"
	"testing"
)

func ExampleNewQuestionGrade() {
	g, err := NewQuestionGrade(4)
	fmt.Println(g.Int(), err)
	_, err = NewQuestionGrade(6)
	fmt.Println(err)
	// Output:
	// 4 <nil>
	// a rating is 1 to 5, not 6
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
