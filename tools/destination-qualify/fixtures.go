package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

const (
	fixtureOperation     = "11111111-1111-4111-8111-111111111111"
	fixtureWorkspace     = "22222222-2222-4222-8222-222222222222"
	fixtureIncarnation   = "33333333-3333-4333-8333-333333333333"
	fixtureNamespace     = "workspace-" + fixtureWorkspace
	fixtureStageContract = "ygg.handoff.destination-stage.v1"
)

// The extra snapshot return lets API-level tests report admission metadata
// without constructing a native Admission or selecting an alternate proof backend.
type fixtureAPI struct {
	inspect func(context.Context, string) (*destination.Inspection, error)
	admit   func(context.Context, *destination.Inspection, handoff.Export, destination.Approval) (*destination.Admission, destination.Snapshot, error)
	stage   func(context.Context, *destination.Admission, handoff.Export, destination.StageApproval, io.Reader) (destination.StageResult, error)
	receive func(context.Context, destination.ReceiveApproval, io.Reader) (destination.StageResult, error)
}

func runNativeFixtures(ctx context.Context, run *ownedRun) ([]outcome, error) {
	return runFixturesWith(ctx, run, fixtureAPI{
		inspect: destination.InspectRoot,
		admit: func(ctx context.Context, i *destination.Inspection, m handoff.Export, a destination.Approval) (*destination.Admission, destination.Snapshot, error) {
			admission, err := destination.OpenApproved(ctx, i, m, a)
			return admission, admission.Snapshot(), err
		},
		stage:   destination.Stage,
		receive: destination.Receive,
	})
}

type fixtureSource struct{ name, data, mode string }

func fixtureSources(python bool) []fixtureSource {
	if python {
		return []fixtureSource{
			{"pkg/message.py", "MESSAGE = 'qualification fixture'\n", handoff.Regular},
			{"tools/show.py", "# Inert source fixture; never executed.\nVALUE = 7\n", handoff.Executable},
		}
	}
	return []fixtureSource{
		{"src/message.ts", "export const message: string = 'qualification fixture';\n", handoff.Regular},
		{"tools/show.ts", "// Inert source fixture; never executed.\nexport const value = 7;\n", handoff.Executable},
	}
}

func fixtureHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fixtureManifest(sources []fixtureSource) (handoff.Export, error) {
	m := handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: fixtureOperation, WorkspaceID: fixtureWorkspace, Incarnation: fixtureIncarnation,
		PolicyDigest: fixtureHash([]byte("destination-qualification inert source policy v1")), Files: []handoff.File{}}
	var total int
	if len(sources) > 4 {
		return m, errRefused
	}
	for _, source := range sources {
		total += len(source.data)
		if total > 64<<10 {
			return m, errRefused
		}
		m.Files = append(m.Files, handoff.File{Path: source.name, Size: int64(len(source.data)), SHA256: fixtureHash([]byte(source.data)), Mode: source.mode})
	}
	return m, m.Validate()
}

func fixtureFrame(ctx context.Context, m handoff.Export, sources []fixtureSource) ([]byte, error) {
	var frame bytes.Buffer
	err := transfer.Encode(ctx, &frame, m, func(file handoff.File) (io.ReadCloser, error) {
		for _, source := range sources {
			if source.name == file.Path {
				return io.NopCloser(strings.NewReader(source.data)), nil
			}
		}
		return nil, errRefused
	})
	if err != nil {
		return nil, err
	}
	if frame.Len() > 1<<20 {
		return nil, errRefused
	}
	return frame.Bytes(), nil
}

func fixtureExpected(m handoff.Export) (transfer.Expected, error) {
	digest, err := m.Digest()
	return transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest}, err
}

