package recording

import "errors"

// errRecorderPanic is an ffmpeg wait that panicked.
var errRecorderPanic = errors.New("recorder wait panicked")
