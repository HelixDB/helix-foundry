package id

import (
	"crypto/rand"
	"fmt"
	"os"
	"time"
	"unicode/utf8"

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

// maxLeaseOwner keeps the owner within the lease_owner column's byte budget.
const maxLeaseOwner = 63

// NewLeaseOwner returns a lease owner for one claim by a worker: a fresh ULID
// before workerID, cut to what a row keeps. A claim fenced on it is fenced
// against the same process's other claims too, as against another process.
func NewLeaseOwner(workerID string) string {
	prefix := New() + "@"
	if start := len(prefix) + len(workerID) - maxLeaseOwner; start > 0 {
		// Keep the end of host:pid without cutting a UTF-8 rune.
		for start < len(workerID) && !utf8.RuneStart(workerID[start]) {
			start++
		}
		workerID = workerID[start:]
	}
	return prefix + workerID
}

// NewWorkerID returns host:pid, identifying this process.
func NewWorkerID() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s:%d", host, os.Getpid())
}
