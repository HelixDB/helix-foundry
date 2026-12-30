package connector

import "context"

// Staging is told of the rows a read keeps aside, on disk or in memory, and
// only later writes to its tables' writers (WithStaging).
type Staging interface {
	// Staged notes that the source gave a row the read keeps aside, whatever
	// becomes of it: one it later drops, merges into a newer revision or
	// leaves out with its table was read from the source all the same.
	Staged()
	// Replay runs write, which writes rows already noted, or ones an earlier
	// read stored, so that they aren't noted now, and returns its error.
	Replay(write func() error) error
}

type stagingKey struct{}

// WithStaging has a read under ctx tell s of the rows it stages.
func WithStaging(ctx context.Context, s Staging) context.Context {
	return context.WithValue(ctx, stagingKey{}, s)
}

// stagingOf is the Staging of ctx, or one that notes nothing.
func stagingOf(ctx context.Context) Staging {
	if s, ok := ctx.Value(stagingKey{}).(Staging); ok {
		return s
	}
	return unnoted{}
}

// unnoted is the Staging of a read no one follows.
type unnoted struct{}

func (unnoted) Staged() {}

func (unnoted) Replay(write func() error) error { return write() }
