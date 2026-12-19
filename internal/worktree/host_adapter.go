package worktree

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

const maxHostResultBytes = 4096

// hostAdapter is an explicitly injected, cooperative in-process contract, not a
// provider wire protocol. Callers MUST release owner/private leases before every
// adapter call. They own cancellation and must not abandon timeout goroutines.
// Only registered, ready checkouts may be presented, in an explicit mode. Callers must
// check platform support and hostPresentationResultFits before Present. Errors,
// canceled calls and malformed replies are normalized by the caller to unknown
// with the expected call; they never grant retry or removal authority.
// Settled failed/none is a permanent, atomic, idempotent fence on the original
// Call, including Present arriving AFTER InspectPresentation returns. An absent
// binding or a momentarily idle invoker is NOT settlement. Adapters must close or
// tombstone that call identity before reporting failed/none; no owner epoch can
// provide this external-effect guarantee on their behalf.
type hostAdapter interface {
	Capabilities(context.Context, hostDestination) (hostCapabilities, error)
	InspectBinding(context.Context, hostBindingRequest) (hostBindingObservation, error)
	Present(context.Context, hostPresentRequest) (hostPresentationReply, error)
	InspectPresentation(context.Context, hostPresentationRequest) (hostPresentationObservation, error)
	CheckRemoval(context.Context, hostRemovalRequest) (hostRemovalObservation, error)
}

type hostDestination struct {
	AdapterID    string `json:"adapter_id"`
	EndpointID   string `json:"endpoint_id"`
	HostInstance string `json:"host_instance"`
}

type hostReferences struct {
	Workspace         string `json:"workspace,omitempty"`
	Tab               string `json:"tab,omitempty"`
	Pane              string `json:"pane,omitempty"`
	Terminal          string `json:"terminal,omitempty"`
	RuntimeGeneration string `json:"runtime_generation,omitempty"`
}

// Every flag is emitted, including false. Persisted readers must separately
// enforce required-field presence; typed in-process values have no missing bool.
type hostReferenceProfile struct {
	Workspace         bool `json:"workspace"`
	Tab               bool `json:"tab"`
	Pane              bool `json:"pane"`
	Terminal          bool `json:"terminal"`
	RuntimeGeneration bool `json:"runtime_generation"`
}

type hostCapabilities struct {
	Version     int                  `json:"version"`
	Destination hostDestination      `json:"destination"`
	Platforms   []string             `json:"platforms"`
	Modes       []string             `json:"modes"`
	References  hostReferenceProfile `json:"references"`
}

type hostCall struct {
	Version            int             `json:"version"`
	NamespaceID        string          `json:"namespace_id"`
	RepoID             string          `json:"repo_id"`
	OperationID        string          `json:"operation_id"`
	CheckoutID         string          `json:"checkout_id"`
	CheckoutRef        string          `json:"checkout_ref"`
	Destination        hostDestination `json:"destination"`
	IntentDigest       string          `json:"intent_digest"`
	RootIdentityDigest string          `json:"root_identity_digest"`
}

type hostBinding struct {
	Destination         hostDestination `json:"destination"`
	AssociationRevision string          `json:"association_revision"`
	References          hostReferences  `json:"references"`
}

type hostBindingRequest struct {
	Call hostCall `json:"call"`
}

type hostBindingObservation struct {
	Version          int          `json:"version"`
	Call             hostCall     `json:"call"`
	State            string       `json:"state"`
	TopologyRevision string       `json:"topology_revision"`
	Binding          *hostBinding `json:"binding,omitempty"`
}

type hostPresentRequest struct {
	Call                     hostCall     `json:"call"`
	Path                     string       `json:"path"`
	Mode                     string       `json:"mode"`
	ExpectedTopologyRevision string       `json:"expected_topology_revision"`
	ExpectedBinding          *hostBinding `json:"expected_binding,omitempty"`
}

type hostPresentationReply struct {
	Version int          `json:"version"`
	Call    hostCall     `json:"call"`
	Outcome string       `json:"outcome"`
	Settled bool         `json:"settled"`
	Effect  string       `json:"effect"`
	Binding *hostBinding `json:"binding,omitempty"`
}

