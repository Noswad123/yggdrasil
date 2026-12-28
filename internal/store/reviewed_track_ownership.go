package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// This proof caches only Git-ownedness. Directory/alias nodes deliberately use
// identity/mode, not directory timestamps: our reviewed exclude and source-link
// publications change directory timestamps. Control FILES and ignore inputs use
// full inode/device/mode/single-link/size/mtime/ctime versions. No source bodies
// are read. Unsupported redirections, ref chains, split/sparse/v4 indexes and
// config includes are refused. Git objects are cooperatively immutable.
type trackOwnershipProof struct {
	nodes    map[string]reviewedAttachNode
	versions map[string]trackSourceVersion
	oids     map[string]string
}

func (p *trackOwnershipProof) add(g *guardBudget, path string) error {
	for q := path; ; q = filepath.Dir(q) {
		if _, ok := p.nodes[q]; !ok {
			n, err := reviewedNode(g, q)
			if err != nil {
				return err
			}
			p.nodes[q] = n
		}
		if filepath.Dir(q) == q {
			break
		}
	}
	return nil
}

func (p *trackOwnershipProof) control(g *guardBudget, path string, limit int, read bool) ([]byte, error) {
	if err := g.checkPath(path, true, false); err != nil {
		return nil, err
	}
	if err := p.add(g, path); err != nil {
		return nil, err
	}
	st, err := g.lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := reviewedTrackVersion(st)
	if err != nil {
		return nil, err
	}
	if v.size < 0 || v.size > int64(limit) {
		return nil, ErrAttachmentLimit
	}
	p.versions[path] = v
	if !read {
		return nil, nil
	}
	b, id, err := g.read(path, limit, false)
	if err != nil {
		return nil, err
	}
	if id != v.identity {
		return nil, ErrAttachmentConsentChanged
	}
	return b, nil
}

func (p *trackOwnershipProof) absent(g *guardBudget, path string) error {
	if err := g.checkPath(path, true, false); err != nil {
		return err
	}
	if err := p.add(g, path); err != nil {
		return err
	}
	if p.nodes[path].identity != "" {
		return ErrAttachmentBlocked
	}
	return nil
}

func (p *trackOwnershipProof) check(g *guardBudget) error {
	if p == nil {
		return ErrAttachmentBlocked
	}
	for path, want := range p.nodes {
		got, err := reviewedNode(g, path)
		if err != nil {
			return err
		}
		if got != want {
			return ErrAttachmentConsentChanged
		}
	}
	for path, want := range p.versions {
		st, err := g.lstat(path)
		if err != nil {
			return err
		}
		got, err := reviewedTrackVersion(st)
		if err != nil {
			return err
		}
		if got != want {
			return ErrAttachmentConsentChanged
		}
	}
	return nil
}

func trackSourceName(path string) bool {
	if path == "" || len(path) > guardPathBytes || filepath.IsAbs(path) || strings.ContainsAny(path, "\\\x00\r\n") {
		return false
	}
	for _, s := range strings.Split(path, "/") {
		if s == "" || s == "." || s == ".." || strings.EqualFold(s, ".git") {
			return false
		}
	}
	return true
}

func trackSourceOID(s string) bool { return len(s) == 40 && attachmentOID(s) }

