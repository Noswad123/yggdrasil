package remotecollect

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/strictjson"
)

// Intent is bounded data, not permission. Authorize must be invoked only by the
// trusted local consent boundary, which also owns receipt ACK provenance.
type Intent struct {
	Contract     string                       `json:"contract"`
	Version      int                          `json:"version"`
	RootPath     string                       `json:"root_path"`
	RootIdentity string                       `json:"root_identity"`
	Receipt      destination.WorkspaceReceipt `json:"receipt"`
	Baseline     handoff.Export               `json:"baseline"`
	CaptureID    string                       `json:"capture_id"`
	PolicyDigest string                       `json:"policy_digest"`
	Paths        []string                     `json:"paths"`
	Excluded     []string                     `json:"excluded"`
}

func (i Intent) validate() error {
	if i.Contract != IntentContract || i.Version != Version {
		return ErrRequest
	}
	return validateData(destination.RootRef{Path: i.RootPath, Identity: i.RootIdentity}, i.Receipt, i.Baseline, i.CaptureID, i.PolicyDigest, i.Paths, i.Excluded)
}

func (i Intent) Digest() (string, error) {
	if err := i.validate(); err != nil {
		return "", err
	}
	b, err := json.Marshal(i)
	if err != nil || len(b) > MaxIntentBytes {
		return "", ErrRequest
	}
	return canonicalDigest(i), nil
}

func (i Intent) Authorize(confirmDigest string, acknowledge, quiescent bool) (Request, error) {
	d, err := i.Digest()
	if err != nil {
		return Request{}, err
	}
	if confirmDigest != d || !acknowledge || !quiescent {
		return Request{}, ErrApproval
	}
	r := Request{Root: destination.RootRef{Path: i.RootPath, Identity: i.RootIdentity}, Receipt: i.Receipt,
		Baseline: i.Baseline, CaptureID: i.CaptureID,
		CurrentApproval: handoff.Approval{Approved: true, Digest: i.PolicyDigest, Paths: i.Paths}, Excluded: i.Excluded,
		Confirmed: true, AcknowledgedWorkspace: true, Quiescent: true}
	if err := r.Validate(); err != nil {
		return Request{}, err
	}
	return cloneRequest(r), nil
}

// DecodeIntent requires actual EOF. It never reads configuration, environment,
// arbitrary arguments, source files or on-disk acknowledgment records.
func DecodeIntent(in io.Reader) (Intent, error) {
	if in == nil {
		return Intent{}, ErrRequest
	}
	b, err := io.ReadAll(io.LimitReader(in, MaxIntentBytes+1))
	if err != nil {
		return Intent{}, ErrIO
	}
	if len(b) > MaxIntentBytes {
		return Intent{}, ErrRequest
	}
	// Keep large nested values raw until their independent bounds are established.
	raw, err := rawFields(b, "contract", "version", "root_path", "root_identity", "receipt", "baseline", "capture_id", "policy_digest", "paths", "excluded")
	if err != nil {
		return Intent{}, ErrRequest
	}
	if _, err := handoff.DecodeExport(raw["baseline"]); err != nil {
		return Intent{}, ErrRequest
	}
	if len(raw["paths"])+len(raw["excluded"]) > MaxPolicyBytes || preflightStrings(raw["paths"]) != nil || preflightStrings(raw["excluded"]) != nil {
		return Intent{}, ErrRequest
	}
	var i Intent
	if completeJSON(b, &i) != nil {
		return Intent{}, ErrRequest
	}
	if err := i.validate(); err != nil {
		return Intent{}, err
	}
	return i, nil
}

// Bound the root key set before retaining raw nested values. In particular, the
// standard decoder's case-insensitive struct aliases must not let a later alias
// hide an oversized earlier inventory from its independent preflight.
func rawFields(b []byte, names ...string) (map[string]json.RawMessage, error) {
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	fields := make(map[string]json.RawMessage, len(names))
	d := json.NewDecoder(bytes.NewReader(b))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, ErrProtocol
	}
	for d.More() {
		t, err := d.Token()
		name, ok := t.(string)
		if err != nil || !ok || !allowed[name] || fields[name] != nil {
			return nil, ErrProtocol
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, ErrProtocol
		}
		fields[name] = value
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') || len(fields) != len(names) {
		return nil, ErrProtocol
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrProtocol
	}
	return fields, nil
}

func preflightStrings(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	t, err := d.Token()
	if err != nil || t != json.Delim('[') {
		return ErrRequest
	}
	n := 0
	for d.More() {
		n++
		if n > handoff.MaxFiles {
			return ErrRequest
		}
		t, err = d.Token()
		if _, ok := t.(string); err != nil || !ok {
			return ErrRequest
		}
	}
	t, err = d.Token()
	if err != nil || t != json.Delim(']') {
		return ErrRequest
	}
	if _, err = d.Token(); err != io.EOF {
		return ErrRequest
	}
	return nil
}

// After nested preflights, strict decoding plus value equality makes every field
// mandatory, even zero counts and empty arrays. Key order/whitespace stay free.
func completeJSON(b []byte, out any) error {
	if strictjson.Decode(b, out) != nil {
		return ErrProtocol
	}
	canonical, err := json.Marshal(out)
	if err != nil {
		return ErrProtocol
	}
	decode := func(b []byte) (any, error) {
		var v any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		err := d.Decode(&v)
		return v, err
	}
	a, err := decode(b)
	c, other := decode(canonical)
	if err != nil || other != nil || !reflect.DeepEqual(a, c) {
		return ErrProtocol
	}
	return nil
}
