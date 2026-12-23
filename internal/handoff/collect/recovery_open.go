package collect

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"unicode/utf8"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/strictjson"
)

// RecoveryInspection owns read-only evidence, not an apply grant. Stable,
// cooperating writers are required; sampled proofs are not a filesystem CAS.
// It must not be used concurrently with caller mutations of its input metadata.
type RecoveryInspection struct {
	mu         sync.Mutex
	data       *recoveryOpened
	receipt    RecoveryReceipt
	baseline   handoff.Export
	collection handoff.Collection
	manifest   handoff.Export
	checkout   start.CheckoutProof
	ref        RecoveryRef
	closed     bool
	closeErr   error
}

func (r *RecoveryInspection) Receipt() RecoveryReceipt { return r.receipt }
func (r *RecoveryInspection) Baseline() handoff.Export {
	m := r.baseline
	m.Files = append([]handoff.File{}, m.Files...)
	return m
}
func (r *RecoveryInspection) Collection() handoff.Collection {
	c := r.collection
	c.Files = append([]handoff.File{}, c.Files...)
	c.Changes = append([]handoff.Change{}, c.Changes...)
	return c
}
func (r *RecoveryInspection) Manifest() handoff.Export {
	m := r.manifest
	m.Files = append([]handoff.File{}, m.Files...)
	return m
}
func (r *RecoveryInspection) Checkout() start.CheckoutProof { return r.checkout }
func (r *RecoveryInspection) Ref() RecoveryRef              { return r.ref }

// recoveryClosedDecode is deliberately local: legacy report file slots and the
// Result.review slot are nullable, unlike strict request JSON. Every other field
// is required, exact-case, non-null and closed, including required zero values.
func recoveryClosedDecode(data []byte, out any) error {
	if len(data) > MaxApplyBytes || !utf8.Valid(data) {
		return ErrRequest
	}
	var shape func([]byte, reflect.Type, bool, int) error
	shape = func(raw []byte, typ reflect.Type, nullable bool, depth int) error {
		if depth > 16 {
			return ErrBounds
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			if nullable {
				return nil
			}
			return ErrRequest
		}
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch typ.Kind() {
		case reflect.Struct:
			d := json.NewDecoder(bytes.NewReader(raw))
			if t, e := d.Token(); e != nil || t != json.Delim('{') {
				return ErrRequest
			}
			seen := make(map[string]bool, typ.NumField())
			for d.More() {
				begin := d.InputOffset()
				t, e := d.Token()
				key, ok := t.(string)
				if e != nil || !ok || seen[key] {
					return ErrRequest
				}
				spelling := bytes.TrimSpace(raw[begin:d.InputOffset()])
				spelling = bytes.TrimSpace(bytes.TrimPrefix(spelling, []byte(",")))
				var checked string
				if strictjson.Decode(spelling, &checked) != nil || checked != key {
					return ErrRequest
				}
				index := -1
				for i := 0; i < typ.NumField(); i++ {
					if strings.Split(typ.Field(i).Tag.Get("json"), ",")[0] == key {
						index = i
						break
					}
				}
				if index < 0 {
					return ErrRequest
				}
				seen[key] = true
				var value json.RawMessage
				if d.Decode(&value) != nil {
					return ErrRequest
				}
				allow := typ == reflect.TypeOf(Result{}) && key == "review" || typ == reflect.TypeOf(Row{}) && (key == "baseline" || key == "local" || key == "returned")
				if err := shape(value, typ.Field(index).Type, allow, depth+1); err != nil {
					return err
				}
			}
			if t, e := d.Token(); e != nil || t != json.Delim('}') || len(seen) != typ.NumField() {
				return ErrRequest
			}
			if _, e := d.Token(); e != io.EOF {
				return ErrRequest
			}
		case reflect.Slice:
			d := json.NewDecoder(bytes.NewReader(raw))
			if t, e := d.Token(); e != nil || t != json.Delim('[') {
				return ErrRequest
			}
			count := 0
			limit := handoff.MaxChanges
			if typ.Elem() == reflect.TypeOf(handoff.File{}) {
				limit = handoff.MaxFiles
			}
			for d.More() {
				count++
				if count > limit {
					return ErrBounds
				}
				var value json.RawMessage
				if d.Decode(&value) != nil {
					return ErrRequest
				}
				if err := shape(value, typ.Elem(), false, depth+1); err != nil {
					return err
				}
			}
			if t, e := d.Token(); e != nil || t != json.Delim(']') {
				return ErrRequest
			}
			if _, e := d.Token(); e != io.EOF {
				return ErrRequest
			}
		default:
			v := reflect.New(typ)
			if strictjson.Decode(raw, v.Interface()) != nil {
				return ErrRequest
			}
		}
		return nil
	}
	t := reflect.TypeOf(out)
	if t == nil || t.Kind() != reflect.Pointer {
		return ErrRequest
	}
	if err := shape(data, t.Elem(), false, 0); err != nil {
		return err
	}
	if json.Unmarshal(data, out) != nil || !completeEncoding(data, out) {
		return ErrRequest
	}
	return nil
}

