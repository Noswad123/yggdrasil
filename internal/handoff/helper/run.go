// Package helper is the Git-free verification and explicitly approved receive
// boundary. It never invokes programs or uses SSH. Only receive creates a workspace.
// Its caller owns interruption of blocked I/O; the executable has a process watchdog.
package helper

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"runtime"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

const (
	Contract         = "ygg.handoff.helper.v1"
	MaxResponseBytes = 64 << 10
	AttemptTimeout   = 15 * time.Minute
)

type Capabilities struct {
	Commands                []string `json:"commands"`
	TransferVersion         int      `json:"transfer_version"`
	ManifestContract        string   `json:"manifest_contract"`
	VerificationContract    string   `json:"verification_contract"`
	ActualEOFRequired       bool     `json:"actual_eof_required"`
	DestinationReceive      bool     `json:"destination_receive"`
	SourceApply             bool     `json:"source_apply"`
	MaxManifestBytes        int      `json:"max_manifest_bytes"`
	MaxFiles                int      `json:"max_files"`
	MaxFileBytes            int64    `json:"max_file_bytes"`
	MaxTotalBytes           int64    `json:"max_total_bytes"`
	MaxResponseBytes        int      `json:"max_response_bytes"`
	AttemptSeconds          int      `json:"attempt_seconds"`
	OS                      string   `json:"os"`
	Arch                    string   `json:"arch"`
	ReceiveContract         string   `json:"receive_contract"`
	ReceiveQualification    string   `json:"receive_qualification"`
	DestinationPolicyDigest string   `json:"destination_policy_digest"`
	StagingPolicyDigest     string   `json:"staging_policy_digest"`
}

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type Response struct {
	Contract     string             `json:"contract"`
	Version      int                `json:"version"`
	Disposition  string             `json:"disposition"`
	Capabilities *Capabilities      `json:"capabilities"`
	Verification *transfer.Verified `json:"verification"`
	Error        *Problem           `json:"error"`
}

// Run emits one bounded JSON document, or returns failure on unavailable output.
// verify-stream retains its read-only envelope; explicit receive uses the separate
// effect envelope and can acknowledge a new workspace, never source apply.
// Inputs/sources must be stable and readers/writers must honor the caller's budget;
// checking context cannot interrupt an arbitrary blocking io.Reader/io.Writer.
func Run(ctx context.Context, args []string, in io.Reader, out io.Writer) int {
	return runHelper(ctx, args, in, out, receiveBackend{inspect: nativeInspectRoot, receive: destination.Receive})
}

func runHelper(ctx context.Context, args []string, in io.Reader, out io.Writer, backend receiveBackend) int {
	if len(args) > 0 && (args[0] == "inspect-root" || args[0] == "receive") {
		return runReceive(ctx, args, in, out, backend)
	}
	if out == nil {
		return 1
	}
	response := Response{Contract: Contract, Version: transfer.Version, Disposition: "refused"}
	emit := func(code int) int {
		data, err := json.Marshal(response)
		if err != nil || len(data)+1 > MaxResponseBytes {
			return 1
		}
		data = append(data, '\n')
		if n, err := out.Write(data); err != nil || n != len(data) {
			return 1
		}
		return code
	}
	fail := func(err error, code int) int {
		problem := classify(err)
		response.Verification = nil
		response.Error = &problem
		return emit(code)
	}
	if ctx == nil {
		return fail(transfer.ErrProtocol, 2)
	}
	ctx, cancel := context.WithTimeout(ctx, AttemptTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return fail(err, 1)
	}
	if len(args) == 1 && args[0] == "capabilities" {
		response.Disposition = "capabilities"
		response.Capabilities = &Capabilities{Commands: []string{"capabilities", "verify-stream"},
			TransferVersion: transfer.Version, ManifestContract: handoff.Contract, VerificationContract: transfer.VerificationContract,
			ActualEOFRequired: true, DestinationReceive: destination.SupportedPlatform(), SourceApply: false,
			MaxManifestBytes: handoff.MaxManifestBytes, MaxFiles: handoff.MaxFiles,
			MaxFileBytes: handoff.MaxFileBytes, MaxTotalBytes: handoff.MaxTotalBytes,
			MaxResponseBytes: MaxResponseBytes, AttemptSeconds: int(AttemptTimeout / time.Second), OS: runtime.GOOS, Arch: runtime.GOARCH,
			ReceiveContract: ReceiveContract, ReceiveQualification: "unsupported", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
		if destination.SupportedPlatform() {
			response.Capabilities.Commands = append(response.Capabilities.Commands, "inspect-root", "receive")
			response.Capabilities.ReceiveQualification = "synthetic_only_native_pending"
		}
		return emit(0)
	}
	if len(args) == 0 || args[0] != "verify-stream" {
		return fail(transfer.ErrProtocol, 2)
	}
	f := flag.NewFlagSet("ygg-handoff-helper verify-stream", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	e := transfer.Expected{}
	f.StringVar(&e.OperationID, "expect-operation", "", "exact operation UUID")
	f.StringVar(&e.WorkspaceID, "expect-workspace", "", "exact workspace UUID")
	f.StringVar(&e.Incarnation, "expect-incarnation", "", "exact incarnation UUID")
	f.StringVar(&e.PolicyDigest, "expect-policy", "", "exact policy digest")
	f.StringVar(&e.ManifestDigest, "expect-manifest", "", "exact canonical export digest")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 {
		return fail(transfer.ErrProtocol, 2)
	}
	if err := e.Validate(); err != nil {
		return fail(err, 2)
	}
	verified, err := transfer.Verify(ctx, in, e)
	if err != nil {
		return fail(err, 1)
	}
	if err := ctx.Err(); err != nil {
		return fail(err, 1)
	}
	response.Disposition = "stream_verified"
	response.Verification = &verified
	return emit(0)
}

func classify(err error) Problem {
	for _, entry := range []struct {
		err           error
		code, message string
	}{
		{context.DeadlineExceeded, "timeout", "Stream verification deadline exceeded."},
		{context.Canceled, "canceled", "Stream verification canceled."},
		{handoff.ErrIdentityMismatch, "identity", "Explicit expected transfer identity is missing or mismatched."},
		{handoff.ErrLimitExceeded, "bounds", "Stream exceeds supported limits."},
		{handoff.ErrInvalidPath, "path", "Stream manifest contains unsafe or colliding paths."},
		{handoff.ErrInvalidManifest, "manifest", "Stream manifest is incomplete or invalid."},
		{handoff.ErrContentMismatch, "content", "Stream content does not match its manifest."},
		{transfer.ErrTruncated, "truncated", "Stream ended before all required bytes."},
		{transfer.ErrTrailing, "trailing", "Stream contains bytes after its terminal frame."},
		{transfer.ErrIO, "io", "Stream verification I/O failed or made no progress."},
		{transfer.ErrProtocol, "usage_or_protocol", "Invalid helper arguments or unsupported transfer framing."},
	} {
		if errors.Is(err, entry.err) {
			return Problem{entry.code, entry.message}
		}
	}
	return Problem{"verification", "Stream verification unavailable."}
}
