package coordinator

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"

	"yggdrasil/internal/strictjson"
)

// DecodeSendPlan accepts only a complete plain send plan. Decoding performs no
// negotiation or effects and grants neither approval nor execution authority.
// Acquisition and JSON errors return ErrRequest; shape/digest errors return
// ValidatePlan's ErrStale. Every failure returns a zero SendPlan.
func DecodeSendPlan(reader io.Reader) (SendPlan, error) {
	if reader == nil {
		return SendPlan{}, ErrRequest
	}
	data, err := io.ReadAll(io.LimitReader(reader, MaxPlanBytes+1))
	if err != nil || len(data) > MaxPlanBytes {
		return SendPlan{}, ErrRequest
	}
	var plan SendPlan
	if strictjson.Decode(data, &plan) != nil {
		return SendPlan{}, ErrRequest
	}
	encoded, err := json.Marshal(plan)
	if err != nil || len(encoded) > MaxPlanBytes {
		return SendPlan{}, ErrRequest
	}
	// No plan fields use omitempty: equality requires even false, zero, and
	// empty-array fields recursively, without rounding integers through float64.
	decode := func(data []byte) (any, error) {
		var value any
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		err := d.Decode(&value)
		return value, err
	}
	input, err := decode(data)
	if err != nil {
		return SendPlan{}, ErrRequest
	}
	canonical, err := decode(encoded)
	if err != nil || !reflect.DeepEqual(input, canonical) {
		return SendPlan{}, ErrRequest
	}
	if err := ValidatePlan(plan); err != nil {
		return SendPlan{}, err
	}
	return plan, nil
}