// DecodeCollectResult accepts only a complete saved CLI result envelope. JSON
// cannot prove original output delivery or exit status: OpenRecovery separately
// requires the caller's assertion that recovery completion was observed. A
// verified conflict/unknown recovery may legitimately have overall exit status 1.
func DecodeCollectResult(reader io.Reader) (Result, error) {
	if reader == nil {
		return Result{}, ErrRequest
	}
	data, err := io.ReadAll(io.LimitReader(reader, MaxApplyBytes+1))
	if err != nil || len(data) > MaxApplyBytes {
		return Result{}, ErrBounds
	}
	// Raw top slots are split without repairing keys or accepting duplicates.
	fields, err := recoveryEnvelope(data)
	if err != nil {
		return Result{}, err
	}
	var contract string
	if strictjson.Decode(fields["contract"], &contract) != nil {
		return Result{}, ErrRequest
	}
	remote := contract == "ygg.handoff.collect-remote-cli.v1"
	if !remote && contract != "ygg.handoff.collect-cli.v1" {
		return Result{}, ErrRequest
	}
	want := 7
	if remote {
		want++
	}
	if len(fields) != want || !bytes.Equal(bytes.TrimSpace(fields["preview"]), []byte("null")) {
		return Result{}, ErrRequest
	}
	if remote && !bytes.Equal(bytes.TrimSpace(fields["review"]), []byte("null")) {
		return Result{}, ErrRequest
	}
	for k := range fields {
		if k != "contract" && k != "version" && k != "disposition" && k != "warning" && k != "preview" && k != "result" && k != "error" && !(remote && k == "review") {
			return Result{}, ErrRequest
		}
	}
	var version int
	var disposition, warning string
	var result Result
	if strictjson.Decode(fields["version"], &version) != nil || version != 1 || strictjson.Decode(fields["disposition"], &disposition) != nil || strictjson.Decode(fields["warning"], &warning) != nil || warning == "" {
		return Result{}, ErrRequest
	}
	if err := recoveryClosedDecode(fields["result"], &result); err != nil {
		return Result{}, err
	}
	if err := validateRecoveryResult(result); err != nil {
		return Result{}, err
	}
	if disposition != result.Disposition {
		return Result{}, ErrRequest
	}
	clean := disposition == "recovery_verified_review_clean"
	if bytes.Equal(bytes.TrimSpace(fields["error"]), []byte("null")) {
		if !clean {
			return Result{}, ErrRequest
		}
	} else {
		var problem struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if clean || recoveryClosedDecode(fields["error"], &problem) != nil || problem.Message == "" {
			return Result{}, ErrRequest
		}
		if disposition == "recovery_verified_conflicts" {
			if problem.Code != "conflict" {
				return Result{}, ErrRequest
			}
		} else if problem.Code != "local_unknown" && problem.Code != "canceled" && problem.Code != "timeout" && problem.Code != "bounds" {
			return Result{}, ErrRequest
		}
	}
	return result, nil
}

func recoveryEnvelope(data []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if !utf8.Valid(data) {
		return nil, ErrRequest
	}
	if t, e := d.Token(); e != nil || t != json.Delim('{') {
		return nil, ErrRequest
	}
	m := map[string]json.RawMessage{}
	for d.More() {
		begin := d.InputOffset()
		t, e := d.Token()
		key, ok := t.(string)
		if e != nil || !ok || m[key] != nil || len(m) >= 8 {
			return nil, ErrRequest
		}
		raw := bytes.TrimSpace(data[begin:d.InputOffset()])
		raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte(",")))
		var checked string
		if strictjson.Decode(raw, &checked) != nil || checked != key {
			return nil, ErrRequest
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, ErrRequest
		}
		m[key] = value
	}
	if t, e := d.Token(); e != nil || t != json.Delim('}') {
		return nil, ErrRequest
	}
	if _, e := d.Token(); e != io.EOF {
		return nil, ErrRequest
	}
	return m, nil
}

