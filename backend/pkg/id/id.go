package id

import (
	"crypto/rand"
	"fmt"
	"os"
	"time"

	"github.com/oklog/ulid/v2"
)

// New returns a fresh monotonic ULID as a string.
func New() string {
	entropy := ulid.Monotonic(rand.Reader, 0)
	id, _ := ulid.New(ulid.Timestamp(time.Now()), entropy)
	return id.String()
}

// Floor returns the least ULID of t's millisecond: every id minted at or
// after t sorts at or above it, and every id minted before t below it, so it
// bounds a range of ids by time. A time before the Unix epoch floors to the
// least ULID, and one past the ULID's range (the year 10889) to the greatest
// time a ULID holds.
func Floor(t time.Time) string {
	var u ulid.ULID
	ms := t.UnixMilli()
	switch {
	case ms < 0:
		ms = 0
	case uint64(ms) > ulid.MaxTime():
		ms = int64(ulid.MaxTime())
	}
	if err := u.SetTime(uint64(ms)); err != nil {
		panic(err) // ms is within the ULID's range
	}
	return u.String()
}

// NewWorkerID returns host:pid, identifying this process.
func NewWorkerID() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s:%d", host, os.Getpid())
}
