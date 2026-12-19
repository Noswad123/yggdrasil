package strictjson

import "testing"

func TestClosedLosslessDecode(t *testing.T) {
	type child struct {
		Enabled bool `json:"enabled"`
	}
	type record struct {
		Name  string `json:"name"`
		Child child  `json:"child"`
	}
	for _, raw := range []string{
		`{"name":"literal-�","child":{"enabled":true}}`,
		`{"name":"\ud83d\ude00","child":{"enabled":false}}`,
		`{"name":"\\ud800","child":{"enabled":true}}`,
	} {
		var out record
		if err := Decode([]byte(raw), &out); err != nil {
			t.Fatal("valid JSON refused", err)
		}
	}
	for _, raw := range []string{
		`{"NAME":"x","child":{"enabled":true}}`,
		`{"name":"x","NAME":"y","child":{"enabled":true}}`,
		`{"name":"x","name":"y","child":{"enabled":true}}`,
		`{"name":"x","child":{"ENABLED":true}}`,
		`{"name":"x","child":{"enabled":null}}`,
		`{"name":"\ud800","child":{"enabled":true}}`,
		`{"name":"\udfff","child":{"enabled":true}}`,
		`{"name":"x","child":{"enabled":true,"extra":0}}`,
		`{"name":"x","child":{"enabled":true}}{}`,
		"{\"name\":\"\xff\",\"child\":{\"enabled\":true}}",
	} {
		var out record
		if err := Decode([]byte(raw), &out); err == nil {
			t.Fatal("unsafe JSON accepted")
		}
	}
}
