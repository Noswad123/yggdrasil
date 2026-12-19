package worktree

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"yggdrasil/internal/store"
)

// removalLossObservation contains only immutable metadata, never private paths.
// Its digest is a status/metadata observation, NOT a content hash or a guarantee
// of writer exclusion. Review/apply must reobserve under their own policy fence.
// Ancestor checks detect replacement but cannot exclude hostile pathname races.
type removalLossObservation struct {
	Dirty   bool
	Digest  string
	Entries int
}

func removalRelativePath(p string) error {
	if len(p) > MaxPathBytes {
		return ErrCapacityExceeded
	}
	if p == "" || p == "." || !validText(p) || path.IsAbs(p) || filepath.IsAbs(p) ||
		path.Clean(p) != p || filepath.ToSlash(filepath.Clean(p)) != p || p == ".." || strings.HasPrefix(p, "../") {
		return ErrStateBlocked
	}
	return nil
}

func removalNULFields(data []byte, maxFields int) ([]string, error) {
	if len(data) > maxInventoryBytes || bytes.Count(data, []byte{0}) > maxFields {
		return nil, ErrCapacityExceeded
	}
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != 0 {
		return nil, ErrStateBlocked
	}
	return strings.Split(string(data[:len(data)-1]), "\x00"), nil
}

func parseRemovalIndex(stages, flags []byte) ([]string, error) {
	records, err := removalNULFields(stages, maxInventoryEntries)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(records))
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		header, p, ok := strings.Cut(record, "\t")
		fields := strings.Split(header, " ")
		if !ok || len(fields) != 3 || !validOID(fields[1]) || len(fields[2]) != 1 || fields[2][0] < '0' || fields[2][0] > '3' {
			return nil, ErrStateBlocked
		}
		if err := removalRelativePath(p); err != nil {
			return nil, err
		}
		if fields[2] != "0" || fields[0] != "100644" && fields[0] != "100755" && fields[0] != "120000" {
			return nil, ErrOperationConflict
		}
		if seen[p] {
			return nil, ErrStateBlocked
		}
		seen[p] = true
		paths = append(paths, p)
	}
	records, err = removalNULFields(flags, maxInventoryEntries)
	if err != nil {
		return nil, err
	}
	if len(records) != len(paths) {
		return nil, ErrStateBlocked
	}
	for _, record := range records {
		if len(record) < 3 || record[1] != ' ' {
			return nil, ErrStateBlocked
		}
		p := record[2:]
		if err := removalRelativePath(p); err != nil {
			return nil, err
		}
		if !seen[p] {
			return nil, ErrStateBlocked
		}
		if record[0] != 'H' { // Includes assume-unchanged (h) and skip-worktree (S/s).
			return nil, ErrOperationConflict
		}
		seen[p] = false
	}
	return paths, nil
}

func parseRemovalAttributes(data []byte, paths []string) error {
	fields, err := removalNULFields(data, maxInventoryEntries*3)
	if err != nil {
		return err
	}
	if len(fields)%3 != 0 {
		return ErrStateBlocked
	}
	known := make(map[string]bool, len(paths))
	for _, p := range paths {
		known[p] = true
	}
	seen := make(map[[2]string]bool, len(fields)/3)
	for i := 0; i < len(fields); i += 3 {
		p, attr, value := fields[i], fields[i+1], fields[i+2]
		if err := removalRelativePath(p); err != nil {
			return err
		}
		if len(attr) > MaxPathBytes || len(value) > MaxPathBytes {
			return ErrCapacityExceeded
		}
		key := [2]string{p, attr}
		if !known[p] || !validToken(attr, MaxPathBytes) || !validText(value) || seen[key] {
			return ErrStateBlocked
		}
		seen[key] = true
		// --all distinguishes absence from literal driver names "unset" and
		// "unspecified". Even explicit negative attributes are refused here.
		if attr == "filter" || attr == "working-tree-encoding" {
			return ErrOperationConflict
		}
	}
	return nil
}