// Parse ordinary SHA-1 v2/v3 index structure only far enough to rule out split,
// sparse and unknown extensions. Index bytes are metadata, bounded by 8 MiB.
func trackOrdinaryIndex(g *guardBudget, b []byte) error {
	if b == nil {
		return nil
	}
	if len(b) < 32 || string(b[:4]) != "DIRC" {
		return ErrAttachmentBlocked
	}
	version := binary.BigEndian.Uint32(b[4:8])
	if version != 2 && version != 3 {
		return ErrAttachmentBlocked
	}
	count := binary.BigEndian.Uint32(b[8:12])
	if count > guardEntries {
		return ErrAttachmentLimit
	}
	end, offset := len(b)-20, 12
	for i := uint32(0); i < count; i++ {
		if err := g.spend(1); err != nil {
			return err
		}
		start := offset
		if offset+62 > end {
			return ErrAttachmentBlocked
		}
		mode := binary.BigEndian.Uint32(b[offset+24 : offset+28])
		if mode&0170000 == 0040000 {
			return ErrAttachmentBlocked
		}
		flags := binary.BigEndian.Uint16(b[offset+60 : offset+62])
		offset += 62
		if flags&0x4000 != 0 {
			if version != 3 || offset+2 > end {
				return ErrAttachmentBlocked
			}
			offset += 2
		}
		nul := bytes.IndexByte(b[offset:end], 0)
		if nul < 0 || !trackSourceName(string(b[offset:offset+nul])) {
			return ErrAttachmentBlocked
		}
		offset += nul + 1
		offset = start + ((offset-start+7)/8)*8
		if offset > end {
			return ErrAttachmentBlocked
		}
	}
	for offset < end {
		if err := g.spend(1); err != nil {
			return err
		}
		if offset+8 > end {
			return ErrAttachmentBlocked
		}
		sig := string(b[offset : offset+4])
		n := uint64(binary.BigEndian.Uint32(b[offset+4 : offset+8]))
		offset += 8
		if n > uint64(end-offset) {
			return ErrAttachmentBlocked
		}
		switch sig {
		case "TREE", "REUC", "UNTR", "FSMN", "EOIE", "IEOT":
		default:
			return ErrAttachmentBlocked
		}
		offset += int(n)
	}
	return nil
}

func trackPackedRefs(g *guardBudget, b []byte) (map[string]string, error) {
	refs := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if err := g.spend(1); err != nil {
			return nil, err
		}
		if line == "" || strings.HasPrefix(line, "# pack-refs with:") {
			continue
		}
		if strings.HasPrefix(line, "^") && trackSourceOID(line[1:]) {
			continue
		}
		oid, name, ok := strings.Cut(line, " ")
		if !ok || !trackSourceOID(oid) || !strings.HasPrefix(name, "refs/") || !trackSourceName(name) || refs[name] != "" {
			return nil, ErrAttachmentBlocked
		}
		refs[name] = oid
	}
	return refs, nil
}

func trackSourceConfig(g *guardBudget, m *Manager, path string) error {
	b, err := m.sourceGit("config", "--file", path, "--no-includes", "--null", "--list")
	if err != nil {
		return err
	}
	for len(b) > 0 {
		if err = g.spend(1); err != nil {
			return err
		}
		record, rest, ok := bytes.Cut(b, []byte{0})
		if !ok {
			return ErrAttachmentBlocked
		}
		b = rest
		key, value, _ := strings.Cut(string(record), "\n")
		key = strings.ToLower(key)
		if key == "" || strings.HasPrefix(key, "include.") || strings.HasPrefix(key, "includeif.") || key == "core.excludesfile" || key == "core.splitindex" || key == "core.sparsecheckout" || key == "index.sparse" {
			return ErrAttachmentBlocked
		}
		if strings.HasPrefix(key, "extensions.") && !(key == "extensions.worktreeconfig" || key == "extensions.objectformat" && value == "sha1") {
			return ErrAttachmentBlocked
		}
	}
	return nil
}

// An empty OID is authority to omit a HEAD inventory only for a verified
// symbolic unborn branch. Do not treat resolution failures as an empty tree.
// Raw loose/shared-packed evidence is frozen by the caller and rechecked after
// these probes and the full inventories, using the same monotonic guard budget.
func trackVerifySourceHEAD(m *Manager, admin, oid, unbornRef string) error {
	if oid != "" {
		resolved, err := m.sourceGit("--git-dir="+admin, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return err
		}
		if string(resolved) != oid+"\n" {
			return ErrAttachmentConsentChanged
		}
		return nil
	}
	if unbornRef == "" {
		return ErrAttachmentBlocked
	}
	ref, err := m.sourceGit("--git-dir="+admin, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return err
	}
	if string(ref) != unbornRef+"\n" {
		return ErrAttachmentConsentChanged
	}
	for _, args := range [][]string{
		{"show-ref", "--verify", "--quiet", unbornRef},
		{"rev-parse", "--verify", "--quiet", "HEAD"},
	} {
		_, err = m.sourceGit(append([]string{"--git-dir=" + admin}, args...)...)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			if err != nil {
				return err
			}
			return ErrAttachmentBlocked
		}
	}
	return nil
}

