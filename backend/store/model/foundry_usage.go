package model

import "time"

// FoundryUsageDayTask is a task whose spend Foundry keeps with its time, so
// a month of it splits by day (FoundryUsageDay).
type FoundryUsageDayTask string

const (
	// FoundryUsageDayLoads is loads' and extracts' spend, by the day each
	// job was created, as the graph budget counts it.
	FoundryUsageDayLoads FoundryUsageDayTask = "loads"
	// FoundryUsageDayQuestions is questions' spend, by the day each was
	// charged, as the questions budget counts it; reservations left out.
	FoundryUsageDayQuestions FoundryUsageDayTask = "questions"
)

// FoundryUsageDay is what one task spent on one UTC day.
type FoundryUsageDay struct {
	// Day is the day's first instant, 00:00 UTC.
	Day       time.Time
	Task      FoundryUsageDayTask
	USDMicros int64
}
