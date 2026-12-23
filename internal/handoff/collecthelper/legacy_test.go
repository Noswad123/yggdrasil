package collecthelper_test

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"runtime"
	"testing"

	"yggdrasil/internal/handoff/helper"
)

// Import only the independent legacy helper, never the Git-backed workflows.
func TestLegacyCapabilitiesRemainIndependent(t *testing.T) {
	var out bytes.Buffer
	if helper.Run(context.Background(), []string{"capabilities"}, nil, &out) != 0 {
		t.Fatal("legacy capabilities failed")
	}
	var r helper.Response
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	want := []string{"capabilities", "verify-stream"}
	if runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") {
		want = append(want, "inspect-root", "receive")
	}
	if r.Contract != helper.Contract || r.Capabilities == nil || !reflect.DeepEqual(r.Capabilities.Commands, want) || r.Capabilities.MaxResponseBytes != 64<<10 {
		t.Fatalf("legacy contract changed: %+v", r)
	}
}
