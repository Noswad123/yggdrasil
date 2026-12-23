package remotecollect

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

type Header struct {
	Contract               string             `json:"contract"`
	Version                int                `json:"version"`
	BaselineDigest         string             `json:"baseline_digest"`
	WorkspaceReceiptDigest string             `json:"workspace_receipt_digest"`
	CurrentPolicyDigest    string             `json:"current_policy_digest"`
	CaptureID              string             `json:"capture_id"`
	CollectionDigest       string             `json:"collection_digest"`
	ReturnManifestDigest   string             `json:"return_manifest_digest"`
	Collection             handoff.Collection `json:"collection"`
}

// Expected is independently trusted correlation metadata, never reconstructed
// from a received header. It is not peer authentication or receipt ACK evidence.
type Expected struct {
	OperationID, WorkspaceID, Incarnation, CaptureID            string
	BaselineDigest, WorkspaceReceiptDigest, CurrentPolicyDigest string
}

func (e Expected) validate(base handoff.Export, a handoff.Approval) error {
	d, err := base.Digest()
	if err != nil || d != e.BaselineDigest || e.OperationID != base.OperationID || e.WorkspaceID != base.WorkspaceID || e.Incarnation != base.Incarnation || !digestShape.MatchString(e.WorkspaceReceiptDigest) || e.CurrentPolicyDigest != a.Digest {
		return ErrRequest
	}
	if policyPaths(a.Paths, []string{}) != nil {
		return ErrApproval
	}
	if unchanged(base, e.CaptureID).ValidateAgainst(base, a) != nil {
		return ErrApproval
	}
	return nil
}

// Verified attests only to correlated bytes through actual EOF. A transport caller
// must ALSO require known producer zero exit; this is not process ACK, native
// qualification, workspace acceptance, or source authorization from the header.
type Verified struct {
	Contract               string            `json:"contract"`
	Version                int               `json:"version"`
	Disposition            string            `json:"disposition"`
	CaptureID              string            `json:"capture_id"`
	HeaderDigest           string            `json:"header_digest"`
	BaselineDigest         string            `json:"baseline_digest"`
	WorkspaceReceiptDigest string            `json:"workspace_receipt_digest"`
	CurrentPolicyDigest    string            `json:"current_policy_digest"`
	CollectionDigest       string            `json:"collection_digest"`
	ReturnManifestDigest   string            `json:"return_manifest_digest"`
	Transfer               transfer.Verified `json:"transfer"`
}

// Decoder is nonconcurrent and single-use. All state errors poison it. Partial
// sink bytes must remain unpublished until Finish and separate process success.
type Decoder struct {
	header   Header
	manifest handoff.Export
	stream   *transfer.Decoder
	failed   bool
}

func Open(ctx context.Context, in io.Reader, expected Expected, base handoff.Export, approval handoff.Approval) (*Decoder, error) {
	d, err := openHeader(ctx, in, expected, base, approval)
	if err != nil {
		return nil, err
	}
	d.stream, err = transfer.Open(ctx, in, transferExpected(d))
	if err != nil {
		return nil, decoderError(err)
	}
	return d, nil
}

// OpenTransfer validates both headers, not payload bytes or producer completion.
// The returned plain transfer preserves the original metadata encoding exactly;
// its consumer must verify every file, terminal frame, actual EOF and process exit.
func OpenTransfer(ctx context.Context, in io.Reader, expected Expected, base handoff.Export, approval handoff.Approval) (Header, io.Reader, error) {
	d, err := openHeader(ctx, in, expected, base, approval)
	if err != nil {
		return Header{}, nil, err
	}
	r := &recordingReader{in: in}
	if _, err := transfer.Open(ctx, r, transferExpected(d)); err != nil {
		return Header{}, nil, decoderError(err)
	}
	return d.header, io.MultiReader(bytes.NewReader(r.prefix), in), nil
}

// transfer.Open uses exact reads and consumes only magic, length and manifest.
// Enforce the recording budget before allocating, independently of its decoder.
type recordingReader struct {
	in     io.Reader
	prefix []byte
}

func (r *recordingReader) Read(p []byte) (int, error) {
	const limit = handoff.MaxManifestBytes + len(transfer.Magic) + 4
	if len(p) > limit-len(r.prefix) {
		return 0, ErrProtocol
	}
	start := len(r.prefix)
	if cap(r.prefix)-start < len(p) {
		next := make([]byte, start, start+len(p))
		copy(next, r.prefix)
		r.prefix = next
	}
	n, err := r.in.Read(p)
	if n < 0 || n > len(p) {
		return 0, ErrIO
	}
	r.prefix = append(r.prefix, p[:n]...)
	return n, err
}

func transferExpected(d *Decoder) transfer.Expected {
	m := d.manifest
	return transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: d.header.ReturnManifestDigest}
}

