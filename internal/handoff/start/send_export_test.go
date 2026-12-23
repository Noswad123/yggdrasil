//go:build linux && (amd64 || arm64)

package start

import (
	"context"
	"testing"
	"time"
)

// LocalReadyFixtureForSendTest is TESTONLY: export the real local producer to
// start_test without importing send here or adding a runtime dependency/API.
func LocalReadyFixtureForSendTest(t *testing.T) (Profile, LocalResult) {
	t.Helper()
	p, plan, approval, deps := localFixture(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := executeLocal(ctx, p, plan, approval, deps)
	if err != nil || !readySuccess(result) {
		t.Fatalf("real local Start fixture: disposition=%s err=%v", result.Disposition, err)
	}
	return p, result
}
