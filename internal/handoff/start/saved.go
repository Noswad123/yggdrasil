package start

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"reflect"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/strictjson"
	"yggdrasil/internal/worktree"
)

func planDigest(plan PreviewPlan) (string, error) {
	plan.Digest = ""
	data, err := json.Marshal(plan)
	if err != nil || len(data) > MaxPreviewBytes {
		return "", ErrBounds
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// validPreviewVersion checks only saved intent; it never samples the current root.
func validPreviewVersion(plan PreviewPlan) bool {
	if plan.Contract == PreviewContract && plan.Version == Version {
		return plan.RootCreation == nil
	}
	return plan.Contract == PreviewContractV2 && plan.Version == PreviewVersionV2 &&
		plan.RootCreation != nil && plan.RootCreation.Validate(plan.OperationRoot) == nil
}

// DecodePreview accepts only a complete plain local plan or the successful
// preview CLI envelope, with the one expected error:null field. No remote payload
// or digest establishes operator confirmation or execution authority.
func DecodePreview(reader io.Reader) (PreviewPlan, error) {
	data, err := io.ReadAll(io.LimitReader(reader, MaxPreviewBytes+1))
	if err != nil || len(data) > MaxPreviewBytes {
		return PreviewPlan{}, ErrBounds
	}
	d := json.NewDecoder(bytes.NewReader(data))
	opening, err := d.Token()
	if err != nil || opening != json.Delim('{') {
		return PreviewPlan{}, ErrRequest
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return PreviewPlan{}, ErrRequest
		}
		name, ok := key.(string)
		if !ok || fields[name] != nil {
			return PreviewPlan{}, ErrRequest
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return PreviewPlan{}, ErrRequest
		}
		fields[name] = value
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return PreviewPlan{}, ErrRequest
	}
	if _, err := d.Token(); err != io.EOF {
		return PreviewPlan{}, ErrRequest
	}
	var contract string
	if json.Unmarshal(fields["contract"], &contract) != nil {
		return PreviewPlan{}, ErrRequest
	}
	if contract == "ygg.handoff.cli.v1" {
		if len(fields) != 6 || !bytes.Equal(bytes.TrimSpace(fields["error"]), []byte("null")) {
			return PreviewPlan{}, ErrRequest
		}
		delete(fields, "error")
		normalized, _ := json.Marshal(fields)
		var envelope struct {
			Contract    string          `json:"contract"`
			Version     int             `json:"version"`
			Disposition string          `json:"disposition"`
			Warning     string          `json:"warning"`
			Plan        json.RawMessage `json:"plan"`
		}
		if strictjson.Decode(normalized, &envelope) != nil || envelope.Version != Version || envelope.Disposition != "preview_only" || len(envelope.Warning) == 0 {
			return PreviewPlan{}, ErrRequest
		}
		data = envelope.Plan
	}
	var plan PreviewPlan
	if strictjson.Decode(data, &plan) != nil {
		return PreviewPlan{}, ErrRequest
	}
	if !validPreviewVersion(plan) || plan.Disposition != "preview_only" || !operationID.MatchString(plan.OperationID) || len(plan.Files) == 0 || len(plan.Files) > handoff.MaxFiles {
		return PreviewPlan{}, ErrRequest
	}
	encoded, err := json.Marshal(plan)
	if err != nil || len(encoded) > MaxPreviewBytes {
		return PreviewPlan{}, ErrBounds
	}
	decode := func(data []byte) any {
		var v any
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		if d.Decode(&v) != nil {
			return nil
		}
		return v
	}
	if !reflect.DeepEqual(decode(data), decode(encoded)) {
		return PreviewPlan{}, ErrRequest
	}
	hash, err := planDigest(plan)
	if err != nil || hash != plan.Digest {
		return PreviewPlan{}, ErrStale
	}
	inner, err := json.Marshal(plan.Worktree)
	if err != nil {
		return PreviewPlan{}, ErrRequest
	}
	lifecycle, err := worktree.DecodeSavedPlan(bytes.NewReader(inner))
	if err != nil || lifecycle.Action != "create" || lifecycle.OperationID != plan.OperationID || lifecycle.RepoID != plan.Source.RepoID || lifecycle.SourceDir != plan.Source.SourceDir || lifecycle.BaseCommit != plan.Source.BaseCommit {
		return PreviewPlan{}, ErrRequest
	}
	plan.Worktree = lifecycle
	return plan, nil
}