// All names come from compiled fixtures, never from a received control file.
// Register even transient publication names before any API may create them.
func fixtureAllow(run *ownedRun, name string, sources []fixtureSource) error {
	base := name + "/" + fixtureNamespace
	for _, dir := range []string{base, base + "/source"} {
		if err := run.allow(dir, pathRule{Directory: true}); err != nil {
			return err
		}
	}
	for _, control := range []string{"intent.json", "manifest.json", "verified.json", ".ready-staging.json", "ready.json"} {
		if err := run.allow(base+"/"+control, pathRule{}); err != nil {
			return err
		}
	}
	for _, source := range sources {
		relative := base + "/source/" + source.name
		parts := strings.Split(relative, "/")
		for i := 1; i < len(parts); i++ {
			if err := run.allow(strings.Join(parts[:i], "/"), pathRule{Directory: true}); err != nil {
				return err
			}
		}
		if err := run.allow(relative, pathRule{Executable: source.mode == handoff.Executable}); err != nil {
			return err
		}
	}
	return nil
}

func runFixturesWith(ctx context.Context, run *ownedRun, api fixtureAPI) ([]outcome, error) {
	// Deliberately independent of mutable bundle metadata and fixtureIDs.
	names := [...]string{"admission", "receive-typescript", "stage-python", "reject-header", "reject-grant", "retain-truncated", "retain-trailing", "refuse-replay"}
	results := make([]outcome, len(names))
	for i, name := range names {
		results[i] = outcome{Name: name, Status: "not_run"}
	}
	var first error
	if ctx == nil || run == nil || run.root == nil || profileName(run.profile) == "" || api.inspect == nil || api.admit == nil || api.stage == nil || api.receive == nil {
		first = errRefused
	} else {
		first = ctx.Err()
	}
	if first != nil {
		results[0].Status = "failed"
		results[0].Code = resultCode(first)
		return results, first
	}
	var receiveRoot destination.RootRef
	for index, name := range names {
		err := func() (err error) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if name == "refuse-replay" {
				if receiveRoot.Path == "" {
					return errRefused
				}
				m, err := fixtureManifest(fixtureSources(false))
				if err != nil {
					return err
				}
				frame, err := fixtureFrame(ctx, m, fixtureSources(false))
				if err != nil {
					return err
				}
				expected, err := fixtureExpected(m)
				if err != nil {
					return err
				}
				before, err := fixtureTree(ctx, run, "")
				if err != nil {
					return err
				}
				result, callErr := api.receive(ctx, fixtureReceiveApproval(receiveRoot, expected), bytes.NewReader(frame))
				after, scanErr := fixtureTree(ctx, run, "")
				if scanErr != nil {
					return scanErr
				}
				if !reflect.DeepEqual(before, after) {
					return destination.ErrChanged
				}
				if !errors.Is(callErr, destination.ErrNamespace) || !fixtureRefused(result) {
					return fixtureUnexpected(callErr)
				}
				return ctx.Err()
			}
			sources := fixtureSources(name == "stage-python")
			if name == "admission" {
				sources = nil
			}
			m, err := fixtureManifest(sources)
			if err != nil {
				return err
			}
			expected, err := fixtureExpected(m)
			if err != nil {
				return err
			}
			casePath, err := run.makeDir(ctx, name)
			if err != nil {
				return err
			}
			if casePath != filepath.Join(run.Path, name) {
				return errRefused
			}
			if err := fixtureAllow(run, name, sources); err != nil {
				return err
			}
			i, err := api.inspect(ctx, casePath)
			if i != nil {
				defer func() { err = errors.Join(err, i.Close()) }()
			}
			if err != nil {
				return err
			}
			if i == nil {
				return errRefused
			}
			ref := i.Ref()
			if ref.Path != casePath || !destination.ValidRootRef(ref) {
				return destination.ErrChanged
			}
			if name == "admission" || name == "stage-python" {
				admission, snapshot, callErr := api.admit(ctx, i, m, destination.Approval{Approved: true, Quiescent: true, Root: ref, ManifestDigest: expected.ManifestDigest, DestinationPolicyDigest: destination.PolicyDigest()})
				if admission != nil {
					defer func() { err = errors.Join(err, admission.Close()) }()
				}
				if callErr != nil {
					return callErr
				}
				if err := fixtureSnapshot(snapshot, run.profile, ref, m, expected); err != nil {
					return err
				}
				if err := i.Close(); err != nil {
					return err
				}
				if name == "admission" {
					tree, err := fixtureTree(ctx, run, name)
					if err != nil {
						return err
					}
					if len(tree) != 1 {
						return errRefused
					}
					return ctx.Err()
				}
				frame, err := fixtureFrame(ctx, m, sources)
				if err != nil {
					return err
				}
				result, callErr := api.stage(ctx, admission, m, destination.StageApproval{Confirmed: true, Quiescent: true, Root: ref, ManifestDigest: expected.ManifestDigest, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}, bytes.NewReader(frame))
				if callErr != nil {
					return callErr
				}
				return fixtureSuccess(ctx, run, name, m, sources, result)
			}
			// Receive inspects independently. The initial inspection is only a
			// read-only binding of this case root to the current local grant.
			if err := i.Close(); err != nil {
				return err
			}
			frame, err := fixtureFrame(ctx, m, sources)
			if err != nil {
				return err
			}
			approval := fixtureReceiveApproval(ref, expected)
			var want error
			switch name {
			case "reject-header":
				frame[0] ^= 0xff
				want = transfer.ErrProtocol
			case "reject-grant":
				approval.Confirmed = false
				want = destination.ErrApproval
			case "retain-truncated":
				headerLen := len(transfer.Magic) + 4 + int(binary.BigEndian.Uint32(frame[len(transfer.Magic):len(transfer.Magic)+4]))
				frame = frame[:headerLen+int(m.Files[0].Size)/2]
				want = transfer.ErrTruncated
			case "retain-trailing":
				frame = append(frame, 1)
				want = transfer.ErrTrailing
			}
			reader := bytes.NewReader(frame)
			result, callErr := api.receive(ctx, approval, reader)
			if want == nil {
				if callErr != nil {
					return callErr
				}
				if err := fixtureSuccess(ctx, run, name, m, sources, result); err != nil {
					return err
				}
				receiveRoot = ref
				return nil
			}
			if !errors.Is(callErr, want) {
				return fixtureUnexpected(callErr)
			}
			tree, err := fixtureTree(ctx, run, name)
			if err != nil {
				return err
			}
			if name == "reject-header" || name == "reject-grant" {
				if !fixtureRefused(result) || len(tree) != 1 || name == "reject-grant" && reader.Len() != len(frame) {
					return errRefused
				}
				return ctx.Err()
			}
			if result.Contract != fixtureStageContract || result.Disposition != "partial" || result.Namespace != fixtureNamespace || result.Creation != "created" || result.Transfer != "incomplete" || result.Publication != "not_attempted" || result.Receipt != nil {
				return errRefused
			}
			return fixturePartial(tree, m, sources, name == "retain-trailing")
		}()
		if err != nil {
			results[index].Status = "failed"
			results[index].Code = resultCode(err)
			return results, err
		}
		results[index].Status = "passed"
	}
	return results, nil
}

