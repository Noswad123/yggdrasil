package helper

import (
	"bytes"
	"encoding/json"
	"io"
)

// DecodeCapabilities accepts only the complete, inactive legacy capability
// envelope. The caller owns interruption of a blocking reader.
func DecodeCapabilities(in io.Reader) (Capabilities, error) {
	fail := func() (Capabilities, error) { return Capabilities{}, ErrReceiveUnknown }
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
	fields, err := receiveObject(data, "contract", "version", "disposition", "capabilities", "verification", "error")
	if err != nil {
		return fail()
	}
	var contract, disposition string
	var version int
	for name, out := range map[string]any{"contract": &contract, "version": &version, "disposition": &disposition} {
		if receiveComplete(fields[name], out) != nil {
			return fail()
		}
	}
	if contract != Contract || version != 1 || disposition != "capabilities" ||
		!bytes.Equal(bytes.TrimSpace(fields["verification"]), []byte("null")) ||
		!bytes.Equal(bytes.TrimSpace(fields["error"]), []byte("null")) {
		return fail()
	}
	caps, err := receiveObject(fields["capabilities"], "commands", "transfer_version", "manifest_contract", "verification_contract", "actual_eof_required", "destination_receive", "source_apply", "max_manifest_bytes", "max_files", "max_file_bytes", "max_total_bytes", "max_response_bytes", "attempt_seconds", "os", "arch", "receive_contract", "receive_qualification", "destination_policy_digest", "staging_policy_digest")
	if err != nil {
		return fail()
	}
	// Bound and validate the array before the strict decoder allocates its slice.
	d := json.NewDecoder(bytes.NewReader(caps["commands"]))
	if token, err := d.Token(); err != nil || token != json.Delim('[') {
		return fail()
	}
	seen := make(map[string]bool, 8)
	for d.More() {
		if len(seen) == 8 {
			return fail()
		}
		token, err := d.Token()
		command, ok := token.(string)
		if err != nil || !ok || len(command) == 0 || len(command) > 64 || seen[command] {
			return fail()
		}
		for i, c := range command {
			if !(c >= 'a' && c <= 'z' || i > 0 && (c >= '0' && c <= '9' || c == '-')) {
				return fail()
			}
		}
		seen[command] = true
	}
	if token, err := d.Token(); err != nil || token != json.Delim(']') {
		return fail()
	}
	if _, err := d.Token(); err != io.EOF {
		return fail()
	}
	var result Capabilities
	if receiveComplete(fields["capabilities"], &result) != nil {
		return fail()
	}
	return result, nil
}