func validateRecoveryResult(r Result) error {
	if r.Contract != "ygg.handoff.collect-result.v1" || r.Version != 1 || r.SourceApplied || !collectUUID.MatchString(r.OperationID) || !collectUUID.MatchString(r.CaptureID) || r.OperationID == r.CaptureID || r.Recovery == nil {
		return ErrRequest
	}
	if r.Disposition != "recovery_verified_review_clean" && r.Disposition != "recovery_verified_conflicts" && r.Disposition != "recovery_verified_local_unknown" {
		return ErrRequest
	}
	rr := r.Recovery
	if rr.Contract != "ygg.handoff.recovery.v1" || rr.Disposition != "verified" || rr.OperationID != r.OperationID || rr.CaptureID != r.CaptureID || !validCollectPath(rr.Directory) || rr.Files < 0 || rr.Files > handoff.MaxFiles || rr.Bytes < 0 || rr.Bytes > handoff.MaxTotalBytes || rr.Bytes > int64(rr.Files)*handoff.MaxFileBytes {
		return ErrRequest
	}
	seen := map[string]bool{}
	for _, id := range []string{rr.OperationID, rr.WorkspaceID, rr.Incarnation, rr.CaptureID} {
		if !collectUUID.MatchString(id) || seen[id] {
			return ErrRequest
		}
		seen[id] = true
	}
	for _, h := range []string{rr.BaselineDigest, rr.CollectionDigest, rr.PolicyDigest, rr.ManifestDigest} {
		if !collectHash.MatchString(h) {
			return ErrRequest
		}
	}
	if r.Review == nil {
		if r.Disposition != "recovery_verified_local_unknown" {
			return ErrRequest
		}
		return nil
	}
	v := r.Review
	if len(v.Rows) > handoff.MaxChanges || v.Rows == nil || v.Contract != "ygg.handoff.collect-review.v1" || v.Version != 1 || v.OperationID != r.OperationID || v.CaptureID != r.CaptureID || v.BaselineDigest != rr.BaselineDigest || v.CollectionDigest != rr.CollectionDigest || v.PolicyDigest != rr.PolicyDigest || v.SourceApplied || !collectHash.MatchString(v.Digest) || len(v.EvidenceScope) > 4096 || !utf8.ValidString(v.EvidenceScope) || v.EvidenceScope == "" {
		return ErrRequest
	}
	budget := MaxApplyBytes
	changes := make([]handoff.Change, 0, len(v.Rows))
	clean, conflict, unknown := 0, 0, 0
	for _, row := range v.Rows {
		for _, s := range []string{row.Path, row.Action, row.LocalState, row.Disposition, row.Reason} {
			if len(s) > handoff.MaxPathBytes {
				return ErrBounds
			}
		}
		changes = append(changes, handoff.Change{Path: row.Path, Action: row.Action})
		if row.Action != handoff.Add && row.Action != handoff.Modify && row.Action != handoff.Delete {
			return ErrRequest
		}
		for _, f := range []*handoff.File{row.Baseline, row.Local, row.Returned} {
			if f != nil {
				if len(f.Path) > handoff.MaxPathBytes || f.Path != row.Path || handoff.ValidateInventory([]handoff.File{*f}) != nil {
					return ErrRequest
				}
			}
		}
		if (row.LocalState == handoff.Present) != (row.Local != nil) || row.LocalState != handoff.Present && row.LocalState != handoff.Absent && row.LocalState != handoff.Unknown {
			return ErrRequest
		}
		if row.Action == handoff.Add && (row.Baseline != nil || row.Returned == nil) || row.Action == handoff.Modify && (row.Baseline == nil || row.Returned == nil) || row.Action == handoff.Delete && (row.Baseline == nil || row.Returned != nil) {
			return ErrRequest
		}
		switch row.Disposition {
		case "clean":
			clean++
			if row.Reason != "" {
				return ErrRequest
			}
		case "conflict":
			conflict++
			if row.Reason != "local_changed" && row.Reason != "local_missing" && row.Reason != "local_exists" {
				return ErrRequest
			}
		case "unknown":
			unknown++
			if row.Reason != "local_unavailable" && row.Reason != "checkout_changed" {
				return ErrRequest
			}
		default:
			return ErrRequest
		}
		matches := row.Baseline == nil && row.LocalState == handoff.Absent || row.Baseline != nil && row.Local != nil && *row.Baseline == *row.Local
		if row.Disposition == "clean" && !matches || row.Disposition == "conflict" && (matches || row.LocalState == handoff.Unknown) || row.Disposition == "unknown" && row.LocalState != handoff.Unknown {
			return ErrRequest
		}
		// Only bounded scalar/file metadata reaches the small row encoding.
		encoded, err := json.Marshal(row)
		if err != nil {
			return ErrRequest
		}
		budget -= len(encoded) + 1
		if budget < 0 {
			return ErrBounds
		}
	}
	// Collection applies the complete portable path rules to up to MaxChanges,
	// including cross-row case/normalization and file/ancestor collisions.
	shape := handoff.Collection{Contract: handoff.Contract, Version: 1, OperationID: rr.OperationID, WorkspaceID: rr.WorkspaceID, Incarnation: rr.Incarnation, CaptureID: rr.CaptureID, BaselineDigest: rr.BaselineDigest, Files: []handoff.File{}, Changes: changes}
	if shape.Validate() != nil {
		return ErrRequest
	}
	if v.Clean != clean || v.Conflicts != conflict || v.Unknown != unknown {
		return ErrRequest
	}
	want := "clean"
	if unknown > 0 || v.Disposition == "unknown" {
		want = "unknown"
	} else if conflict > 0 {
		want = "conflict"
	}
	if v.Disposition != want || r.Disposition == "recovery_verified_review_clean" && want != "clean" || r.Disposition == "recovery_verified_conflicts" && want != "conflict" {
		return ErrRequest
	}
	encoded, err := json.Marshal(r)
	if err != nil || len(encoded) > MaxApplyBytes {
		return ErrBounds
	}
	copy := *v
	copy.Digest = ""
	if collectDigest(copy) != v.Digest {
		return ErrRequest
	}
	return nil
}

