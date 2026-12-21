package gwell

import "errors"

// errDetectPanic is a detect probe that panicked.
var errDetectPanic = errors.New("detect probe panicked")

// closeNow closes the session after a panic in one of its goroutines,
// so Run returns and the caller can connect again.
func (s *Session) closeNow() { _ = s.Close() }
