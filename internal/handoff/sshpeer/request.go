package sshpeer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/peer"
)

func fixedOptions() []string {
	return []string{"-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "NoHostAuthenticationForLocalhost=no", "-o", "UpdateHostKeys=no", "-o", "VerifyHostKeyDNS=no", "-o", "ConnectionAttempts=1", "-o", "ConnectTimeout=10", "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "SessionType=default", "-o", "ForkAfterAuthentication=no", "-o", "StdinNull=no"}
}

func (p *Peer) controlArgs(r peer.ControlRequest) ([]string, error) {
	switch r.Kind {
	case "capabilities":
		if r.Root == "" {
			return []string{"capabilities"}, nil
		}
	case "inspect-root":
		if r.Root == p.remote.Root {
			return []string{"inspect-root", "--root", r.Root}, nil
		}
	}
	return nil, ErrRequest
}

func (p *Peer) receiveArgs(a destination.ReceiveApproval) ([]string, error) {
	if a.Root.Path != p.remote.Root || a.Validate() != nil {
		return nil, ErrRequest
	}
	return []string{"receive", "--root", a.Root.Path, "--confirm-root", a.Root.Identity, "--expect-operation", a.Expected.OperationID, "--expect-workspace", a.Expected.WorkspaceID, "--expect-incarnation", a.Expected.Incarnation, "--expect-policy", a.Expected.PolicyDigest, "--expect-manifest", a.Expected.ManifestDigest, "--confirm-destination-policy", a.DestinationPolicyDigest, "--confirm-staging-policy", a.StagingPolicyDigest, "--confirm-create", "--quiescent"}, nil
}

// command is internal only: callers can select typed requests, never argument vectors.
func command(helperPath string, args []string) (string, error) {
	total := len("exec ")
	for i := -1; i < len(args); i++ {
		s := helperPath
		if i >= 0 {
			s = args[i]
		}
		// Bound before counting quotes or allocating the escaped representation.
		if len(s) > (64<<10)-total-3 || strings.IndexByte(s, 0) >= 0 {
			return "", ErrRequest
		}
		total += len(s) + 2 + 3*strings.Count(s, "'")
		if i >= 0 {
			total++
		}
		if total > 64<<10 {
			return "", ErrRequest
		}
	}
	var b strings.Builder
	b.Grow(total)
	b.WriteString("exec ")
	for i := -1; i < len(args); i++ {
		s := helperPath
		if i >= 0 {
			s = args[i]
			b.WriteByte(' ')
		}
		b.WriteByte('\'')
		b.WriteString(strings.ReplaceAll(s, "'", "'\\''"))
		b.WriteByte('\'')
	}
	return b.String(), nil
}

func (p *Peer) argv(args []string) ([]string, error) {
	remoteCommand, err := command(p.config.RemoteHelperPath, args)
	if err != nil {
		return nil, err
	}
	argv := fixedOptions()
	switch p.remote.AddressFamily {
	case "ipv4":
		argv = append(argv, "-4")
	case "ipv6":
		argv = append(argv, "-6")
	case "auto":
		argv = append(argv, "-o", "AddressFamily=any")
	default:
		return nil, ErrRequest
	}
	argv = append(argv, p.remote.SSHHost, remoteCommand)
	// The shared launcher also bounds the complete vector including NULs.
	total := 0
	for _, arg := range argv {
		if len(arg) >= (64<<10)-total {
			return nil, ErrRequest
		}
		total += len(arg) + 1
	}
	return argv, nil
}

func (p *Peer) launch(ctx context.Context, args []string, budget time.Duration) (peer.Session, error) {
	argv, err := p.argv(args)
	if err != nil {
		return nil, err
	}
	s, err := localpeer.LaunchPinned(ctx, p.localConfig(), localpeer.Invocation{Args: argv, Env: p.environment(), Budget: budget})
	return s, boundedError(err)
}

func abort(s peer.Session) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return boundedError(s.Abort(ctx))
}

func (p *Peer) Control(ctx context.Context, r peer.ControlRequest) (peer.ControlResult, error) {
	if p == nil || !p.valid || ctx == nil {
		return peer.ControlResult{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return peer.ControlResult{}, err
	}
	args, err := p.controlArgs(r)
	if err != nil {
		return peer.ControlResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, err := p.launch(ctx, args, 30*time.Second)
	if s == nil {
		return peer.ControlResult{}, err
	}
	failed := func(cause error) (peer.ControlResult, error) {
		return peer.ControlResult{}, errors.Join(boundedError(cause), abort(s))
	}
	if err != nil {
		return failed(err)
	}
	if err := s.Input().Close(); err != nil {
		return failed(err)
	}
	data := make([]byte, 0, helper.MaxResponseBytes+1)
	var buffer [4096]byte
	for {
		if err := ctx.Err(); err != nil {
			return failed(err)
		}
		n, readErr := s.Output().Read(buffer[:min(len(buffer), helper.MaxResponseBytes+1-len(data))])
		data = append(data, buffer[:n]...)
		if len(data) > helper.MaxResponseBytes {
			return failed(ErrProcess)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil || n == 0 {
			return failed(ErrProcess)
		}
	}
	// Check framing only. Callers still validate the complete typed protocol and exit.
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(data) {
		return failed(ErrProcess)
	}
	if err := s.Output().Close(); err != nil {
		return failed(err)
	}
	exit, err := s.Wait(ctx)
	if err != nil {
		return failed(err)
	}
	if err := ctx.Err(); err != nil {
		return failed(err)
	}
	return peer.ControlResult{Output: data, EOF: true, Exit: exit}, nil
}

// StartReceive preserves the full validated approval; the coordinator owns fresh
// negotiation and correlation of operation, root identity and policy bindings.
func (p *Peer) StartReceive(ctx context.Context, a destination.ReceiveApproval) (peer.Session, error) {
	if p == nil || !p.valid || ctx == nil {
		return nil, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	args, err := p.receiveArgs(a)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, helper.AttemptTimeout)
	raw, err := p.launch(ctx, args, helper.AttemptTimeout)
	if raw == nil {
		cancel()
		return nil, err
	}
	s := &session{raw: raw, cancel: cancel}
	s.output = &replyOutput{s: s, raw: raw.Output()}
	s.input = &sessionInput{raw: raw.Input()}
	return s, err
}
