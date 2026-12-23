// Package transfer implements one bounded, Git-free source stream. It opens no
// files, invokes no programs, and grants no source/destination authority. Callers
// own I/O interruption and any private unpublished source/destination handles.
package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"

	"yggdrasil/internal/handoff"
)

const (
	Version              = 1
	Magic                = "YGG-HANDOFF-TRANSFER\x00\x01\n"
	End                  = "YGG-HANDOFF-END\x00\n"
	VerificationContract = "ygg.handoff.stream-verification.v1"
	BufferBytes          = 64 << 10
)

var (
	ErrProtocol  = errors.New("invalid or unsupported handoff transfer framing")
	ErrTruncated = errors.New("incomplete handoff transfer")
	ErrTrailing  = errors.New("extra bytes after handoff transfer")
	ErrIO        = errors.New("handoff transfer I/O failed or made no progress")
	ErrState     = errors.New("handoff transfer is failed, completed or out of order")
	digestShape  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Expected is trusted caller input, never derived from the received stream.
// Matching it verifies correlation/integrity only, not peer authentication, current
// source approval, filesystem ownership, publication or permission to write.
type Expected struct {
	OperationID    string
	WorkspaceID    string
	Incarnation    string
	PolicyDigest   string
	ManifestDigest string
}

func (e Expected) Validate() error {
	m := handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: e.OperationID, WorkspaceID: e.WorkspaceID, Incarnation: e.Incarnation,
		PolicyDigest: e.PolicyDigest, Files: []handoff.File{}}
	if err := m.Validate(); err != nil {
		return err
	}
	if !digestShape.MatchString(e.ManifestDigest) {
		return handoff.ErrIdentityMismatch
	}
	return nil
}

func (e Expected) match(m handoff.Export, digest string) bool {
	return e.OperationID == m.OperationID && e.WorkspaceID == m.WorkspaceID &&
		e.Incarnation == m.Incarnation && e.PolicyDigest == m.PolicyDigest && e.ManifestDigest == digest
}

// Verified describes bytes observed through actual EOF, never workspace readiness.
// No partial Verified is returned on error. It contains no local or remote paths.
type Verified struct {
	Contract       string `json:"contract"`
	Version        int    `json:"version"`
	Disposition    string `json:"disposition"`
	OperationID    string `json:"operation_id"`
	WorkspaceID    string `json:"workspace_id"`
	Incarnation    string `json:"incarnation"`
	PolicyDigest   string `json:"policy_digest"`
	ManifestDigest string `json:"manifest_digest"`
	Files          int    `json:"files"`
	Bytes          int64  `json:"bytes"`
}

// Decoder is single-use and not concurrent-safe. No payload is consumed before
// complete header validation and expected-identity matching. A sink can receive
// partial bytes before failure and must not publish them. Errors poison the stream.
type Decoder struct {
	ctx      context.Context
	in       io.Reader
	manifest handoff.Export
	digest   string
	next     int
	total    int64
	closed   bool
	buffer   []byte
}

