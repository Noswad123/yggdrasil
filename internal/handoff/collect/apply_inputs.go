package collect

import (
	"bytes"

	"yggdrasil/internal/handoff/start"
)

// LoadApplyInputs reads explicit external evidence only. Historical ready and
// collect envelopes do not authorize source access or acknowledge completion.
func LoadApplyInputs(profileFile, machine, operationID, captureID, readyFile, policyFile, recoveryRoot, collectResultFile string) (ApplyInputs, error) {
	if !start.ValidMachine(machine) || !collectUUID.MatchString(operationID) || !collectUUID.MatchString(captureID) {
		return ApplyInputs{}, ErrRequest
	}
	names := []string{profileFile, readyFile, policyFile, recoveryRoot, collectResultFile}
	for i := range names {
		var err error
		names[i], err = collectAbsolute(names[i])
		if err != nil {
			return ApplyInputs{}, err
		}
	}
	// Use the unchanged profile decoder with this loader's checked-close reader.
	// Only the profile may be read before its protected roots are known.
	data, err := readCollectInput(names[0], start.MaxProfileBytes, nil)
	if err != nil {
		return ApplyInputs{}, err
	}
	p, err := start.DecodeSelectedProfile(data, machine)
	if err != nil {
		return ApplyInputs{}, ErrRequest
	}
	roots := append(collectRoots(p), names[3])
	// Fence physical aliases before reading any selected protected metadata.
	if err := collectPhysicalRoots(roots); err != nil {
		return ApplyInputs{}, err
	}
	for _, name := range []string{names[0], names[1], names[2], names[4]} {
		if !collectExternal(name, roots) {
			return ApplyInputs{}, ErrFile
		}
	}
	for _, root := range collectRoots(p) {
		if collectWithin(root, names[3]) || collectWithin(names[3], root) {
			return ApplyInputs{}, ErrRequest
		}
	}
	in := ApplyInputs{Profile: p, OperationID: operationID, CaptureID: captureID, RecoveryRoot: names[3]}
	data, err = readCollectInput(names[2], MaxPolicyBytes, roots)
	if err != nil {
		return ApplyInputs{}, err
	}
	in.Policy, err = DecodePolicy(data, p)
	if err != nil {
		return ApplyInputs{}, err
	}
	data, err = readCollectInput(names[1], start.MaxPreviewBytes, roots)
	if err != nil {
		return ApplyInputs{}, err
	}
	in.LocalReady, err = start.DecodeLocalReady(bytes.NewReader(data))
	if err != nil {
		return ApplyInputs{}, ErrLocalReady
	}
	data, err = readCollectInput(names[4], MaxApplyBytes, roots)
	if err != nil {
		return ApplyInputs{}, err
	}
	in.CollectResult, err = DecodeCollectResult(bytes.NewReader(data))
	if err != nil {
		return ApplyInputs{}, err
	}
	if err := ValidateApplyInputs(in); err != nil {
		return ApplyInputs{}, err
	}
	return in, nil
}

// LoadApplyPlan reads a complete external plan without converting its contents
// into permission. Fresh inputs, acknowledgments and Apply's gate remain required.
func LoadApplyPlan(filename string, in ApplyInputs) (ApplyPlan, error) {
	if err := ValidateApplyInputs(in); err != nil {
		return ApplyPlan{}, err
	}
	roots := append(collectRoots(in.Profile), in.RecoveryRoot)
	if err := collectPhysicalRoots(roots); err != nil {
		return ApplyPlan{}, err
	}
	name, err := collectAbsolute(filename)
	if err != nil {
		return ApplyPlan{}, err
	}
	data, err := readCollectInput(name, MaxApplyBytes, roots)
	if err != nil {
		return ApplyPlan{}, err
	}
	return DecodeApplyPlan(bytes.NewReader(data))
}