type hostPresentationRequest struct {
	Call hostCall `json:"call"`
}

type hostPresentationObservation struct {
	Version int                    `json:"version"`
	Call    hostCall               `json:"call"`
	State   string                 `json:"state"`
	Reply   *hostPresentationReply `json:"reply,omitempty"`
}

type hostRemovalRequest struct {
	Call    hostCall    `json:"call"`
	Binding hostBinding `json:"binding"`
}

// Closed and unbound observations grant no stop/close authority. Unbound uses
// an exactly zero binding and attests absence across the target's topology.
type hostRemovalObservation struct {
	Version          int         `json:"version"`
	Call             hostCall    `json:"call"`
	Binding          hostBinding `json:"binding"`
	State            string      `json:"state"`
	TopologyRevision string      `json:"topology_revision"`
	BindingCount     int         `json:"binding_count"`
	ExtraTargets     bool        `json:"extra_targets"`
}

type hostEndpoint struct {
	Destination hostDestination
	Adapter     hostAdapter
}

// The map is constructed once and never mutated. Keys omit incarnation so a
// replaced host can be distinguished from a missing endpoint, without fallback.
type hostCatalog struct {
	entries map[[2]string]hostEndpoint
}

func newHostCatalog(entries []hostEndpoint) (*hostCatalog, error) {
	if len(entries) > 128 {
		return nil, ErrCapacityExceeded
	}
	c := &hostCatalog{entries: make(map[[2]string]hostEndpoint, len(entries))}
	for _, entry := range entries {
		if !validHostDestination(entry.Destination) || entry.Adapter == nil {
			return nil, ErrStateBlocked
		}
		v := reflect.ValueOf(entry.Adapter)
		switch v.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if v.IsNil() {
				return nil, ErrStateBlocked
			}
		}
		key := [2]string{entry.Destination.AdapterID, entry.Destination.EndpointID}
		if _, exists := c.entries[key]; exists {
			return nil, ErrStateBlocked
		}
		c.entries[key] = entry
	}
	return c, nil
}

func (c *hostCatalog) resolve(dest hostDestination) (hostAdapter, error) {
	if c == nil || !validHostDestination(dest) {
		return nil, ErrStateBlocked
	}
	entry, ok := c.entries[[2]string{dest.AdapterID, dest.EndpointID}]
	if !ok {
		return nil, ErrStateBlocked
	}
	if entry.Destination != dest {
		return nil, ErrPlanChanged
	}
	return entry.Adapter, nil
}

// capabilities must also be called outside all owner/private leases. There is
// no ambient discovery, selection, provider default or shared capability update.
func (c *hostCatalog) capabilities(ctx context.Context) ([]hostCapabilities, error) {
	result := make([]hostCapabilities, 0)
	if c == nil {
		return result, nil
	}
	keys := make([][2]string, 0, len(c.entries))
	for key := range c.entries {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i][0] < keys[j][0] || keys[i][0] == keys[j][0] && keys[i][1] < keys[j][1]
	})
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := c.entries[key]
		caps, err := entry.Adapter.Capabilities(ctx, entry.Destination)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := validateHostCapabilities(caps, entry.Destination); err != nil {
			return nil, err
		}
		caps.Platforms = append([]string(nil), caps.Platforms...)
		caps.Modes = append([]string(nil), caps.Modes...)
		result = append(result, caps)
	}
	return result, nil
}

func hostToken(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.:/@", rune(c))) {
			return false
		}
	}
	return true
}

func validHostDestination(dest hostDestination) bool {
	return hostToken(dest.AdapterID, 64) && hostToken(dest.EndpointID, 128) && hostToken(dest.HostInstance, 128)
}