func Open(ctx context.Context, in io.Reader, expected Expected) (*Decoder, error) {
	if ctx == nil || in == nil {
		return nil, ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := expected.Validate(); err != nil {
		return nil, err
	}
	magic := make([]byte, len(Magic))
	if err := readExact(ctx, in, magic); err != nil {
		return nil, err
	}
	if string(magic) != Magic {
		return nil, ErrProtocol
	}
	var length [4]byte
	if err := readExact(ctx, in, length[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(length[:])
	if n == 0 || n > handoff.MaxManifestBytes {
		return nil, handoff.ErrLimitExceeded
	}
	data := make([]byte, int(n))
	if err := readExact(ctx, in, data); err != nil {
		return nil, err
	}
	manifest, err := handoff.DecodeExport(data)
	if err != nil {
		return nil, err
	}
	digest, err := manifest.Digest()
	if err != nil {
		return nil, err
	}
	if !expected.match(manifest, digest) {
		return nil, handoff.ErrIdentityMismatch
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Decoder{ctx: ctx, in: in, manifest: manifest, digest: digest, buffer: make([]byte, BufferBytes)}, nil
}

func (d *Decoder) Manifest() handoff.Export {
	m := d.manifest
	m.Files = append([]handoff.File{}, m.Files...)
	return m
}

func (d *Decoder) ReadFile(sink io.Writer) (err error) {
	if d.closed {
		return ErrState
	}
	defer func() {
		if err != nil {
			d.closed = true
		}
	}()
	if sink == nil || d.next >= len(d.manifest.Files) {
		return ErrState
	}
	file := d.manifest.Files[d.next]
	if err := copyFile(d.ctx, d.in, sink, file, d.buffer); err != nil {
		return err
	}
	d.next++
	d.total += file.Size
	return nil
}

func (d *Decoder) Finish() (verified Verified, err error) {
	if d.closed {
		return Verified{}, ErrState
	}
	d.closed = true
	if d.next != len(d.manifest.Files) {
		return Verified{}, ErrState
	}
	end := make([]byte, len(End))
	if err := readExact(d.ctx, d.in, end); err != nil {
		return Verified{}, err
	}
	if string(end) != End {
		return Verified{}, ErrProtocol
	}
	// The same reader must reach EOF. Sentinel-only acceptance would hide extra
	// members/concatenated transfers. Sender must half-close before awaiting ACK.
	if err := requireEOF(d.ctx, d.in); err != nil {
		return Verified{}, err
	}
	m := d.manifest
	return Verified{Contract: VerificationContract, Version: Version, Disposition: "stream_verified",
		OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation,
		PolicyDigest: m.PolicyDigest, ManifestDigest: d.digest, Files: d.next, Bytes: d.total}, nil
}

func Verify(ctx context.Context, in io.Reader, expected Expected) (Verified, error) {
	d, err := Open(ctx, in, expected)
	if err != nil {
		return Verified{}, err
	}
	for range d.manifest.Files {
		if err := d.ReadFile(io.Discard); err != nil {
			return Verified{}, err
		}
	}
	return d.Finish()
}

// Encode emits canonical header JSON and ordered raw bytes, without member names,
// archive/compression or per-file size fields. Sources are trusted caller-owned
// openers. It verifies each source's exact bytes/EOF/close before proceeding. A
// failed encoder may already have emitted bytes, but never a successful trailer.
// It does not close the output; the transport caller must half-close it.
func Encode(ctx context.Context, out io.Writer, manifest handoff.Export, open func(handoff.File) (io.ReadCloser, error)) error {
	return EncodeChecked(ctx, out, manifest, open, nil)
}

// EncodeChecked runs the trusted caller's final aggregate validation and owned
// handle cleanup after every source closes, but BEFORE the terminal frame. Partial
// output remains possible; a failed final check never emits a successful footer.
// This callback is local implementation input, never a received command or grant.
func EncodeChecked(ctx context.Context, out io.Writer, manifest handoff.Export, open func(handoff.File) (io.ReadCloser, error), finalCheck func() error) error {
	if ctx == nil || out == nil {
		return ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if manifest.Files != nil {
		manifest.Files = append([]handoff.File{}, manifest.Files...)
	}
	if err := manifest.Validate(); err != nil {
		return err
	}
	if len(manifest.Files) > 0 && open == nil {
		return ErrProtocol
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return ErrProtocol
	}
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(data)))
	for _, part := range [][]byte{[]byte(Magic), length[:], data} {
		if err := writeExact(ctx, out, part); err != nil {
			return err
		}
	}
	buffer := make([]byte, BufferBytes)
	for _, entry := range manifest.Files {
		file, err := open(entry)
		if err != nil || file == nil {
			if file != nil {
				_ = file.Close()
			}
			return ErrIO
		}
		copyErr := copyFile(ctx, file, out, entry, buffer)
		if copyErr == nil {
			copyErr = requireEOF(ctx, file)
		}
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return ErrIO
		}
	}
	if finalCheck != nil {
		if err := finalCheck(); err != nil {
			return err
		}
	}
	return writeExact(ctx, out, []byte(End))
}

func copyFile(ctx context.Context, in io.Reader, out io.Writer, expected handoff.File, buffer []byte) error {
	hash := sha256.New()
	for left := expected.Size; left > 0; {
		n := int64(len(buffer))
		if left < n {
			n = left
		}
		part := buffer[:int(n)]
		if err := readExact(ctx, in, part); err != nil {
			return err
		}
		_, _ = hash.Write(part)
		if err := writeExact(ctx, out, part); err != nil {
			return err
		}
		left -= n
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected.SHA256 {
		return handoff.ErrContentMismatch
	}
	return nil
}

func readExact(ctx context.Context, in io.Reader, data []byte) error {
	stalls := 0
	for offset := 0; offset < len(data); {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := in.Read(data[offset:])
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n < 0 || n > len(data)-offset {
			return ErrIO
		}
		offset += n
		if err != nil {
			if errors.Is(err, io.EOF) && offset == len(data) {
				return nil
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return ErrTruncated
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

func requireEOF(ctx context.Context, in io.Reader) error {
	var one [1]byte
	for range 100 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := in.Read(one[:])
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n != 0 {
			return ErrTrailing
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return ErrIO
		}
	}
	return ErrIO
}

func writeExact(ctx context.Context, out io.Writer, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := out.Write(data)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || n != len(data) {
		return ErrIO
	}
	return nil
}