func fixtureUnexpected(err error) error {
	if err != nil {
		return err
	}
	return errRefused
}

func fixtureReceiveApproval(ref destination.RootRef, expected transfer.Expected) destination.ReceiveApproval {
	return destination.ReceiveApproval{Confirmed: true, Quiescent: true, Root: ref, Expected: expected, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
}

func fixtureSnapshot(s destination.Snapshot, profile string, ref destination.RootRef, m handoff.Export, e transfer.Expected) error {
	if profileName(profile) == "" || s.Root != ref || s.Namespace != fixtureNamespace || s.ManifestDigest != e.ManifestDigest || s.DestinationPolicyDigest != destination.PolicyDigest() || s.Filesystem != profile || s.Profile != profileName(profile) {
		return errRefused
	}
	req, err := destination.PlanResources(m, s.Capacity.AllocationUnit)
	if err != nil {
		return err
	}
	if req != s.Requirements || s.Capacity.ReadOnly {
		return errRefused
	}
	return nil
}

func fixtureRefused(r destination.StageResult) bool {
	return r.Contract == fixtureStageContract && r.Disposition == "refused" && r.Namespace == "" && r.Creation == "not_attempted" && r.Transfer == "not_attempted" && r.Publication == "not_attempted" && r.Receipt == nil
}

type fixtureNode struct {
	Stamp bundleStamp
	Data  string
}

// Traverse only pinned owned descriptors and compiled allowlisted names. Reads
// are bounded and never follow links; link-count-two publication evidence is
// deliberately rejected, not removed or repaired here.
func fixtureTree(ctx context.Context, run *ownedRun, relative string) (tree map[string]fixtureNode, err error) {
	root, err := bundleOpenAt(run.root, ".", true)
	if err != nil {
		return nil, err
	}
	parent := root
	defer func() { err = errors.Join(err, parent.Close()) }()
	if relative != "" {
		if strings.Contains(relative, "/") {
			return nil, errRefused
		}
		child, e := bundleOpenAt(root, relative, true)
		if e != nil {
			return nil, e
		}
		defer func() { err = errors.Join(err, child.Close()) }()
		root = child
	}
	tree = make(map[string]fixtureNode)
	var total int64
	var walk func(*os.File, string, string, int) error
	walk = func(f *os.File, rel, key string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 16 || len(tree) >= 512 {
			return errRefused
		}
		s, err := bundleStat(f)
		if err != nil {
			return err
		}
		rule := pathRule{Directory: true}
		if rel != "" {
			var ok bool
			rule, ok = run.allowed[rel]
			if !ok {
				return errRefused
			}
		}
		if s.UID != bundleEUID() || s.Mode&07000 != 0 {
			return errRefused
		}
		if rule.Directory {
			if s.Mode&0170777 != 0040700 {
				return errRefused
			}
		} else {
			if s.Mode&0170000 != 0100000 || s.Links != 1 || s.Mode&0777 != 0600 && !(rule.Executable && s.Mode&0777 == 0700) || s.Size < 0 || s.Size > 64<<10 {
				return errRefused
			}
			total += s.Size
			if total > 1<<20 {
				return errRefused
			}
		}
		node := fixtureNode{Stamp: s}
		if err := run.recordOrigin(rel, f); err != nil {
			return err
		}
		if !rule.Directory {
			data, err := bundleRead(ctx, f, s.Size)
			if err != nil {
				return err
			}
			node.Data = string(data)
		}
		tree[key] = node
		if rule.Directory {
			names, err := f.Readdirnames(513)
			if err != nil && err != io.EOF {
				return err
			}
			if len(names) > 512 {
				return errRefused
			}
			for _, name := range names {
				next := path.Join(rel, name)
				rule, ok := run.allowed[next]
				if !ok {
					return errRefused
				}
				child, err := bundleOpenAt(f, name, rule.Directory)
				if err != nil {
					return err
				}
				walkErr := walk(child, next, path.Join(key, name), depth+1)
				closeErr := child.Close()
				if err := errors.Join(walkErr, closeErr); err != nil {
					return err
				}
			}
		}
		after, err := bundleStat(f)
		if err != nil {
			return err
		}
		if s != after {
			return destination.ErrChanged
		}
		return nil
	}
	err = walk(root, relative, ".", 0)
	return tree, err
}

type fixtureIntent struct {
	Contract                string `json:"contract"`
	OperationID             string `json:"operation_id"`
	WorkspaceID             string `json:"workspace_id"`
	Incarnation             string `json:"incarnation"`
	ManifestDigest          string `json:"manifest_digest"`
	PolicyDigest            string `json:"policy_digest"`
	DestinationPolicyDigest string `json:"destination_policy_digest"`
	StagingPolicyDigest     string `json:"staging_policy_digest"`
}

func fixtureReceipt(m handoff.Export) (destination.WorkspaceReceipt, error) {
	e, err := fixtureExpected(m)
	if err != nil {
		return destination.WorkspaceReceipt{}, err
	}
	var total int64
	for _, file := range m.Files {
		total += file.Size
	}
	return destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready", OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: e.ManifestDigest, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(), Files: len(m.Files), Bytes: total}, nil
}

func fixtureControls(m handoff.Export, ready bool) (map[string]string, error) {
	r, err := fixtureReceipt(m)
	if err != nil {
		return nil, err
	}
	values := map[string]any{
		"intent.json":   fixtureIntent{"ygg.handoff.destination-intent.v1", m.OperationID, m.WorkspaceID, m.Incarnation, r.ManifestDigest, m.PolicyDigest, destination.PolicyDigest(), destination.StagingPolicyDigest()},
		"manifest.json": m,
	}
	if ready {
		values["ready.json"] = r
		values["verified.json"] = struct {
			Contract     string            `json:"contract"`
			Disposition  string            `json:"disposition"`
			Verification transfer.Verified `json:"verification"`
		}{"ygg.handoff.tree-verified.v1", "tree_verified", transfer.Verified{Contract: transfer.VerificationContract, Version: transfer.Version, Disposition: "stream_verified", OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: r.ManifestDigest, Files: r.Files, Bytes: r.Bytes}}
	}
	controls := make(map[string]string, len(values))
	for name, value := range values {
		data, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		controls[name] = string(data)
	}
	return controls, nil
}

func fixtureSuccess(ctx context.Context, run *ownedRun, name string, m handoff.Export, sources []fixtureSource, result destination.StageResult) error {
	receipt, err := fixtureReceipt(m)
	if err != nil {
		return err
	}
	if result.Contract != fixtureStageContract || result.Disposition != "receiver_ready" || result.Namespace != fixtureNamespace || result.Creation != "created" || result.Transfer != "verified" || result.Publication != "acknowledged" || result.Receipt == nil || *result.Receipt != receipt {
		return errRefused
	}
	tree, err := fixtureTree(ctx, run, name)
	if err != nil {
		return err
	}
	return fixtureContents(tree, m, sources, true, true)
}

func fixturePartial(tree map[string]fixtureNode, m handoff.Export, sources []fixtureSource, complete bool) error {
	return fixtureContents(tree, m, sources, false, complete)
}

func fixtureContents(tree map[string]fixtureNode, m handoff.Export, sources []fixtureSource, ready, complete bool) error {
	controls, err := fixtureControls(m, ready)
	if err != nil {
		return err
	}
	want := map[string]fixtureNode{}
	dir := func(name string) { want[name] = fixtureNode{Stamp: bundleStamp{Mode: 0040700}} }
	dir(".")
	dir(fixtureNamespace)
	dir(fixtureNamespace + "/source")
	for name, data := range controls {
		want[fixtureNamespace+"/"+name] = fixtureNode{Stamp: bundleStamp{Mode: 0100600}, Data: data}
	}
	for i, source := range sources {
		if !complete && i != 0 {
			break
		}
		name := fixtureNamespace + "/source/" + source.name
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			dir(parent)
		}
		mode := uint32(0100600)
		if source.mode == handoff.Executable && complete {
			mode = 0100700
		}
		data := source.data
		// Decoder buffers an entire small file before writing: a truncated first
		// file is present but empty, rather than containing its consumed prefix.
		if !complete {
			data = ""
		}
		want[name] = fixtureNode{Stamp: bundleStamp{Mode: mode}, Data: data}
	}
	if len(tree) != len(want) {
		return errRefused
	}
	for name, expected := range want {
		actual, ok := tree[name]
		if !ok || actual.Stamp.Mode != expected.Stamp.Mode || actual.Data != expected.Data {
			return errRefused
		}
	}
	return nil
}
