package directory

import "time"

// SetEmptyWait shortens DeleteWorkspace's wait for a live sync, until the
// func it returns puts it back.
func SetEmptyWait(d time.Duration) func() {
	was := emptyWait
	emptyWait = d
	return func() { emptyWait = was }
}
