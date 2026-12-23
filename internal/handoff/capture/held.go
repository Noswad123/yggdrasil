package capture

import "errors"

// ErrState indicates a nil, unopened or closed held root.
var ErrState = errors.New("source held root is not open")
