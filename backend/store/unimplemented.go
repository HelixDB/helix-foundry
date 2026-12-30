package store

// Unimplemented is a Store whose every method panics. Tests embed it and
// override only the methods they exercise, like the proto
// Unimplemented*Server pattern.
//
// Its Store is nil, so a call to a method a test didn't override is a nil
// dereference: the panic's stack trace names the method. It needs no edit
// when Store gains or loses a method.
type Unimplemented struct{ Store }

var _ Store = Unimplemented{}