// This cooperative preflight does not atomically exclude foreign config/index
// writers. ls-files/check-attr do not run conversion filters. These checks capture
// current unsupported processing, not a universal sandbox for a later Git call.
// All phases use the observer's existing deadline, never a fresh phase budget.
func removalIndexPolicy(ctx context.Context, repo Repository) (string, error) {
	if ctx.Err() != nil {
		return "", ErrStateBlocked
	}
	stages, err := readGit(ctx, repo.SourceDir, repo.GitDir, "ls-files", "--stage", "-z")
	if err != nil {
		return "", ErrStateBlocked
	}
	flags, err := readGit(ctx, repo.SourceDir, repo.GitDir, "ls-files", "-v", "-z")
	if err != nil {
		return "", ErrStateBlocked
	}
	paths, err := parseRemovalIndex(stages, flags)
	if err != nil {
		return "", err
	}
	var input bytes.Buffer
	for _, p := range paths {
		if input.Len()+len(p)+1 > maxInventoryBytes {
			return "", ErrCapacityExceeded
		}
		input.WriteString(p)
		input.WriteByte(0)
	}
	attrs, err := readGitInput(ctx, repo.SourceDir, repo.GitDir, input.Bytes(), "check-attr", "-z", "--stdin", "--all")
	if err != nil || ctx.Err() != nil {
		return "", ErrStateBlocked
	}
	if err := parseRemovalAttributes(attrs, paths); err != nil {
		return "", err
	}
	return digest("ygg.removal.index-policy.v1", string(stages), string(flags), string(attrs)), nil
}

// parseRemovalStatus reads porcelain v1 -z, including the second NUL-delimited
// source path of renames/copies. Approval applies only to exact ignored entries;
// it never exempts ordinary tracked/untracked paths or directory presentations.
func parseRemovalStatus(data []byte, isApprovedLink func(string) bool) ([]string, bool, error) {
	if len(data) > maxInventoryBytes {
		return nil, false, ErrCapacityExceeded
	}
	var paths []string
	blocked := false
	records := 0
	readPath := func(p string, directory bool) (string, error) {
		if len(p) > MaxPathBytes {
			return "", ErrCapacityExceeded
		}
		if directory {
			p = strings.TrimSuffix(p, "/") // Validate presentation, never grant approval.
		}
		if err := removalRelativePath(p); err != nil {
			return "", err
		}
		return p, nil
	}
	for len(data) != 0 {
		records++
		if records > maxInventoryEntries {
			return nil, false, ErrCapacityExceeded
		}
		n := bytes.IndexByte(data, 0)
		if n < 4 || data[2] != ' ' {
			return nil, false, ErrStateBlocked
		}
		x, y := data[0], data[1]
		special := x == '?' && y == '?' || x == '!' && y == '!'
		if !special && (x == ' ' && y == ' ' || !strings.ContainsRune(" MADRCUT", rune(x)) || !strings.ContainsRune(" MADRCUT", rune(y))) {
			return nil, false, ErrStateBlocked
		}
		directory := special && data[n-1] == '/'
		p, err := readPath(string(data[3:n]), special)
		if err != nil {
			return nil, false, err
		}
		data = data[n+1:]
		if directory {
			// Collapsed directories can conceal ignored or embedded-repo loss.
			// A directory spelling is never an exact approved symlink spelling.
			blocked = true
			continue
		}
		if x == '!' {
			if isApprovedLink == nil || !isApprovedLink(p) {
				blocked = true
			}
			continue
		}
		paths = append(paths, p)
		if x == 'R' || y == 'R' || x == 'C' || y == 'C' {
			n = bytes.IndexByte(data, 0)
			if n < 0 {
				return nil, false, ErrStateBlocked
			}
			p, err = readPath(string(data[:n]), false)
			if err != nil {
				return nil, false, err
			}
			paths = append(paths, p)
			data = data[n+1:]
		}
	}
	return paths, blocked, nil
}

