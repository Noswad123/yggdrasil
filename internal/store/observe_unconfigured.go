package store

import (
	"context"
	"os"
	"path/filepath"
)

// UnconfiguredObservation proves absence only. It is not attachment consent and
// cannot authorize Capture, Attach, private reads, or store initialization.
type UnconfiguredObservation struct {
	Version        int    `json:"version"`
	ScopeDigest    string `json:"scope_digest"`
	CommonIdentity string `json:"common_identity"`
	AncestorDigest string `json:"ancestor_digest"`
}

// ObserveUnconfigured is read-only, including when the store does not exist.
// Any existing store (even partial or malformed) is refused without reading it.
func ObserveUnconfigured(ctx context.Context, source, dataRoot string) (UnconfiguredObservation, error) {
	g := guardBudget{ctx: ctx}
	m, err := g.manager(source, dataRoot)
	if err != nil {
		return UnconfiguredObservation{}, attachmentError(err)
	}
	observe := func() (UnconfiguredObservation, error) {
		id, err := g.identity(m.common, false)
		if err != nil {
			return UnconfiguredObservation{}, err
		}
		if err := g.checkPath(m.dataRoot, true, false); err != nil {
			return UnconfiguredObservation{}, err
		}
		var ancestors []string
		for p := m.dataRoot; ; p = filepath.Dir(p) {
			st, err := g.lstat(p)
			if err == nil {
				if !st.IsDir() {
					return UnconfiguredObservation{}, ErrAttachmentBlocked
				}
				identity, err := guardIdentity(st)
				if err != nil {
					return UnconfiguredObservation{}, err
				}
				ancestors = append(ancestors, p, identity)
			} else if os.IsNotExist(err) {
				ancestors = append(ancestors, p, "absent")
			} else {
				return UnconfiguredObservation{}, err
			}
			if filepath.Dir(p) == p {
				break
			}
		}
		if err := g.checkPath(m.root, true, false); err != nil {
			return UnconfiguredObservation{}, err
		}
		if _, err := g.lstat(m.root); !os.IsNotExist(err) {
			return UnconfiguredObservation{}, ErrAttachmentBlocked
		}
		return UnconfiguredObservation{1, guardDigest(m.common, id, m.dataRoot), id, guardDigest(ancestors...)}, nil
	}
	first, err := observe()
	if err != nil {
		return UnconfiguredObservation{}, attachmentError(err)
	}
	last, err := observe()
	if err != nil || first != last {
		return UnconfiguredObservation{}, ErrAttachmentConsentChanged
	}
	return last, nil
}

func ValidateUnconfiguredObservation(o UnconfiguredObservation, common, dataRoot, commonIdentity string) error {
	return ValidateConsentScope(AttachmentConsent{Version: o.Version, ScopeDigest: o.ScopeDigest, CommonIdentity: o.CommonIdentity, AncestorDigest: o.AncestorDigest}, common, dataRoot, commonIdentity)
}

// ValidateUnconfiguredAncestors binds the opaque absence digest to a caller's
// physical ancestor fence. It performs no reads and grants no transition or
// attachment permission; the caller must independently qualify every change.
func ValidateUnconfiguredAncestors(o UnconfiguredObservation, dataRoot string, ancestors map[string]string) error {
	if !filepath.IsAbs(dataRoot) || filepath.Clean(dataRoot) != dataRoot {
		return ErrAttachmentConsentChanged
	}
	var parts []string
	for p := dataRoot; ; p = filepath.Dir(p) {
		identity, ok := ancestors[p]
		if !ok || identity == "" {
			return ErrAttachmentConsentChanged
		}
		parts = append(parts, p, identity)
		if filepath.Dir(p) == p {
			break
		}
	}
	if guardDigest(parts...) != o.AncestorDigest {
		return ErrAttachmentConsentChanged
	}
	return nil
}
