// Package collecthelper is an independent developer collect boundary, intended
// for a future SSH subsystem, not an installed or natively qualified service.
// It invokes no programs, performs no SSH, and never applies source changes.
package collecthelper

import (
	"context"
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/transfer"
)

const (
	Contract         = "ygg.handoff.collect-helper.v1"
	Version          = 1
	MaxResponseBytes = 128 << 10
	MaxDuration      = remotecollect.MaxDuration
	diagnosticText   = "collect helper failed; output is incomplete or unconfirmed.\n"
)

type Capabilities struct {
	Commands                   []string `json:"commands"`
	OS                         string   `json:"os"`
	Arch                       string   `json:"arch"`
	CaptureSupported           bool     `json:"capture_supported"`
	CaptureQualification       string   `json:"capture_qualification"`
	NativeAccepted             bool     `json:"native_accepted"`
	SourceApply                bool     `json:"source_apply"`
	SSH                        bool     `json:"ssh"`
	SourceReadOnly             bool     `json:"source_read_only"`
	TransferVersion            int      `json:"transfer_version"`
	CollectStreamContract      string   `json:"collect_stream_contract"`
	IntentContract             string   `json:"intent_contract"`
	MaxIntentBytes             int      `json:"max_intent_bytes"`
	MaxHeaderBytes             int      `json:"max_header_bytes"`
	MaxFileBytes               int64    `json:"max_file_bytes"`
	MaxFiles                   int      `json:"max_files"`
	MaxTotalBytes              int64    `json:"max_total_bytes"`
	MaxResponseBytes           int      `json:"max_response_bytes"`
	MaxDurationSeconds         int      `json:"max_duration_seconds"`
	ActualEOFRequired          bool     `json:"actual_eof_required"`
	PublishedWorkspaceRequired bool     `json:"published_workspace_required"`
	ZeroExitRequired           bool     `json:"zero_exit_required"`
}

// Review is a summary of owner-supplied data, never an ACK, source observation,
// or source grant. Retain the entire original intent, not just this summary.
type Review struct {
	IntentDigest        string   `json:"intent_digest"`
	RootPath            string   `json:"root_path"`
	RootIdentity        string   `json:"root_identity"`
	OperationID         string   `json:"operation_id"`
	WorkspaceID         string   `json:"workspace_id"`
	Incarnation         string   `json:"incarnation"`
	CaptureID           string   `json:"capture_id"`
	BaselineDigest      string   `json:"baseline_digest"`
	ReceiptDigest       string   `json:"receipt_digest"`
	CurrentPolicyDigest string   `json:"current_policy_digest"`
	ApprovedPaths       []string `json:"approved_paths"`
	Excluded            []string `json:"excluded"`
	BaselineFiles       int      `json:"baseline_files"`
	BaselineBytes       int64    `json:"baseline_bytes"`
	ScopeWarnings       []string `json:"scope_warnings"`
}

type Response struct {
	Contract     string        `json:"contract"`
	Version      int           `json:"version"`
	Disposition  string        `json:"disposition"`
	Capabilities *Capabilities `json:"capabilities,omitempty"`
	Review       *Review       `json:"review,omitempty"`
	Usage        []string      `json:"usage,omitempty"`
	Boundaries   []string      `json:"boundaries,omitempty"`
}

// Run uses only the fixed remotecollect.Produce implementation. Readers, writers,
// and diagnostic are borrowed and never closed. The caller must interrupt any
// blocked I/O: context checks cannot interrupt arbitrary readers or kernel calls.
// The executable additionally owns stdio interruption and a hard process budget.
//
// capture's CLI selection is the trusted current approval boundary. The owner
// must review the entire exact intent and keep the source quiescent. In particular
// --acknowledge-workspace asserts that the original sender observed this exact
// receipt AND a known zero exit; a saved ready.json or receipt cannot prove that.
// Missing approval/quiescence emits no stdout and never calls Produce. Success
// emits only the binary collect stream, not an ACK or native qualification. A
// future client must require terminal completion, actual EOF, and known zero exit;
// failure may leave a binary prefix, with no receiver ACK or remote rollback.
func Run(ctx context.Context, args []string, in io.Reader, out, diagnostic io.Writer) int {
	return run(ctx, args, in, out, diagnostic, remotecollect.Produce)
}

