package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"yggdrasil/internal/handoff/destination"
)

func parseOptions(args []string) (options, error) {
	var o options
	seen := map[string]bool{}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			name := strings.TrimLeft(arg, "-")
			name, _, _ = strings.Cut(name, "=")
			if name == "" || seen[name] {
				return o, errRefused
			}
			seen[name] = true
		}
	}
	f := flag.NewFlagSet("qualify-destination", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&o.Root, "root", "", "explicit existing empty physical private destination root")
	f.StringVar(&o.Profile, "profile", "", "exact xfs or btrfs candidate")
	f.BoolVar(&o.Run, "run", false, "explicit owned fixture writes")
	preflight := f.Bool("preflight", false, "read-only admission (default)")
	f.BoolVar(&o.Quiescent, "quiescent", false, "stable root/configuration and administrative writers")
	f.StringVar(&o.RootIdentity, "confirm-root", "", "reviewed root identity required for run")
	f.StringVar(&o.DestinationPolicy, "confirm-destination-policy", "", "reviewed destination policy required for run")
	f.StringVar(&o.StagingPolicy, "confirm-staging-policy", "", "reviewed staging policy required for run")
	if f.Parse(args) != nil || f.NArg() != 0 || !o.Quiescent || profileName(o.Profile) == "" || !destination.ValidRootRef(destination.RootRef{Path: o.Root, Identity: "0:1:1"}) || *preflight && o.Run {
		return o, errRefused
	}
	if o.Run {
		if !destination.ValidRootRef(destination.RootRef{Path: o.Root, Identity: o.RootIdentity}) || o.DestinationPolicy != destination.PolicyDigest() || o.StagingPolicy != destination.StagingPolicyDigest() {
			return o, errRefused
		}
	} else if o.RootIdentity != "" || o.DestinationPolicy != "" || o.StagingPolicy != "" {
		return o, errRefused
	}
	return o, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()
	hard := time.AfterFunc(15*time.Minute, func() { os.Exit(124) })
	defer hard.Stop()
	// Never concurrently remove a run while a native filesystem call is active.
	// A stuck call may leave no complete JSON and a retained dq-* under the
	// explicitly selected dedicated root. This is not a hard syscall sandbox.
	watch := context.AfterFunc(ctx, func() { time.AfterFunc(35*time.Second, func() { os.Exit(124) }) })
	defer watch()
	o, err := parseOptions(os.Args[1:])
	if err != nil {
		emit(ctx, report{Format: bundleFormat, Status: "usage_error", Cleanup: "not_created", ErrorCode: "usage", Fixtures: []outcome{}}, 2)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		emit(ctx, report{Format: bundleFormat, Status: "preflight_failed", Cleanup: "not_created", ErrorCode: "bundle", Fixtures: []outcome{}}, 1)
		return
	}
	r, code := qualify(ctx, filepath.Dir(executable), executable, o, dependencies{nativePlatform, verifyBundle, nativePreflight, createOwnedRun, runNativeFixtures, cleanupOwnedRun})
	emit(ctx, r, code)
}

func emit(ctx context.Context, r report, code int) { os.Exit(writeReport(ctx, os.Stdout, r, code)) }
func writeReport(ctx context.Context, out io.Writer, r report, code int) int {
	if code == 0 && ctx != nil && ctx.Err() != nil {
		r.Status = "fixtures_incomplete"
		r.ErrorCode = resultCode(ctx.Err())
		code = 1
	}
	data, err := json.Marshal(r)
	if err != nil || len(data)+1 > maxReport {
		return 1
	}
	data = append(data, '\n')
	if n, err := out.Write(data); err != nil || n != len(data) {
		return 1
	}
	if ctx != nil && ctx.Err() != nil {
		return 1
	}
	return code
}

func qualify(ctx context.Context, bundleDir, executable string, o options, d dependencies) (r report, code int) {
	r = report{Format: bundleFormat, Status: "preflight_failed", Cleanup: "not_created", Fixtures: []outcome{}, Profile: o.Profile, DestinationPolicy: destination.PolicyDigest(), StagingPolicy: destination.StagingPolicyDigest()}
	code = 1
	if ctx == nil {
		return r, code
	}
	if err := ctx.Err(); err != nil {
		r.ErrorCode = resultCode(err)
		return r, code
	}
	p, err := d.platform()
	if err != nil || p.OS != "linux" || p.Arch != "amd64" && p.Arch != "arm64" || p.UID == 0 || p.EUID != p.UID {
		r.ErrorCode = "platform"
		return r, code
	}
	r.Platform = p
	b, err := d.bundle(ctx, bundleDir, executable, p.Arch)
	if err != nil {
		r.ErrorCode = "bundle"
		return r, code
	}
	r.SourceDigest = b.SourceDigest
	r.BinaryDigest = b.BinaryDigest
	obs, err := d.preflight(ctx, o.Root, o.Profile)
	if err != nil {
		r.ErrorCode = resultCode(err)
		return r, code
	}
	r.Observation = &obs
	if !o.Run {
		r.Status = "preflight_only_no_fixtures_run"
		return r, 0
	}
	if obs.RootIdentity != o.RootIdentity || o.DestinationPolicy != destination.PolicyDigest() || o.StagingPolicy != destination.StagingPolicyDigest() {
		r.ErrorCode = "confirmation"
		return r, code
	}
	if err := ctx.Err(); err != nil {
		r.ErrorCode = resultCode(err)
		return r, code
	}
	run, err := d.create(ctx, o)
	if run == nil {
		r.ErrorCode = resultCode(err)
		return r, code
	}
	r.RunID = run.Name
	r.Cleanup = "pending"
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := d.cleanup(cleanupCtx, run); err != nil {
			r.Cleanup = "retained_cleanup_unconfirmed"
			r.Status = "cleanup_failed"
			r.ErrorCode = "cleanup"
			code = 1
		} else {
			r.Cleanup = "verified_removed"
			if err := ctx.Err(); err != nil {
				r.Status = "fixtures_incomplete"
				r.ErrorCode = resultCode(err)
				code = 1
			}
		}
	}()
	if err != nil {
		r.ErrorCode = resultCode(err)
		return r, code
	}
	r.Fixtures, err = d.fixtures(ctx, run)
	if err != nil {
		r.Status = "fixtures_failed"
		r.ErrorCode = resultCode(err)
		return r, code
	}
	if len(r.Fixtures) != len(fixtureIDs) {
		r.Status = "fixtures_incomplete"
		r.ErrorCode = "fixtures"
		return r, 3
	}
	for index, name := range fixtureIDs {
		if r.Fixtures[index].Name != name || r.Fixtures[index].Status != "passed" || r.Fixtures[index].Code != "" {
			r.Status = "fixtures_failed"
			r.ErrorCode = "fixtures"
			return r, code
		}
	}
	if err := ctx.Err(); err != nil {
		r.Status = "fixtures_incomplete"
		r.ErrorCode = resultCode(err)
		return r, code
	}
	r.Status = "fixtures_passed_pending_owner_review"
	return r, 0
}