// targetRepo MUST be Discover(target).Repository, not the surviving checkout's
// repository. Only the store's readonly, validated descriptor may exempt links.
func observeRemovalLoss(ctx context.Context, targetRepo Repository, protected store.RemovalProtection) (removalLossObservation, error) {
	stamp := protected.Digest()
	if len(stamp) != 64 || !validOID(stamp) {
		return removalLossObservation{}, ErrStateBlocked
	}
	return observeRemovalLossStatus(ctx, targetRepo, stamp, protected.IsApprovedLink)
}

// This internal seam also permits owned Git fixtures without constructing store
// permissions. The classifier is never exposed as a public removal capability.
func observeRemovalLossStatus(ctx context.Context, repo Repository, protectionDigest string, approved func(string) bool) (removalLossObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var zero removalLossObservation
	if ctx.Err() != nil || !validPathInput(repo.SourceDir) || filepath.Clean(repo.SourceDir) != repo.SourceDir || !validPathInput(repo.GitDir) {
		return zero, ErrStateBlocked
	}
	// Count all filesystem probes, including final ancestor revalidation. Cached
	// parents keep wide trees cheap; deeply nested/adversarial input fails closed.
	remaining := maxInventoryEntries
	lstat := func(p string) (os.FileInfo, error) {
		if ctx.Err() != nil {
			return nil, ErrStateBlocked
		}
		if remaining == 0 {
			return nil, ErrCapacityExceeded
		}
		remaining--
		return os.Lstat(p)
	}
	ancestors := map[string]os.FileInfo{}
	checkParents := func(p string) (bool, error) {
		var parents []string
		for {
			if _, ok := ancestors[p]; ok {
				break
			}
			parents = append(parents, p)
			next := filepath.Dir(p)
			if next == p {
				break
			}
			p = next
		}
		for i := len(parents) - 1; i >= 0; i-- {
			info, err := lstat(parents[i])
			if os.IsNotExist(err) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return false, ErrStateBlocked
			}
			ancestors[parents[i]] = info
		}
		return true, nil
	}
	if exists, err := checkParents(repo.SourceDir); err != nil || !exists {
		if err == ErrCapacityExceeded {
			return zero, err
		}
		return zero, ErrStateBlocked
	}
	policyDigest, err := removalIndexPolicy(ctx, repo)
	if err != nil {
		return zero, err
	}
	raw, err := readGit(ctx, repo.SourceDir, repo.GitDir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return zero, ErrStateBlocked
	}
	policyAfter, err := removalIndexPolicy(ctx, repo)
	if err != nil {
		return zero, err
	}
	if policyAfter != policyDigest {
		return zero, ErrOperationConflict
	}
	paths, lossBlocked, err := parseRemovalStatus(raw, approved)
	if err != nil {
		return zero, err
	}
	if lossBlocked {
		return zero, ErrOperationConflict // Force cannot resolve collapsed/ignored loss.
	}
	sort.Strings(paths)
	parts := []string{"ygg.removal.loss.v1", repo.SourceDir, repo.GitDir, string(raw), protectionDigest, policyDigest}
	entries := 0
	for i, relative := range paths {
		if i > 0 && paths[i-1] == relative {
			continue
		}
		entries++
		full := filepath.Join(repo.SourceDir, filepath.FromSlash(relative))
		exists, err := checkParents(filepath.Dir(full))
		if err != nil {
			if err == ErrCapacityExceeded {
				return zero, err
			}
			return zero, ErrStateBlocked
		}
		parts = append(parts, relative)
		if !exists {
			parts = append(parts, "absent")
			continue
		}
		info, err := lstat(full)
		if os.IsNotExist(err) {
			parts = append(parts, "absent")
			continue
		}
		if err != nil {
			if err == ErrCapacityExceeded {
				return zero, err
			}
			return zero, ErrStateBlocked
		}
		identity, err := secureIdentity(info) // Lstat identity, never follows the leaf.
		if err != nil {
			return zero, ErrStateBlocked
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			if ctx.Err() != nil || remaining == 0 {
				if remaining == 0 {
					return zero, ErrCapacityExceeded
				}
				return zero, ErrStateBlocked
			}
			remaining--
			link, err = os.Readlink(full)
			if len(link) > MaxPathBytes {
				return zero, ErrCapacityExceeded
			}
			if err != nil {
				return zero, ErrStateBlocked
			}
			after, err := lstat(full)
			if err == ErrCapacityExceeded {
				return zero, err
			}
			if err != nil || !os.SameFile(info, after) || info.Mode() != after.Mode() || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
				return zero, ErrStateBlocked
			}
		}
		parts = append(parts, identity, strconv.FormatUint(uint64(info.Mode()), 10), strconv.FormatInt(info.Size(), 10), strconv.FormatInt(info.ModTime().UnixNano(), 10), link)
	}
	for p, before := range ancestors {
		after, err := lstat(p)
		if err == ErrCapacityExceeded {
			return zero, err
		}
		if err != nil || !after.IsDir() || !os.SameFile(before, after) {
			return zero, ErrStateBlocked
		}
	}
	if ctx.Err() != nil {
		return zero, ErrStateBlocked
	}
	return removalLossObservation{Dirty: len(paths) > 0, Digest: digest(parts...), Entries: entries}, nil
}

