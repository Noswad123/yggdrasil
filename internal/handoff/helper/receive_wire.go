package helper

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strconv"
	"strings"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/strictjson"
)

const ReceiveContract = "ygg.handoff.receive-helper.v1"

// ErrReceiveUnknown never conveys retry permission: destination effects may exist.
var ErrReceiveUnknown = errors.New("receive outcome unknown")

type RootInspection struct {
	Identity                string `json:"identity"`
	DestinationPolicyDigest string `json:"destination_policy_digest"`
	StagingPolicyDigest     string `json:"staging_policy_digest"`
	BackingQualified        bool   `json:"backing_qualified"`
}

type StageWire struct {
	Contract    string                        `json:"contract"`
	Disposition string                        `json:"disposition"`
	Namespace   string                        `json:"namespace"`
	Creation    string                        `json:"creation"`
	Transfer    string                        `json:"transfer"`
	Publication string                        `json:"publication"`
	Receipt     *destination.WorkspaceReceipt `json:"receipt"`
}

type ReceiveResponse struct {
	Contract    string          `json:"contract"`
	Version     int             `json:"version"`
	Disposition string          `json:"disposition"`
	Inspection  *RootInspection `json:"inspection"`
	Staging     *StageWire      `json:"staging"`
	Error       *Problem        `json:"error"`
}

type ProcessExit struct {
	Known bool
	Code  int
}

type ReceiptExpectation struct {
	Transfer                transfer.Expected
	DestinationPolicyDigest string
	StagingPolicyDigest     string
}

// receiveObject handles only the fixed nullable boundaries. Every member is
// required; duplicates are checked before a map could discard them.
func receiveObject(data []byte, names ...string) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return nil, ErrReceiveUnknown
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	fields := make(map[string]json.RawMessage, len(names))
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok || !allowed[name] || fields[name] != nil {
			return nil, ErrReceiveUnknown
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return nil, ErrReceiveUnknown
		}
		fields[name] = raw
	}
	if token, err = d.Token(); err != nil || token != json.Delim('}') || len(fields) != len(names) {
		return nil, ErrReceiveUnknown
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, ErrReceiveUnknown
	}
	return fields, nil
}

// Strict decoding rejects nulls and aliases; canonical comparison also catches
// omitted zero-valued fields. This is only used for non-null wire models.
func receiveComplete(data []byte, out any) error {
	if strictjson.Decode(data, out) != nil {
		return ErrReceiveUnknown
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return ErrReceiveUnknown
	}
	decode := func(b []byte) any {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var value any
		_ = d.Decode(&value)
		return value
	}
	if !reflect.DeepEqual(decode(data), decode(encoded)) {
		return ErrReceiveUnknown
	}
	return nil
}

func receiveDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func receiveRootIdentity(s string) bool {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 16, 64)
		if err != nil || strconv.FormatUint(n, 16) != part || i > 0 && n == 0 {
			return false
		}
	}
	return true
}