func run(ctx context.Context, args []string, in io.Reader, out, diagnostic io.Writer, produce func(context.Context, remotecollect.Request, io.Writer) error) int {
	fail := func() int {
		if diagnostic != nil {
			_, _ = io.WriteString(diagnostic, diagnosticText)
		}
		return 1
	}
	if ctx == nil || out == nil || len(args) == 0 {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, MaxDuration)
	defer cancel()
	if ctx.Err() != nil {
		return fail()
	}
	response := Response{Contract: Contract, Version: Version, Disposition: args[0]}
	switch args[0] {
	case "capabilities":
		if len(args) != 1 {
			return fail()
		}
		qualification := "unsupported"
		if captureSupported() {
			qualification = "candidate_native_pending"
		}
		response.Capabilities = &Capabilities{
			Commands: []string{"capabilities", "review", "capture"}, OS: runtime.GOOS, Arch: runtime.GOARCH,
			CaptureSupported: captureSupported(), CaptureQualification: qualification,
			SourceReadOnly: true, TransferVersion: transfer.Version,
			CollectStreamContract: remotecollect.Contract, IntentContract: remotecollect.IntentContract,
			MaxIntentBytes: remotecollect.MaxIntentBytes, MaxHeaderBytes: remotecollect.MaxHeaderBytes,
			MaxFileBytes: handoff.MaxFileBytes, MaxFiles: handoff.MaxFiles, MaxTotalBytes: handoff.MaxTotalBytes,
			MaxResponseBytes: MaxResponseBytes, MaxDurationSeconds: int(MaxDuration / time.Second),
			ActualEOFRequired: true, PublishedWorkspaceRequired: true, ZeroExitRequired: true,
		}
	case "help":
		if len(args) != 1 {
			return fail()
		}
		response.Usage = []string{"capabilities", "review < intent.json", "capture --confirm-intent DIGEST --acknowledge-workspace --quiescent < intent.json"}
		response.Boundaries = scopeWarnings()
	case "review", "capture":
		var digest string
		if args[0] == "review" {
			if len(args) != 1 {
				return fail()
			}
		} else {
			var ok bool
			digest, ok = captureArgs(args[1:])
			if !ok || !captureSupported() || produce == nil {
				return fail()
			}
		}
		if in == nil {
			return fail()
		}
		intent, err := remotecollect.DecodeIntent(contextReader{ctx, in})
		if err != nil || ctx.Err() != nil {
			return fail()
		}
		if args[0] == "capture" {
			request, err := intent.Authorize(digest, true, true)
			if err != nil || ctx.Err() != nil {
				return fail()
			}
			if err := produce(ctx, request, contextWriter{ctx, out}); err != nil || ctx.Err() != nil {
				return fail()
			}
			return 0
		}
		// These independently validate and digest data, without inspecting a root
		// or constructing an authorized Request.
		id, err := intent.Digest()
		if err != nil {
			return fail()
		}
		baseline, err := intent.Baseline.Digest()
		if err != nil {
			return fail()
		}
		receipt, err := destination.WorkspaceReceiptDigest(intent.Baseline, intent.Receipt)
		if err != nil {
			return fail()
		}
		var total int64
		for _, file := range intent.Baseline.Files {
			total += file.Size
		}
		response.Review = &Review{IntentDigest: id, RootPath: intent.RootPath, RootIdentity: intent.RootIdentity,
			OperationID: intent.Baseline.OperationID, WorkspaceID: intent.Baseline.WorkspaceID, Incarnation: intent.Baseline.Incarnation,
			CaptureID: intent.CaptureID, BaselineDigest: baseline, ReceiptDigest: receipt, CurrentPolicyDigest: intent.PolicyDigest,
			ApprovedPaths: intent.Paths, Excluded: intent.Excluded, BaselineFiles: len(intent.Baseline.Files), BaselineBytes: total,
			ScopeWarnings: scopeWarnings()}
	default:
		return fail()
	}
	data, err := json.Marshal(response)
	if err != nil || len(data)+1 > MaxResponseBytes || ctx.Err() != nil {
		return fail()
	}
	data = append(data, '\n')
	if n, err := out.Write(data); err != nil || n != len(data) || ctx.Err() != nil {
		return fail()
	}
	return 0
}

func captureSupported() bool {
	return runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")
}

// Only these long options exist. Bare booleans assert true; explicit values must
// be exactly "true". Aliases, positionals, terminators and repeats are refused
// before reading stdin, including mixed separated/equals duplicate spellings.
func captureArgs(args []string) (string, bool) {
	seen := make(map[string]bool, 3)
	digest := ""
	for i := 0; i < len(args); i++ {
		name, value, equals := strings.Cut(args[i], "=")
		if seen[name] {
			return "", false
		}
		seen[name] = true
		switch name {
		case "--confirm-intent":
			if !equals {
				i++
				if i == len(args) {
					return "", false
				}
				value = args[i]
			}
			if len(value) != 64 || strings.Trim(value, "0123456789abcdef") != "" {
				return "", false
			}
			digest = value
		case "--acknowledge-workspace", "--quiescent":
			if equals && value != "true" {
				return "", false
			}
		default:
			return "", false
		}
	}
	return digest, len(seen) == 3 && digest != ""
}

func scopeWarnings() []string {
	return []string{
		"Review reads only supplied intent data; it does not inspect source or grant access.",
		"Retain the entire owner intent; this summary is not an ACK or a replacement intent.",
		"Workspace acknowledgement asserts the original sender observed the exact receipt and known zero exit; ready.json cannot prove this.",
		"Capture requires exact current approval and a quiescent published workspace; it is read-only, not source apply.",
		"Candidate qualification is pending, not native acceptance; no SSH, receiver ACK, or remote rollback is provided.",
		"A client must require terminal-complete binary stream, actual EOF, and known producer zero exit; prefixes are incomplete or unknown.",
	}
}

type contextReader struct {
	ctx context.Context
	in  io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.in.Read(p)
	if canceled := r.ctx.Err(); canceled != nil {
		return n, canceled
	}
	return n, err
}

type contextWriter struct {
	ctx context.Context
	out io.Writer
}

func (w contextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.out.Write(p)
	if canceled := w.ctx.Err(); canceled != nil {
		return n, canceled
	}
	return n, err
}