// ValidateApplyInputs is pure admission shared with Apply. Old review metadata is
// bounded evidence only, never a claim about current source state or permission.
func ValidateApplyInputs(in ApplyInputs) error {
	if in.Profile.Validate() != nil || !collectUUID.MatchString(in.OperationID) || !collectUUID.MatchString(in.CaptureID) {
		return ErrRequest
	}
	if err := in.Policy.Validate(in.Profile); err != nil {
		return err
	}
	if start.ValidateLocalReady(in.Profile, in.OperationID, in.LocalReady) != nil {
		return ErrLocalReady
	}
	if !validCollectPath(in.RecoveryRoot) || strings.Count(in.RecoveryRoot, "/") >= handoff.MaxPathDepth {
		return ErrRequest
	}
	for _, root := range collectRoots(in.Profile) {
		if collectWithin(root, in.RecoveryRoot) || collectWithin(in.RecoveryRoot, root) {
			return ErrRequest
		}
	}
	if err := validateRecoveryResult(in.CollectResult); err != nil {
		return err
	}
	r := in.CollectResult.Recovery
	if in.CollectResult.OperationID != in.OperationID || in.CollectResult.CaptureID != in.CaptureID || r.BaselineDigest != in.LocalReady.PayloadReceipt.ManifestDigest || r.Directory != filepath.Join(in.RecoveryRoot, "collect-"+in.CaptureID) {
		return ErrStale
	}
	l := in.LocalReady
	for _, s := range []string{l.Contract, l.Disposition, l.OperationID, l.OperationPath, l.WorktreePath, l.Git, l.Payload, l.LifecycleDisposition, l.LifecycleErrorCode, l.PayloadReceipt.Contract, l.PayloadReceipt.OperationID, l.PayloadReceipt.Directory, l.PayloadReceipt.ManifestDigest} {
		if len(s) > 4096 {
			return ErrBounds
		}
	}
	return nil
}