func openHeader(ctx context.Context, in io.Reader, expected Expected, base handoff.Export, approval handoff.Approval) (*Decoder, error) {
	if ctx == nil || in == nil {
		return nil, ErrRequest
	}
	if err := expected.validate(base, approval); err != nil {
		return nil, err
	}
	base = cloneExport(base)
	approval.Paths = append([]string{}, approval.Paths...)
	var length [4]byte
	magic := make([]byte, len(Magic))
	if readExact(ctx, in, magic) != nil {
		return nil, ErrIO
	}
	if string(magic) != Magic {
		return nil, ErrProtocol
	}
	if readExact(ctx, in, length[:]) != nil {
		return nil, ErrIO
	}
	n := binary.BigEndian.Uint32(length[:])
	if n == 0 || n > MaxHeaderBytes {
		return nil, ErrProtocol
	}
	b := make([]byte, int(n))
	if readExact(ctx, in, b) != nil {
		return nil, ErrIO
	}
	raw, err := rawFields(b, "contract", "version", "baseline_digest", "workspace_receipt_digest", "current_policy_digest", "capture_id", "collection_digest", "return_manifest_digest", "collection")
	if err != nil {
		return nil, ErrProtocol
	}
	// DecodeCollection performs early inventory/change counts before full Header
	// decoding can allocate a typed inventory or per-entry exact-field trees.
	if _, err := handoff.DecodeCollection(raw["collection"]); err != nil {
		return nil, ErrProtocol
	}
	var h Header
	if completeJSON(b, &h) != nil {
		return nil, ErrProtocol
	}
	if h.Contract != Contract || h.Version != Version || h.BaselineDigest != expected.BaselineDigest || h.WorkspaceReceiptDigest != expected.WorkspaceReceiptDigest || h.CurrentPolicyDigest != expected.CurrentPolicyDigest || h.CaptureID != expected.CaptureID || h.Collection.CaptureID != h.CaptureID || h.Collection.BaselineDigest != h.BaselineDigest || h.Collection.ValidateAgainst(base, approval) != nil || canonicalDigest(h.Collection) != h.CollectionDigest {
		return nil, ErrProtocol
	}
	m, err := handoff.ReturnedExport(base, h.Collection, approval)
	if err != nil {
		return nil, ErrProtocol
	}
	digest, _ := m.Digest()
	if digest != h.ReturnManifestDigest {
		return nil, ErrProtocol
	}
	return &Decoder{header: h, manifest: m}, nil
}

func (d *Decoder) Header() Header {
	h := d.header
	h.Collection = cloneCollection(h.Collection)
	return h
}
func (d *Decoder) Collection() handoff.Collection { return cloneCollection(d.header.Collection) }
func (d *Decoder) Manifest() handoff.Export       { return cloneExport(d.manifest) }
func (d *Decoder) ReadFile(out io.Writer) error {
	if d == nil || d.failed || d.stream == nil {
		return ErrState
	}
	if err := d.stream.ReadFile(out); err != nil {
		d.failed = true
		return decoderError(err)
	}
	return nil
}
func (d *Decoder) Finish() (Verified, error) {
	if d == nil || d.failed || d.stream == nil {
		return Verified{}, ErrState
	}
	d.failed = true
	v, err := d.stream.Finish()
	if err != nil {
		return Verified{}, decoderError(err)
	}
	h := d.header
	return Verified{Contract: VerificationContract, Version: Version, Disposition: "capture_stream_verified", CaptureID: h.CaptureID,
		HeaderDigest: canonicalDigest(h), BaselineDigest: h.BaselineDigest, WorkspaceReceiptDigest: h.WorkspaceReceiptDigest,
		CurrentPolicyDigest: h.CurrentPolicyDigest, CollectionDigest: h.CollectionDigest, ReturnManifestDigest: h.ReturnManifestDigest, Transfer: v}, nil
}

func decoderError(err error) error {
	if errors.Is(err, transfer.ErrState) {
		return ErrState
	}
	if errors.Is(err, transfer.ErrIO) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ErrIO
	}
	return ErrProtocol
}

func makeHeader(r Request, c handoff.Collection, m handoff.Export) Header {
	rd, _ := destination.WorkspaceReceiptDigest(r.Baseline, r.Receipt)
	md, _ := m.Digest()
	return Header{Contract: Contract, Version: Version, BaselineDigest: c.BaselineDigest, WorkspaceReceiptDigest: rd,
		CurrentPolicyDigest: r.CurrentApproval.Digest, CaptureID: r.CaptureID, CollectionDigest: canonicalDigest(c), ReturnManifestDigest: md, Collection: cloneCollection(c)}
}

func writeHeader(ctx context.Context, out io.Writer, h Header) error {
	b, err := json.Marshal(h)
	if err != nil || len(b) > MaxHeaderBytes {
		return ErrProtocol
	}
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(b)))
	for _, p := range [][]byte{[]byte(Magic), length[:], b} {
		if err := writeExact(ctx, out, p); err != nil {
			return err
		}
	}
	return nil
}

func readExact(ctx context.Context, in io.Reader, b []byte) error {
	stalls := 0
	for len(b) > 0 {
		if ctx.Err() != nil {
			return ErrIO
		}
		n, err := in.Read(b)
		if n < 0 || n > len(b) || ctx.Err() != nil {
			return ErrIO
		}
		b = b[n:]
		if err != nil {
			if err == io.EOF && len(b) == 0 {
				return nil
			}
			return ErrIO
		}
		if n == 0 {
			stalls++
			if stalls >= 100 {
				return ErrIO
			}
		} else {
			stalls = 0
		}
	}
	return nil
}

func writeExact(ctx context.Context, out io.Writer, b []byte) error {
	if ctx.Err() != nil {
		return ErrIO
	}
	n, err := out.Write(b)
	if err != nil || n != len(b) || ctx.Err() != nil {
		return ErrIO
	}
	return nil
}