// DecodeReceiveResponse consumes through actual EOF, including whitespace in the
// byte limit. The caller owns interruption of blocking readers. Observations from
// failure responses are not acknowledgements or permission to repeat an attempt.
func DecodeReceiveResponse(in io.Reader) (ReceiveResponse, error) {
	fail := func() (ReceiveResponse, error) { return ReceiveResponse{}, ErrReceiveUnknown }
	if in == nil {
		return fail()
	}
	data := make([]byte, 0, MaxResponseBytes+1)
	var buffer [4096]byte
	stalls := 0
	for {
		limit := min(len(buffer), MaxResponseBytes+1-len(data))
		n, err := in.Read(buffer[:limit])
		if n < 0 || n > limit {
			return fail()
		}
		data = append(data, buffer[:n]...)
		if len(data) > MaxResponseBytes {
			return fail()
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail()
		}
		if n == 0 {
			stalls++
			if stalls >= 100 {
				return fail()
			}
		} else {
			stalls = 0
		}
	}
	fields, err := receiveObject(data, "contract", "version", "disposition", "inspection", "staging", "error")
	if err != nil {
		return fail()
	}
	var result ReceiveResponse
	for name, out := range map[string]any{"contract": &result.Contract, "version": &result.Version, "disposition": &result.Disposition} {
		if receiveComplete(fields[name], out) != nil {
			return fail()
		}
	}
	if result.Contract != ReceiveContract || result.Version != 1 {
		return fail()
	}
	isNull := func(raw []byte) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }
	if !isNull(fields["inspection"]) {
		result.Inspection = new(RootInspection)
		if receiveComplete(fields["inspection"], result.Inspection) != nil {
			return fail()
		}
	}
	if !isNull(fields["error"]) {
		result.Error = new(Problem)
		if receiveComplete(fields["error"], result.Error) != nil {
			return fail()
		}
	}
	if !isNull(fields["staging"]) {
		stage, err := receiveObject(fields["staging"], "contract", "disposition", "namespace", "creation", "transfer", "publication", "receipt")
		if err != nil {
			return fail()
		}
		s := new(StageWire)
		for name, out := range map[string]any{"contract": &s.Contract, "disposition": &s.Disposition, "namespace": &s.Namespace, "creation": &s.Creation, "transfer": &s.Transfer, "publication": &s.Publication} {
			if receiveComplete(stage[name], out) != nil {
				return fail()
			}
		}
		if s.Contract != "ygg.handoff.destination-stage.v1" {
			return fail()
		}
		if !isNull(stage["receipt"]) {
			s.Receipt = new(destination.WorkspaceReceipt)
			if receiveComplete(stage["receipt"], s.Receipt) != nil {
				return fail()
			}
		}
		result.Staging = s
	}
	switch result.Disposition {
	case "root_inspected":
		i := result.Inspection
		if i == nil || result.Staging != nil || result.Error != nil || i.BackingQualified || !receiveRootIdentity(i.Identity) || !receiveDigest(i.DestinationPolicyDigest) || !receiveDigest(i.StagingPolicyDigest) {
			return fail()
		}
	case "receiver_ready":
		if result.Inspection != nil || result.Error != nil || result.Staging == nil {
			return fail()
		}
	case "failed", "refused", "partial", "publication_unknown", "existing_workspace":
		// Preserve observations without promoting them to successful completion.
	default:
		return fail()
	}
	return result, nil
}

// AcceptReceive binds an ACK to a trusted local manifest and observed process
// exit. No failure returns a partial receipt, native error, or retry advice.
func AcceptReceive(in io.Reader, manifest handoff.Export, expected ReceiptExpectation, exit ProcessExit) (destination.WorkspaceReceipt, error) {
	fail := func() (destination.WorkspaceReceipt, error) { return destination.WorkspaceReceipt{}, ErrReceiveUnknown }
	digest, err := manifest.Digest()
	e := expected.Transfer
	if err != nil || e.Validate() != nil || !receiveDigest(expected.DestinationPolicyDigest) || !receiveDigest(expected.StagingPolicyDigest) ||
		e.OperationID != manifest.OperationID || e.WorkspaceID != manifest.WorkspaceID || e.Incarnation != manifest.Incarnation || e.PolicyDigest != manifest.PolicyDigest || e.ManifestDigest != digest {
		return fail()
	}
	if !exit.Known || exit.Code != 0 {
		return fail()
	}
	response, err := DecodeReceiveResponse(in)
	if err != nil || response.Disposition != "receiver_ready" || response.Inspection != nil || response.Error != nil || response.Staging == nil {
		return fail()
	}
	s := response.Staging
	if s.Contract != "ygg.handoff.destination-stage.v1" || s.Disposition != "receiver_ready" || s.Creation != "created" || s.Transfer != "verified" || s.Publication != "acknowledged" || s.Namespace != "workspace-"+e.WorkspaceID || s.Receipt == nil {
		return fail()
	}
	r := *s.Receipt
	var total int64
	for _, file := range manifest.Files {
		total += file.Size
	}
	if r.Contract != "ygg.handoff.workspace-receipt.v1" || r.Version != 1 || r.Disposition != "receiver_ready" ||
		r.OperationID != e.OperationID || r.WorkspaceID != e.WorkspaceID || r.Incarnation != e.Incarnation ||
		r.PolicyDigest != e.PolicyDigest || r.ManifestDigest != digest || r.DestinationPolicyDigest != expected.DestinationPolicyDigest || r.StagingPolicyDigest != expected.StagingPolicyDigest || r.Files != len(manifest.Files) || r.Bytes != total {
		return fail()
	}
	return r, nil
}