// Semantic validation intentionally does not consult the current GOOS: recorded
// capabilities remain meaningful when read on a different platform.
func validateHostCapabilities(caps hostCapabilities, expectedDest hostDestination) error {
	if caps.Version != 1 || !validHostDestination(expectedDest) || caps.Destination != expectedDest || len(caps.Platforms) == 0 || len(caps.Platforms) > 2 || len(caps.Modes) == 0 || len(caps.Modes) > 2 {
		return ErrStateBlocked
	}
	seen := make(map[string]bool, len(caps.Platforms))
	for _, platform := range caps.Platforms {
		if platform != "linux" && platform != "darwin" || seen[platform] {
			return ErrStateBlocked
		}
		seen[platform] = true
	}
	seen = make(map[string]bool, len(caps.Modes))
	for _, mode := range caps.Modes {
		if mode != "create" && mode != "reuse" || seen[mode] {
			return ErrStateBlocked
		}
		seen[mode] = true
	}
	return nil
}

func validateHostCall(call hostCall) error {
	if call.Version != 1 || !validHostDestination(call.Destination) || !uuidPattern.MatchString(call.NamespaceID) || !uuidPattern.MatchString(call.OperationID) || !uuidPattern.MatchString(call.CheckoutID) || !reconciliationHash(call.RepoID) || !reconciliationHash(call.CheckoutRef) || !reconciliationHash(call.IntentDigest) || !reconciliationHash(call.RootIdentityDigest) {
		return ErrStateBlocked
	}
	return nil
}

func validateHostPresentRequest(req hostPresentRequest) error {
	if validateHostCall(req.Call) != nil || !validPathInput(req.Path) || filepath.Clean(req.Path) != req.Path || !hostToken(req.ExpectedTopologyRevision, 128) {
		return ErrStateBlocked
	}
	switch req.Mode {
	case "create":
		if req.ExpectedBinding != nil {
			return ErrStateBlocked
		}
	case "reuse":
		if req.ExpectedBinding == nil || req.ExpectedBinding.Destination != req.Call.Destination || !hostToken(req.ExpectedBinding.AssociationRevision, 128) {
			return ErrStateBlocked
		}
		refs := req.ExpectedBinding.References
		for _, ref := range []string{refs.Workspace, refs.Tab, refs.Pane, refs.Terminal, refs.RuntimeGeneration} {
			if ref != "" && !hostToken(ref, 128) {
				return ErrStateBlocked
			}
		}
	default:
		return ErrStateBlocked
	}
	return nil
}

func validateHostBinding(binding hostBinding, dest hostDestination, profile hostReferenceProfile) error {
	if !validHostDestination(dest) || binding.Destination != dest || !hostToken(binding.AssociationRevision, 128) {
		return ErrStateBlocked
	}
	for _, ref := range []struct {
		value    string
		promised bool
	}{
		{binding.References.Workspace, profile.Workspace},
		{binding.References.Tab, profile.Tab},
		{binding.References.Pane, profile.Pane},
		{binding.References.Terminal, profile.Terminal},
		{binding.References.RuntimeGeneration, profile.RuntimeGeneration},
	} {
		if ref.promised && !hostToken(ref.value, 128) || !ref.promised && ref.value != "" {
			return ErrStateBlocked
		}
	}
	return nil
}

func validateHostBindingObservation(obs hostBindingObservation, call hostCall, profile hostReferenceProfile) error {
	if obs.Version != 1 || validateHostCall(call) != nil || obs.Call != call || obs.TopologyRevision != "" && !hostToken(obs.TopologyRevision, 128) {
		return ErrStateBlocked
	}
	switch obs.State {
	case "fresh":
		if !hostToken(obs.TopologyRevision, 128) || obs.Binding == nil || validateHostBinding(*obs.Binding, call.Destination, profile) != nil {
			return ErrStateBlocked
		}
	case "absent":
		if !hostToken(obs.TopologyRevision, 128) || obs.Binding != nil {
			return ErrStateBlocked
		}
	case "unavailable", "stale", "unknown":
		if obs.Binding != nil {
			return ErrStateBlocked
		}
	default:
		return ErrStateBlocked
	}
	return nil
}