func captureTrackOwnership(g *guardBudget, m *Manager, candidate string, meter reviewedTrackMeter, beforeScan func()) (*trackOwnershipProof, error) {
	p := &trackOwnershipProof{nodes: make(map[string]reviewedAttachNode), versions: make(map[string]trackSourceVersion), oids: make(map[string]string)}
	admins := []string{m.common}
	if m.guardAdmin != m.common {
		admins = append(admins, m.guardAdmin)
	}
	// Branch refs (loose AND packed) are shared by linked worktrees. Qualify the
	// common packed-refs once and resolve every admin against that SAME frozen
	// snapshot, never a worktree admin's unrelated/missing packed-refs file.
	var refs map[string]string
	for _, admin := range admins {
		entries, err := g.entries(admin)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "sharedindex.") || entry.Name() == "reftable" {
				return nil, ErrAttachmentBlocked
			}
		}
		for _, name := range []string{"index.lock", "HEAD.lock", "packed-refs.lock", "info/grafts"} {
			if err = p.absent(g, filepath.Join(admin, filepath.FromSlash(name))); err != nil {
				return nil, err
			}
		}
		for _, name := range []string{"config", "config.worktree"} {
			path := filepath.Join(admin, name)
			if _, err = p.control(g, path, guardConfigBytes, true); err != nil {
				return nil, err
			}
			if p.nodes[path].identity != "" {
				if err = trackSourceConfig(g, m, path); err != nil {
					return nil, err
				}
			}
		}
		index, err := p.control(g, filepath.Join(admin, "index"), guardProbeBytes, true)
		if err != nil {
			return nil, err
		}
		if err = trackOrdinaryIndex(g, index); err != nil {
			return nil, err
		}
		if admin == m.common {
			packed, err := p.control(g, filepath.Join(m.common, "packed-refs"), guardConfigBytes, true)
			if err != nil {
				return nil, err
			}
			refs, err = trackPackedRefs(g, packed)
			if err != nil {
				return nil, err
			}
		} else if err = p.absent(g, filepath.Join(admin, "packed-refs")); err != nil {
			return nil, err
		}
		head, err := p.control(g, filepath.Join(admin, "HEAD"), guardPathBytes, true)
		if err != nil {
			return nil, err
		}
		line := strings.TrimSuffix(string(head), "\n")
		unbornRef := ""
		if strings.HasPrefix(line, "ref: ") {
			ref := strings.TrimPrefix(line, "ref: ")
			if !strings.HasPrefix(ref, "refs/heads/") || !trackSourceName(ref) {
				return nil, ErrAttachmentBlocked
			}
			refPath := filepath.Join(m.common, filepath.FromSlash(ref))
			if err = p.absent(g, refPath+".lock"); err != nil {
				return nil, err
			}
			loose, err := p.control(g, refPath, 1024, true)
			if err != nil {
				return nil, err
			}
			line = refs[ref]
			if p.nodes[refPath].identity != "" {
				line = strings.TrimSuffix(string(loose), "\n")
				if !trackSourceOID(line) {
					return nil, ErrAttachmentBlocked
				}
			}
			if line == "" {
				unbornRef = ref
			}
		} else if !trackSourceOID(line) {
			return nil, ErrAttachmentBlocked
		}
		if err = trackVerifySourceHEAD(m, admin, line, unbornRef); err != nil {
			return nil, err
		}
		p.oids[admin] = line
	}
	// Ignore inputs, except info/exclude (already pinned with exact own progress
	// by the orchestrator), must stay unchanged across each eligibility probe.
	for q := filepath.Dir(m.source(candidate)); ; q = filepath.Dir(q) {
		if _, err := p.control(g, filepath.Join(q, ".gitignore"), guardExcludeBytes, false); err != nil {
			return nil, err
		}
		if q == m.worktree {
			break
		}
	}
	if err := p.check(g); err != nil {
		return nil, err
	}
	if beforeScan != nil {
		beforeScan()
	}
	// Fetch every distinct admin's complete index/HEAD inventories. Their UNION
	// uses the same worktree base and candidate for every alias comparison. Only
	// exact duplicate names may share comparison work within this capture; never
	// fold case/Unicode or substitute the index for HEAD (or main for selected).
	// All original control and alias witnesses are checked after the inventories.
	err := meter.measure(g, "ownership.full_scan", func() error {
		if err := m.nestedBoundary(candidate); err != nil {
			return err
		}
		compared := make(map[string]bool)
		for _, admin := range admins {
			oid, qualified := p.oids[admin]
			if !qualified {
				return ErrAttachmentBlocked
			}
			for _, tree := range []bool{false, true} {
				if tree && oid == "" {
					continue
				}
				args := []string{"--git-dir=" + admin, "ls-files", "--full-name", "--cached", "-z"}
				if tree {
					args = []string{"--git-dir=" + admin, "ls-tree", "--full-tree", "-r", "--name-only", "-z", "HEAD"}
				}
				var b []byte
				err := meter.measure(g, "ownership.inventory", func() error {
					var err error
					b, err = m.sourceGit(args...)
					return err
				})
				if err != nil {
					return err
				}
				for len(b) > 0 {
					if err = g.spend(1); err != nil {
						return err
					}
					name, rest, ok := bytes.Cut(b, []byte{0})
					b = rest
					if !ok || !trackSourceName(string(name)) {
						return ErrAttachmentBlocked
					}
					q := string(name)
					if compared[q] {
						continue
					}
					// Witness each alias input before using it, then compare the
					// complete original witness set after all four inventories.
					path := m.worktree
					for _, component := range strings.Split(q, "/") {
						path = filepath.Join(path, component)
						if _, ok := p.nodes[path]; !ok {
							n, err := reviewedNode(g, path)
							if err != nil {
								return err
							}
							p.nodes[path] = n
						}
						n := p.nodes[path]
						if n.identity == "" || !n.mode.IsDir() {
							break
						}
					}
					var related bool
					err = meter.measure(g, "ownership.alias_compare", func() error {
						var err error
						related, err = m.relatedPaths(m.worktree, candidate, q)
						return err
					})
					if err != nil {
						return err
					}
					if related {
						return ErrAttachmentBlocked
					}
					compared[q] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err = p.check(g); err != nil {
		return nil, err
	}
	return p, nil
}

// check-ignore's verbose -z protocol is exactly four NUL-terminated fields for
// one literal candidate. Nonmatching output has three empty fields. Never infer
// eligibility from an exit status alone or tolerate malformed/multiple records.
func trackIgnoreRecord(out []byte, path string, exit int) error {
	fields := bytes.Split(out, []byte{0})
	if len(fields) != 5 || len(fields[4]) != 0 || string(fields[3]) != path {
		return ErrAttachmentBlocked
	}
	if len(fields[0]) == 0 && len(fields[1]) == 0 && len(fields[2]) == 0 {
		if exit != 1 {
			return ErrAttachmentBlocked
		}
		return nil
	}
	line, err := strconv.ParseUint(string(fields[1]), 10, 32)
	if err != nil || line == 0 || len(fields[0]) == 0 || len(fields[2]) == 0 || fields[2][0] == '!' || exit != 0 {
		return ErrAttachmentBlocked
	}
	return nil
}
