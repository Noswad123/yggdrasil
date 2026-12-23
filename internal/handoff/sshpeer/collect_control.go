package sshpeer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/remotecollect"
)

func (p *CollectPeer) Capabilities(ctx context.Context) (peer.ControlResult, error) {
	return p.control(ctx, nil)
}

func (p *CollectPeer) Review(ctx context.Context, intent remotecollect.Intent) (peer.ControlResult, error) {
	return p.control(ctx, &intent)
}

func (p *CollectPeer) control(ctx context.Context, intent *remotecollect.Intent) (peer.ControlResult, error) {
	if p == nil || !p.valid || ctx == nil {
		return peer.ControlResult{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return peer.ControlResult{}, err
	}
	// One whole budget covers validation, pinning, connect, upload, reply and wait.
	ctx, cancel := context.WithTimeout(ctx, collectControlTimeout)
	defer cancel()
	args := []string{"capabilities"}
	var input []byte
	if intent != nil {
		if p.validateIntent(*intent) != nil {
			return peer.ControlResult{}, ErrRequest
		}
		var err error
		input, err = json.Marshal(intent)
		if err != nil || len(input) > remotecollect.MaxIntentBytes {
			return peer.ControlResult{}, ErrRequest
		}
		args = []string{"review"}
	}
	raw, err := p.launch(ctx, args, collectControlTimeout)
	if raw == nil {
		return peer.ControlResult{}, err
	}
	// Control owns this context until its final deadline check. Unlike a returned
	// capture session, Wait must not cancel that check's context on success.
	s := newCollectSession(raw, func() {}, collecthelper.MaxResponseBytes)
	if err != nil {
		return peer.ControlResult{}, errors.Join(err, abort(s))
	}
	// Read and upload concurrently: an untrusted SSH/helper may fill stdout before
	// reading a large intent. Neither direction may wait for the other's EOF.
	upload := make(chan error, 1)
	go func() {
		_, writeErr := io.Copy(s.Input(), bytes.NewReader(input))
		closeErr := s.Input().Close()
		upload <- errors.Join(writeErr, closeErr)
	}()
	failed := func(cause error) (peer.ControlResult, error) {
		stopErr := abort(s)
		inputErr := <-upload
		return peer.ControlResult{}, errors.Join(boundedError(cause), stopErr, boundedError(inputErr))
	}
	// The stream wrapper probes for an extra byte and requires real EOF. It never
	// supplies a synthetic EOF at the response limit.
	data, err := io.ReadAll(s.Output())
	if err != nil {
		return failed(err)
	}
	if err := s.Output().Close(); err != nil {
		return failed(err)
	}
	inputErr := <-upload
	if inputErr != nil {
		return peer.ControlResult{}, errors.Join(boundedError(inputErr), abort(s))
	}
	exit, err := s.Wait(ctx)
	if err != nil || !exit.Known || ctx.Err() != nil {
		return peer.ControlResult{}, errors.Join(boundedError(err), boundedError(ctx.Err()), ErrProcess, abort(s))
	}
	// The core owns strict response decoding and validation of known zero exit.
	return peer.ControlResult{Output: data, EOF: true, Exit: exit}, nil
}
