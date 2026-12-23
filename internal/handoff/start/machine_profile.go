package start

import (
	"encoding/json"
	"errors"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/strictjson"
)

const (
	SelectionProfileContract = "ygg.handoff.profile.v2"
	SelectionProfileVersion  = 2
	maxProfileDestinations   = 32
)

// ErrMachine identifies a missing, malformed or unmatched explicit selector.
// Returned selection errors also match ErrProfile and never include user input.
var ErrMachine = errors.New("handoff machine selection required or invalid")

// SelectionProfile is external reusable intent only. All fields are required;
// resolution produces a v1 Profile so previews and saved formats do not change.
// Keep fields explicit: strictjson reflects the closed external schema.
type SelectionProfile struct {
	Contract           string   `json:"contract"`
	Version            int      `json:"version"`
	ID                 string   `json:"id"`
	Revision           uint64   `json:"revision"`
	SourceDir          string   `json:"source_dir"`
	WorktreeParent     string   `json:"worktree_parent"`
	OperationRoot      string   `json:"operation_root"`
	LifecycleStateRoot string   `json:"lifecycle_state_root"`
	LifecycleDataRoot  string   `json:"lifecycle_data_root"`
	Destinations       []Remote `json:"destinations"`
	Policy             Policy   `json:"policy"`
}

// ValidMachine accepts one bounded SSH config alias, never SSH arguments, a
// user@host address or a default selector. It performs no configuration lookup.
func ValidMachine(machine string) bool {
	return len(machine) > 0 && len(machine) <= 128 && profileHostPattern.MatchString(machine)
}

func machineError() error { return errors.Join(ErrProfile, ErrMachine) }

func (p SelectionProfile) resolved(remote Remote) Profile {
	return Profile{
		Contract: ProfileContract, Version: Version, ID: p.ID, Revision: p.Revision,
		SourceDir: p.SourceDir, WorktreeParent: p.WorktreeParent,
		OperationRoot: p.OperationRoot, LifecycleStateRoot: p.LifecycleStateRoot,
		LifecycleDataRoot: p.LifecycleDataRoot, Remote: remote, Policy: p.Policy,
	}
}

// Validate validates every destination, including unselected entries, without IO.
func (p SelectionProfile) Validate() error {
	if len(p.Destinations) > maxProfileDestinations ||
		len(p.Policy.Paths) > handoff.MaxFiles || len(p.Policy.Excluded) > handoff.MaxFiles {
		return profileBounds()
	}
	if len(p.Destinations) == 0 {
		return ErrProfile
	}
	// Bound caller-built strings before marshaling, normalization or map keys.
	budget := MaxProfileBytes
	consume := func(s string) bool {
		if len(s) > budget {
			return false
		}
		budget -= len(s)
		return true
	}
	for _, s := range []string{p.Contract, p.ID, p.SourceDir, p.WorktreeParent,
		p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot} {
		if !consume(s) {
			return profileBounds()
		}
	}
	for _, list := range [][]string{p.Policy.Paths, p.Policy.Excluded} {
		for _, s := range list {
			if !consume(s) {
				return profileBounds()
			}
		}
	}
	for _, remote := range p.Destinations {
		for _, s := range []string{remote.SSHHost, remote.AddressFamily, remote.Root} {
			if !consume(s) {
				return profileBounds()
			}
		}
	}
	if p.Contract != SelectionProfileContract || p.Version != SelectionProfileVersion {
		return ErrProfile
	}
	seen := make(map[string]bool, len(p.Destinations))
	for _, remote := range p.Destinations {
		if err := p.resolved(remote).Validate(); err != nil {
			return err
		}
		if seen[remote.SSHHost] {
			return ErrProfile
		}
		seen[remote.SSHHost] = true
	}
	canonical, err := json.Marshal(p)
	if err != nil {
		return ErrProfile
	}
	if len(canonical) > MaxProfileBytes {
		return profileBounds()
	}
	return nil
}

// DecodeSelectedProfile accepts exactly one v1 or v2 closed profile. An omitted
// machine preserves v1 behavior; v2 always requires an exact explicit alias.
// Only selected intent enters the returned v1 profile and its digest.
func DecodeSelectedProfile(data []byte, machine string) (Profile, error) {
	if machine != "" && !ValidMachine(machine) {
		return Profile{}, machineError()
	}
	if len(data) > MaxProfileBytes {
		return Profile{}, profileBounds()
	}
	// This bounded strict envelope is only for dispatch, never acceptance. Each
	// branch decodes the entire input again against one closed concrete schema.
	// No union schema or permissive fallback can hide extra fields or duplicates.
	var envelope map[string]json.RawMessage
	if err := strictjson.Decode(data, &envelope); err != nil {
		return Profile{}, ErrProfile
	}
	var contract string
	var version int
	if json.Unmarshal(envelope["contract"], &contract) != nil ||
		json.Unmarshal(envelope["version"], &version) != nil {
		return Profile{}, ErrProfile
	}
	switch {
	case contract == ProfileContract && version == Version:
		p, err := DecodeProfile(data)
		if err != nil {
			return Profile{}, err
		}
		if machine != "" && machine != p.Remote.SSHHost {
			return Profile{}, machineError()
		}
		return p, nil
	case contract == SelectionProfileContract && version == SelectionProfileVersion:
		var p SelectionProfile
		if err := strictjson.Decode(data, &p); err != nil {
			return Profile{}, ErrProfile
		}
		if err := p.Validate(); err != nil {
			return Profile{}, err
		}
		if !profileEncodingMatches(data, p) {
			return Profile{}, ErrProfile
		}
		for _, remote := range p.Destinations {
			if machine == remote.SSHHost {
				return p.resolved(remote), nil
			}
		}
		return Profile{}, machineError()
	default:
		return Profile{}, ErrProfile
	}
}

// LoadSelectedProfile uses the same bounded owner-controlled acquisition and
// forbidden-location checks as LoadProfile. Reject bad selectors before IO.
func LoadSelectedProfile(filename, machine string) (Profile, error) {
	if machine != "" && !ValidMachine(machine) {
		return Profile{}, machineError()
	}
	return loadProfile(filename, func(data []byte) (Profile, error) {
		return DecodeSelectedProfile(data, machine)
	})
}
