// Package peer defines transport contracts only. It selects no backend, launches
// nothing and confers no qualification or approval. Adapters are trusted local
// dependencies; reported identity is not independent authentication.
package peer

import (
	"context"
	"io"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
)

type Identity struct {
	ID           string `json:"id"`
	HelperDigest string `json:"helper_digest"`
}
type ControlRequest struct {
	Kind string
	Root string
}
type ControlResult struct {
	Output []byte
	EOF    bool
	Exit   helper.ProcessExit
}

// Controls capture bounded output through actual EOF and observed completion.
// StartReceive may return an owned session AND an error; cleanup still owns it.
type Transport interface {
	Identity(context.Context) (Identity, error)
	Control(context.Context, ControlRequest) (ControlResult, error)
	StartReceive(context.Context, destination.ReceiveApproval) (Session, error)
}

// Abort must unblock all I/O and Wait even after caller cancellation. Wait releases
// non-stream resources without discarding unread output. Handles permit concurrent
// cancellation. These are cooperative contracts, not arbitrary-I/O interruption.
type Session interface {
	Input() io.WriteCloser
	Output() io.ReadCloser
	Wait(context.Context) (helper.ProcessExit, error)
	Abort(context.Context) error
}