func validateHostPresentationReply(reply hostPresentationReply, call hostCall, profile hostReferenceProfile) error {
	if reply.Version != 1 || validateHostCall(call) != nil || reply.Call != call {
		return ErrStateBlocked
	}
	switch reply.Outcome {
	case "succeeded":
		if !reply.Settled || reply.Effect != "created" && reply.Effect != "reused" || reply.Binding == nil || validateHostBinding(*reply.Binding, call.Destination, profile) != nil {
			return ErrStateBlocked
		}
	case "failed":
		if !reply.Settled || reply.Effect != "none" || reply.Binding != nil {
			return ErrStateBlocked
		}
	case "unknown":
		if reply.Settled || reply.Effect != "unknown" || reply.Binding != nil {
			return ErrStateBlocked
		}
	default:
		return ErrStateBlocked
	}
	b, err := json.Marshal(reply)
	if err != nil || len(`,"result":`)+len(b) > maxHostResultBytes {
		return ErrStateBlocked
	}
	return nil
}

func validateHostedReply(reply hostPresentationReply, call hostCall, profile hostReferenceProfile, p hostedOpenParams) error {
	if validateHostPresentationReply(reply, call, profile) != nil {
		return ErrStateBlocked
	}
	if reply.Outcome == "succeeded" {
		if p.Mode == "create" && reply.Effect != "created" || p.Mode == "reuse" && (reply.Effect != "reused" || p.ExpectedBinding == nil || reply.Binding == nil || *reply.Binding != *p.ExpectedBinding) {
			return ErrStateBlocked
		}
	}
	return nil
}

// Tokens cannot trigger JSON/HTML escaping. Maximal references and revision
// therefore bound every legal result for this exact call and advertised profile.
func hostPresentationResultFits(call hostCall, profile hostReferenceProfile) bool {
	max := strings.Repeat("x", 128)
	refs := hostReferences{}
	if profile.Workspace {
		refs.Workspace = max
	}
	if profile.Tab {
		refs.Tab = max
	}
	if profile.Pane {
		refs.Pane = max
	}
	if profile.Terminal {
		refs.Terminal = max
	}
	if profile.RuntimeGeneration {
		refs.RuntimeGeneration = max
	}
	reply := hostPresentationReply{Version: 1, Call: call, Outcome: "succeeded", Settled: true, Effect: "created", Binding: &hostBinding{Destination: call.Destination, AssociationRevision: max, References: refs}}
	return validateHostPresentationReply(reply, call, profile) == nil
}

// Only a fresh, correlated original reply describes settlement. Absence is not
// settlement, quiescence, or permission to retry.
func validateHostPresentationObservation(obs hostPresentationObservation, call hostCall, profile hostReferenceProfile) error {
	if obs.Version != 1 || validateHostCall(call) != nil || obs.Call != call {
		return ErrStateBlocked
	}
	switch obs.State {
	case "fresh":
		if obs.Reply == nil || validateHostPresentationReply(*obs.Reply, call, profile) != nil {
			return ErrStateBlocked
		}
	case "absent", "unavailable", "stale", "unknown":
		if obs.Reply != nil {
			return ErrStateBlocked
		}
	default:
		return ErrStateBlocked
	}
	return nil
}

func validateHostRemovalObservation(obs hostRemovalObservation, req hostRemovalRequest, profile hostReferenceProfile) error {
	unbound := req.Binding == (hostBinding{})
	if obs.Version != 1 || validateHostCall(req.Call) != nil || !unbound && validateHostBinding(req.Binding, req.Call.Destination, profile) != nil || obs.Call != req.Call || obs.Binding != req.Binding || obs.BindingCount < 0 || obs.BindingCount > 128 || obs.TopologyRevision != "" && !hostToken(obs.TopologyRevision, 128) {
		return ErrStateBlocked
	}
	switch obs.State {
	case "unbound":
		if !unbound || !hostToken(obs.TopologyRevision, 128) || obs.BindingCount != 0 || obs.ExtraTargets {
			return ErrStateBlocked
		}
	case "closed":
		if unbound || !hostToken(obs.TopologyRevision, 128) || obs.BindingCount == 0 || obs.ExtraTargets {
			return ErrStateBlocked
		}
	case "open":
		if unbound || !hostToken(obs.TopologyRevision, 128) {
			return ErrStateBlocked
		}
	case "unavailable", "stale", "unknown":
	default:
		return ErrStateBlocked
	}
	return nil
}
