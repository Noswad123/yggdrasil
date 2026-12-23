package send

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"reflect"
	"unicode/utf8"

	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/strictjson"
)

// hashValue uses typed JSON for evidence and sorted-key JSON with the top-level
// digest member excluded for review/intent digests. Input text is never hashed.
func hashValue(value any, limit int, excludeDigest bool) (string, error) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > limit {
		return "", ErrBounds
	}
	if excludeDigest {
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil {
			return "", ErrRequest
		}
		delete(fields, "digest")
		data, err = json.Marshal(fields)
		if err != nil || len(data)+76 > limit {
			return "", ErrBounds
		}
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func complete(data []byte, out any) bool {
	if strictjson.Decode(data, out) != nil {
		return false
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return false
	}
	decode := func(b []byte) any {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var v any
		if d.Decode(&v) != nil {
			return nil
		}
		return v
	}
	return reflect.DeepEqual(decode(data), decode(encoded))
}

// object preserves the original key spelling checks before any remarshal. Only
// specific envelope null slots may be removed before strict typed decoding.
func object(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) || len(data) > MaxReviewBytes {
		return nil, ErrRequest
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, ErrRequest
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		begin := d.InputOffset()
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return nil, ErrRequest
		}
		spelling := bytes.TrimSpace(data[begin:d.InputOffset()])
		spelling = bytes.TrimSpace(bytes.TrimPrefix(spelling, []byte(",")))
		var checked string
		if strictjson.Decode(spelling, &checked) != nil || checked != key {
			return nil, ErrRequest
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return nil, ErrRequest
		}
		fields[key] = raw
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return nil, ErrRequest
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrRequest
	}
	return fields, nil
}

// DecodeReview accepts a plain complete review or exactly the successful eight
// member send CLI envelope. No help/error/result variants or implicit nulls are
// accepted. A saved document is never execution or local-ready acknowledgment.
func DecodeReview(reader io.Reader) (Review, error) {
	if reader == nil {
		return Review{}, ErrRequest
	}
	data, err := io.ReadAll(io.LimitReader(reader, MaxReviewBytes+1))
	if err != nil || len(data) > MaxReviewBytes {
		return Review{}, ErrBounds
	}
	fields, err := object(data)
	if err != nil {
		return Review{}, err
	}
	var contract string
	if strictjson.Decode(fields["contract"], &contract) != nil {
		return Review{}, ErrRequest
	}
	if contract == "ygg.handoff.send-cli.v1" {
		if len(fields) != 8 {
			return Review{}, ErrRequest
		}
		for _, key := range []string{"preview", "result", "error"} {
			if !bytes.Equal(bytes.TrimSpace(fields[key]), []byte("null")) {
				return Review{}, ErrRequest
			}
			delete(fields, key)
		}
		normalized, _ := json.Marshal(fields)
		var envelope struct {
			Contract    string          `json:"contract"`
			Version     int             `json:"version"`
			Disposition string          `json:"disposition"`
			Warning     string          `json:"warning"`
			Review      json.RawMessage `json:"review"`
		}
		if !complete(normalized, &envelope) || envelope.Version != Version || envelope.Disposition != "review_only" || envelope.Warning == "" {
			return Review{}, ErrRequest
		}
		data = envelope.Review
	}
	var review Review
	if !complete(data, &review) {
		return Review{}, ErrRequest
	}
	// Reuse the coordinator's own complete closed saved-plan decoder, rather
	// than treating a matching outer digest as nested-plan validation.
	fields, err = object(data)
	if err != nil {
		return Review{}, err
	}
	plan, err := coordinator.DecodeSendPlan(bytes.NewReader(fields["plan"]))
	if err != nil {
		return Review{}, err
	}
	review.Plan = plan
	if err := ValidateReview(review); err != nil {
		return Review{}, err
	}
	return review, nil
}
