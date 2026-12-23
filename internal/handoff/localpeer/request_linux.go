//go:build linux && (amd64 || arm64)

package localpeer

import (
	"context"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"time"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
)

func newPlatform(ctx context.Context, c Config) (*Peer, error) {
	if ctx == nil {
		return nil, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// A non-child self query must report ECHILD, not an unavailable/denied ABI.
	if _, err := observeChild(os.Getpid()); !errors.Is(err, unix.ECHILD) {
		return nil, ErrUnsupported
	}
	v, err := verifyHelper(ctx, c)
	if err != nil {
		return nil, err
	}
	if err := v.Close(); err != nil {
		return nil, errors.Join(ErrArtifact, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Peer{config: c}, nil
}
func identityPlatform(ctx context.Context, p *Peer) (peer.Identity, error) {
	if ctx == nil || p == nil {
		return peer.Identity{}, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v, err := verifyHelper(ctx, p.config)
	if err != nil {
		return peer.Identity{}, err
	}
	if err := v.Close(); err != nil {
		return peer.Identity{}, errors.Join(ErrArtifact, err)
	}
	if err := ctx.Err(); err != nil {
		return peer.Identity{}, err
	}
	return p.config.Identity, nil
}

func controlArgs(r peer.ControlRequest) ([]string, error) {
	switch r.Kind {
	case "capabilities":
		if r.Root == "" {
			return []string{"capabilities"}, nil
		}
	case "inspect-root":
		if destination.ValidRootRef(destination.RootRef{Path: r.Root, Identity: "0:1:1"}) {
			return []string{"inspect-root", "--root", r.Root}, nil
		}
	}
	return nil, ErrRequest
}
func receiveArgs(a destination.ReceiveApproval) ([]string, error) {
	if err := a.Validate(); err != nil {
		return nil, errors.Join(ErrRequest, err)
	}
	return []string{"receive", "--root", a.Root.Path, "--confirm-root", a.Root.Identity, "--expect-operation", a.Expected.OperationID, "--expect-workspace", a.Expected.WorkspaceID, "--expect-incarnation", a.Expected.Incarnation, "--expect-policy", a.Expected.PolicyDigest, "--expect-manifest", a.Expected.ManifestDigest, "--confirm-destination-policy", a.DestinationPolicyDigest, "--confirm-staging-policy", a.StagingPolicyDigest, "--confirm-create", "--quiescent"}, nil
}

func receivePlatform(ctx context.Context, p *Peer, a destination.ReceiveApproval) (peer.Session, error) {
	args, err := receiveArgs(a)
	if err != nil {
		return nil, err
	}
	s, err := startProcess(ctx, p, args, helper.AttemptTimeout)
	if s == nil {
		return nil, err
	}
	return s, err
}

func controlPlatform(ctx context.Context, p *Peer, r peer.ControlRequest) (result peer.ControlResult, err error) {
	args, err := controlArgs(r)
	if err != nil {
		return result, err
	}
	if ctx == nil {
		return result, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, err := startProcess(ctx, p, args, 30*time.Second)
	if s == nil {
		return result, err
	}
	if err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		return result, errors.Join(err, s.Abort(cleanup))
	}
	failed := func(cause error) (peer.ControlResult, error) {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		return peer.ControlResult{}, errors.Join(cause, s.Abort(cleanup))
	}
	if err := s.Input().Close(); err != nil {
		return failed(ErrProcess)
	}
	data := make([]byte, 0, helper.MaxResponseBytes+1)
	var buffer [4096]byte
	for {
		if err := ctx.Err(); err != nil {
			return failed(err)
		}
		limit := min(len(buffer), helper.MaxResponseBytes+1-len(data))
		n, readErr := s.Output().Read(buffer[:limit])
		data = append(data, buffer[:n]...)
		if len(data) > helper.MaxResponseBytes {
			return failed(ErrProcess)
		}
		if readErr == io.EOF {
			result.EOF = true
			break
		}
		if readErr != nil || n == 0 {
			return failed(ErrProcess)
		}
	}
	if err := s.Output().Close(); err != nil {
		return failed(ErrProcess)
	}
	exit, err := s.Wait(ctx)
	if err != nil {
		return result, err
	}
	result.Output = data
	result.Exit = exit
	if err := ctx.Err(); err != nil {
		return peer.ControlResult{}, err
	}
	return result, nil
}
