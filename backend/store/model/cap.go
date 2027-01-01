package model

import "math"

// Cap is the most of something a workspace may have, start or spend: a count,
// or millionths of a US dollar. Its zero value allows nothing, so a cap nobody
// set refuses; only NoCap allows any amount, which only a self-hosted install
// may be configured with (config.Config.Validate).
type Cap int64

// NoCap is no cap at all, -1 in the configuration.
const NoCap Cap = -1

// Allows reports whether n in all is within the cap.
func (c Cap) Allows(n int64) bool { return c == NoCap || n <= int64(c) }

// Left is what is left once spent is spent, 0 or less when nothing is:
// math.MaxInt64 with no cap, whatever was spent.
func (c Cap) Left(spent int64) int64 {
	if c == NoCap {
		return math.MaxInt64
	}
	return int64(c) - spent
}

// Limit is the cap for an optional API field: nil with no cap, so a client
// never reads -1.
func (c Cap) Limit() *int64 {
	if c == NoCap {
		return nil
	}
	n := int64(c)
	return &n
}
