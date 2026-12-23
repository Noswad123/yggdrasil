//go:build linux && (amd64 || arm64)

package localpeer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/helper"
)

func TestLaunchPinnedExactInvocationAndNormalWait(t *testing.T) {
	for _, emptyEnv := range []bool{false, true} {
		t.Run(map[bool]string{false: "explicit", true: "empty"}[emptyEnv], func(t *testing.T) {
			c := processTestConfig(t, "environment")
			ctx := processTestContext(t)
			t.Setenv("LOCALPEER_TEST_SECRET", "must-not-inherit")
			invocation := Invocation{
				Args:   []string{"capabilities", "", "space and = punctuation", "--literal"},
				Env:    []string{"LOCALPEER_TEST_SECRET=explicit=value", "LANG=custom", "PATH=", "_CUSTOM_2= spaced value "},
				Budget: 4 * time.Second,
			}
			if emptyEnv {
				invocation.Env = nil
			}
			wantArgs := append([]string{c.HelperPath}, invocation.Args...)
			wantEnv := append([]string{}, invocation.Env...)
			session, err := LaunchPinned(ctx, c, invocation)
			if session != nil {
				t.Cleanup(func() { processTestCleanup(session.(*processSession)) })
			}
			if err != nil || session == nil {
				t.Fatalf("launch: session=%v err=%v", session, err)
			}
			s := session.(*processSession)
			invocation.Args[0] = "mutated"
			if !emptyEnv {
				invocation.Env[0] = "LOCALPEER_TEST_SECRET=mutated"
			}
			if !reflect.DeepEqual(s.cmd.Args, wantArgs) || !reflect.DeepEqual(s.cmd.Env, wantEnv) {
				t.Fatalf("launch spec changed: args=%q env=%q", s.cmd.Args, s.cmd.Env)
			}
			if err := session.Input().Close(); err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(session.Output()) // Observe EOF, not just Close.
			if err != nil {
				t.Fatal(err)
			}
			if exit, err := session.Wait(ctx); err != nil || !exit.Known || exit.Code != 0 {
				t.Fatalf("exit=%+v err=%v", exit, err)
			}
			if err := session.Output().Close(); err != nil {
				t.Fatal(err)
			}
			var got map[string]string
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			for key, value := range got {
				want := ""
				if !emptyEnv {
					switch key {
					case "LANG":
						want = "custom"
					case "LOCALPEER_TEST_SECRET":
						want = "explicit=value"
					}
				}
				if value != want {
					t.Errorf("child env %s=%q, want %q", key, value, want)
				}
			}
			v := artifactTestVerify(t, c) // Normal completion released the lease.
			if err := v.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLaunchPinnedValidationBeforeArtifactIO(t *testing.T) {
	c := artifactTestConfig(t)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	})
	for _, path := range []string{c.HelperPath, c.WorkDir} {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
			t.Fatal(err)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		inv  Invocation
		want error
	}{
		{"nil-context", nil, Invocation{Budget: time.Second}, ErrRequest},
		{"canceled", canceled, Invocation{Budget: time.Second}, context.Canceled},
		{"expired", expired, Invocation{Budget: time.Second}, context.DeadlineExceeded},
		{"zero-budget", context.Background(), Invocation{}, ErrRequest},
		{"negative-budget", context.Background(), Invocation{Budget: -1}, ErrRequest},
		{"large-budget", context.Background(), Invocation{Budget: helper.AttemptTimeout + 1}, ErrRequest},
		{"args-count", context.Background(), Invocation{Args: make([]string, 257), Budget: time.Second}, ErrRequest},
		{"env-count", context.Background(), Invocation{Env: make([]string, 257), Budget: time.Second}, ErrRequest},
		{"args-size", context.Background(), Invocation{Args: []string{strings.Repeat("a", 64<<10)}, Budget: time.Second}, ErrRequest},
		{"args-total", context.Background(), Invocation{Args: []string{strings.Repeat("a", 32<<10), strings.Repeat("a", 32<<10)}, Budget: time.Second}, ErrRequest},
		{"env-size", context.Background(), Invocation{Env: []string{"A=" + strings.Repeat("a", (64<<10)-2)}, Budget: time.Second}, ErrRequest},
		{"args-nul", context.Background(), Invocation{Args: []string{"a\x00b"}, Budget: time.Second}, ErrRequest},
		{"env-nul", context.Background(), Invocation{Env: []string{"A=a\x00b"}, Budget: time.Second}, ErrRequest},
		{"env-separator", context.Background(), Invocation{Env: []string{"A"}, Budget: time.Second}, ErrRequest},
		{"env-empty-name", context.Background(), Invocation{Env: []string{"=value"}, Budget: time.Second}, ErrRequest},
		{"env-duplicate", context.Background(), Invocation{Env: []string{"A=one", "A=two"}, Budget: time.Second}, ErrRequest},
		{"env-digit", context.Background(), Invocation{Env: []string{"1A=value"}, Budget: time.Second}, ErrRequest},
		{"env-punctuation", context.Background(), Invocation{Env: []string{"A-B=value"}, Budget: time.Second}, ErrRequest},
		{"env-unicode", context.Background(), Invocation{Env: []string{"\xc3\xa9=value"}, Budget: time.Second}, ErrRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := LaunchPinned(tc.ctx, c, tc.inv)
			if s != nil {
				_ = s.Abort(context.Background())
			}
			if s != nil || !errors.Is(err, tc.want) {
				t.Fatalf("session=%v err=%v, want %v", s, err, tc.want)
			}
			var events [4096]byte
			if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
				t.Fatalf("validation touched artifact/work directory: bytes=%d err=%v", n, err)
			}
		})
	}
}

func TestLaunchPinnedValidationInclusiveBounds(t *testing.T) {
	for _, inv := range []Invocation{
		{Args: make([]string, 256), Budget: helper.AttemptTimeout},
		{Args: []string{strings.Repeat("a", (64<<10)-1)}, Budget: time.Nanosecond},
		{Env: []string{"_A2=" + strings.Repeat("a", (64<<10)-5)}, Budget: time.Second},
		{Env: []string{"A=", "a=value=with=separators"}, Budget: time.Second},
	} {
		if err := validateInvocation(context.Background(), inv); err != nil {
			t.Fatalf("valid boundary rejected: %v", err)
		}
	}
}

func TestLaunchPinnedCancellationJoinsAndReleasesLease(t *testing.T) {
	c := processTestConfig(t, "hold")
	ctx, cancel := context.WithCancel(processTestContext(t))
	defer cancel()
	session, err := LaunchPinned(ctx, c, Invocation{Args: []string{"capabilities"}, Budget: 4 * time.Second})
	if session != nil {
		t.Cleanup(func() { processTestCleanup(session.(*processSession)) })
	}
	if err != nil || session == nil {
		t.Fatalf("launch: %v", err)
	}
	processTestMarker(t, c, "ready")
	cancel()
	if exit, err := session.Wait(processTestContext(t)); !errors.Is(err, context.Canceled) || !exit.Known {
		t.Fatalf("canceled exit=%+v err=%v", exit, err)
	}
	v := artifactTestVerify(t, c)
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchPinnedConstructionFailureReleasesLease(t *testing.T) {
	c := artifactTestConfig(t) // Verifier-valid ELF header, not an executable image.
	s, err := LaunchPinned(processTestContext(t), c, Invocation{Budget: time.Second})
	if s != nil {
		_ = s.Abort(context.Background())
	}
	if s != nil || !errors.Is(err, ErrProcess) {
		t.Fatalf("invalid executable launched: session=%v err=%v", s, err)
	}
	v := artifactTestVerify(t, c)
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
}