type removalHostRequest struct {
	OperationID, RepoID, CheckoutID, CheckoutRef string
}

type removalHostWitness struct {
	Version                                      int
	OperationID, RepoID, CheckoutID, CheckoutRef string
	HostInstance, BindingRevision                string
	State                                        string
	BindingCount                                 int
}

// removalHostChecker is a trusted, in-process authority producer, not a decoder
// of user-provided/serialized permission. It must attest the entire target's
// topology, including absence of extra bindings. It cannot stop/close anything.
// Review and apply must each call it fresh before effects and require the same
// digest. Inventory Host="unknown" and QuiescenceAck cannot bypass this check.
type removalHostChecker interface {
	CheckRemoval(context.Context, removalHostRequest) (removalHostWitness, error)
}

func checkRemovalHost(ctx context.Context, checker removalHostChecker, req removalHostRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if checker == nil || ctx.Err() != nil || !uuidPattern.MatchString(req.OperationID) || !uuidPattern.MatchString(req.CheckoutID) ||
		len(req.RepoID) != 64 || !validOID(req.RepoID) || len(req.CheckoutRef) != 64 || !validOID(req.CheckoutRef) {
		return "", ErrStateBlocked
	}
	if frozen, ok := checker.(*frozenRemovalAuthority); ok {
		return frozen.check(ctx, req)
	}
	w, err := checker.CheckRemoval(ctx, req)
	if ctx.Err() != nil {
		return "", ErrStateBlocked
	}
	if err != nil {
		if errors.Is(err, ErrOperationBusy) {
			return "", ErrOperationBusy
		}
		if errors.Is(err, ErrOperationConflict) {
			return "", ErrOperationConflict
		}
		return "", ErrStateBlocked
	}
	if w.Version != 1 || w.OperationID != req.OperationID || w.RepoID != req.RepoID || w.CheckoutID != req.CheckoutID || w.CheckoutRef != req.CheckoutRef ||
		!validToken(w.HostInstance, 256) || !validToken(w.BindingRevision, 256) || w.BindingCount < 0 || w.BindingCount > 128 {
		return "", ErrOperationConflict
	}
	switch w.State {
	case "unbound":
		if w.BindingCount != 0 {
			return "", ErrOperationConflict
		}
	case "closed":
		if w.BindingCount == 0 {
			return "", ErrOperationConflict
		}
	case "open":
		return "", ErrOperationBusy
	default:
		return "", ErrStateBlocked
	}
	return digest("ygg.removal.host.v1", strconv.Itoa(w.Version), w.OperationID, w.RepoID, w.CheckoutID, w.CheckoutRef,
		w.HostInstance, w.BindingRevision, w.State, strconv.Itoa(w.BindingCount)), nil
}
