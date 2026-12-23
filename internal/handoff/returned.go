package handoff

// ReturnedExport maps a baseline-bound Collection to the existing full-inventory
// transfer format. Current local approval, not historical export permission or
// received filenames, supplies the ingress/read-policy identity. CaptureID remains
// in the separate Collection envelope and recovery receipt. This is pure data
// validation and creates no source, destination, capture or publication authority.
func ReturnedExport(base Export, collection Collection, approval Approval) (Export, error) {
	if err := collection.ValidateAgainst(base, approval); err != nil {
		return Export{}, err
	}
	m := Export{Contract: Contract, Version: Version, OperationID: base.OperationID,
		WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, PolicyDigest: approval.Digest,
		Files: append([]File{}, collection.Files...)}
	if err := m.Validate(); err != nil {
		return Export{}, err
	}
	return m, nil
}
