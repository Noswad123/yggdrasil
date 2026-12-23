package collect

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/strictjson"
)

// DecodeApplyPlan is transport admission only, never current-state authority.
func DecodeApplyPlan(reader io.Reader) (ApplyPlan, error) {
	if reader == nil {
		return ApplyPlan{}, ErrRequest
	}
	data, err := io.ReadAll(io.LimitReader(reader, MaxApplyBytes+1))
	if err != nil || len(data) > MaxApplyBytes {
		return ApplyPlan{}, ErrBounds
	}
	// An envelope has exactly these seven fields, including explicit null slots.
	var peek struct {
		Contract string `json:"contract"`
	}
	if json.Unmarshal(data, &peek) != nil {
		return ApplyPlan{}, ErrRequest
	}
	if peek.Contract == "ygg.handoff.apply-cli.v1" {
		fields, err := recoveryEnvelope(data)
		if err != nil || len(fields) != 7 {
			return ApplyPlan{}, ErrRequest
		}
		for _, key := range []string{"contract", "version", "disposition", "warning", "plan", "result", "error"} {
			if fields[key] == nil {
				return ApplyPlan{}, ErrRequest
			}
		}
		var version int
		var disposition, warning string
		if strictjson.Decode(fields["contract"], &peek.Contract) != nil || strictjson.Decode(fields["version"], &version) != nil || version != 1 || strictjson.Decode(fields["disposition"], &disposition) != nil || disposition != "review_only" || strictjson.Decode(fields["warning"], &warning) != nil || warning == "" || !bytes.Equal(bytes.TrimSpace(fields["result"]), []byte("null")) || !bytes.Equal(bytes.TrimSpace(fields["error"]), []byte("null")) {
			return ApplyPlan{}, ErrRequest
		}
		data = fields["plan"]
	}
	var p ApplyPlan
	if err := applyClosedShape(data, reflect.TypeOf(p), false, 0); err != nil {
		return ApplyPlan{}, err
	}
	if json.Unmarshal(data, &p) != nil || !completeEncoding(data, p) {
		return ApplyPlan{}, ErrRequest
	}
	if err := ValidateApplyPlan(p); err != nil {
		return ApplyPlan{}, err
	}
	return p, nil
}

// Inspect array counts before allocating typed records. This deliberately does
// not relax the repository-wide strict JSON decoder's null rules.
func applyClosedShape(raw []byte, typ reflect.Type, nullable bool, depth int) error {
	if depth > 16 || !utf8.Valid(raw) {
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
		seen := map[string]bool{}
		for d.More() {
			begin := d.InputOffset()
			t, e := d.Token()
			key, ok := t.(string)
			if e != nil || !ok || seen[key] {
				return ErrRequest
			}
			spelling := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(raw[begin:d.InputOffset()]), []byte(",")))
			var checked string
			if strictjson.Decode(spelling, &checked) != nil || checked != key {
				return ErrRequest
			}
			index := -1
			for i := 0; i < typ.NumField(); i++ {
				name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
				if name == "" {
					name = typ.Field(i).Name
				}
				if key == name {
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
			allow := typ == reflect.TypeOf(ApplyStep{}) && (key == "before" || key == "after")
			if err := applyClosedShape(value, typ.Field(index).Type, allow, depth+1); err != nil {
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
		limit := handoff.MaxFiles
		if typ.Elem() == reflect.TypeOf(ApplyBinding{}) {
			limit = 2*handoff.MaxFiles + 1
		}
		count := 0
		for d.More() {
			count++
			if count > limit {
				return ErrBounds
			}
			var value json.RawMessage
			if d.Decode(&value) != nil {
				return ErrRequest
			}
			if err := applyClosedShape(value, typ.Elem(), false, depth+1); err != nil {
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
		if strictjson.Decode(raw, reflect.New(typ).Interface()) != nil {
			return ErrRequest
		}
	}
	return nil
}
