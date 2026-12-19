package worktree

import (
	"encoding/json"
	"reflect"
	"unicode/utf8"
)

// OriginalIntent records caller choices without resolving branch/path/base
// defaults. Request correlation, preview/apply and expected guards are excluded.
type OriginalIntent struct {
	Action    string          `json:"action"`
	SourceDir string          `json:"source_dir"`
	Params    json.RawMessage `json:"params"`
	DataRoot  string          `json:"data_root"`
	StateRoot string          `json:"state_root"`
}

func stateStringsValid(v reflect.Value, depth int) bool {
	if depth > 32 {
		return false
	}
	if !v.IsValid() {
		return true
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return true
		}
		return stateStringsValid(v.Elem(), depth+1)
	case reflect.String:
		return utf8.ValidString(v.String())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !stateStringsValid(v.Field(i), depth+1) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		if v.Type() == reflect.TypeOf(json.RawMessage{}) {
			return utf8.Valid(v.Bytes())
		}
		for i := 0; i < v.Len(); i++ {
			if !stateStringsValid(v.Index(i), depth+1) {
				return false
			}
		}
	}
	return true
}

func marshalState(value any) ([]byte, error) {
	if !stateStringsValid(reflect.ValueOf(value), 0) {
		return nil, ErrStateBlocked
	}
	b, err := json.Marshal(value)
	if err != nil {
		return nil, ErrStateBlocked
	}
	return b, nil
}

func canonicalIntent(intent OriginalIntent) (OriginalIntent, string, error) {
	if !validPathInput(intent.SourceDir) || !validPathInput(intent.DataRoot) || !validPathInput(intent.StateRoot) || len(intent.Params) == 0 || len(intent.Params) > MaxRequestBytes {
		return OriginalIntent{}, "", ErrOperationConflict
	}
	var params any
	switch intent.Action {
	case registerExistingAction:
		if _, err := decodeExistingRegistrationParams(intent); err != nil {
			return OriginalIntent{}, "", err
		}
		params = &existingRegistrationParams{}
	case "create":
		params = &CreateParams{}
	case "remove":
		params = &RemoveParams{}
	case attachmentRetryAction:
		if _, err := decodeAttachmentRetryParams(intent); err != nil {
			return OriginalIntent{}, "", err
		}
		params = &attachmentRetryParams{}
	case hostedOpenAction:
		if _, err := decodeHostedOpenParams(intent); err != nil {
			return OriginalIntent{}, "", err
		}
		params = &hostedOpenParams{}
	default:
		return OriginalIntent{}, "", ErrOperationConflict
	}
	if strictJSON(intent.Params, params) != nil {
		return OriginalIntent{}, "", ErrOperationConflict
	}
	b, err := marshalState(params)
	if err != nil {
		return OriginalIntent{}, "", err
	}
	intent.Params = b
	b, err = marshalState(intent)
	if err != nil || len(b) > MaxRequestBytes {
		return OriginalIntent{}, "", ErrCapacityExceeded
	}
	return intent, digest(string(b)), nil
}

func (e Engine) originalIntent(req Request, params any) (OriginalIntent, string, error) {
	b, err := marshalState(params)
	if err != nil {
		return OriginalIntent{}, "", err
	}
	return canonicalIntent(OriginalIntent{Action: req.Action, SourceDir: req.SourceDir, Params: b, DataRoot: e.DataRoot, StateRoot: e.StateRoot})
}

func planDigest(plan Plan) (string, error) {
	plan.Digest = ""
	b, err := marshalState(plan)
	if err != nil || len(b) > MaxRequestBytes {
		return "", ErrCapacityExceeded
	}
	var checked Plan
	if strictJSON(b, &checked) != nil {
		return "", ErrStateBlocked
	}
	return digest(string(b)), nil
}
