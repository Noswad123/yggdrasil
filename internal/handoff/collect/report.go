package collect

import (
	"encoding/json"
	"errors"

	"yggdrasil/internal/handoff"
)

type Row struct {
	Path        string        `json:"path"`
	Action      string        `json:"action"`
	Baseline    *handoff.File `json:"baseline"`
	Local       *handoff.File `json:"local"`
	Returned    *handoff.File `json:"returned"`
	LocalState  string        `json:"local_state"`
	Disposition string        `json:"disposition"`
	Reason      string        `json:"reason"`
}

type Report struct {
	Contract         string `json:"contract"`
	Version          int    `json:"version"`
	Disposition      string `json:"disposition"`
	OperationID      string `json:"operation_id"`
	CaptureID        string `json:"capture_id"`
	BaselineDigest   string `json:"baseline_digest"`
	CollectionDigest string `json:"collection_digest"`
	PolicyDigest     string `json:"policy_digest"`
	Rows             []Row  `json:"rows"`
	Clean            int    `json:"clean"`
	Conflicts        int    `json:"conflicts"`
	Unknown          int    `json:"unknown"`
	SourceApplied    bool   `json:"source_applied"`
	EvidenceScope    string `json:"evidence_scope"`
	Digest           string `json:"digest"`
}

// The full Review validates the entire observation shape before classification.
// Valid one-path projections then reuse Review's acceptance logic for EVERY row,
// rather than losing later conflicts/unknowns to its first-error return.
func buildCollectReport(base handoff.Export, c handoff.Collection, a handoff.Approval, observations []handoff.Observation, unknownReason string) (*Report, error) {
	err := handoff.Review(base, c, a, observations)
	if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrUnknown) {
		return nil, errors.Join(ErrLocalReview, safeError(err))
	}
	r := &Report{Contract: "ygg.handoff.collect-review.v1", Version: 1, Disposition: "clean", OperationID: c.OperationID, CaptureID: c.CaptureID, BaselineDigest: c.BaselineDigest, CollectionDigest: collectDigest(c), PolicyDigest: a.Digest, Rows: []Row{}, EvidenceScope: "local fixture inventory consistency; not remote completeness or authenticity"}
	old, returned := map[string]handoff.File{}, map[string]handoff.File{}
	for _, f := range base.Files {
		old[f.Path] = f
	}
	for _, f := range c.Files {
		returned[f.Path] = f
	}
	budget := MaxReportBytes - 4096
	for i, change := range c.Changes {
		o := observations[i]
		row := Row{Path: change.Path, Action: change.Action, LocalState: o.State, Disposition: "clean", Local: o.File}
		b := base
		b.Files = []handoff.File{}
		one := c
		one.Files = []handoff.File{}
		one.Changes = []handoff.Change{change}
		if f, ok := old[change.Path]; ok {
			row.Baseline = &f
			b.Files = append(b.Files, f)
		}
		if f, ok := returned[change.Path]; ok {
			row.Returned = &f
			one.Files = append(one.Files, f)
		}
		one.BaselineDigest, _ = b.Digest()
		oneApproval := handoff.Approval{Approved: true, Digest: a.Digest, Paths: []string{change.Path}}
		e := handoff.Review(b, one, oneApproval, []handoff.Observation{o})
		switch {
		case errors.Is(e, ErrUnknown):
			row.Disposition = "unknown"
			row.Reason = "local_unavailable"
			if unknownReason != "" {
				row.Reason = unknownReason
			}
			r.Unknown++
		case errors.Is(e, ErrConflict):
			row.Disposition = "conflict"
			row.Reason = "local_changed"
			if o.State == handoff.Absent {
				row.Reason = "local_missing"
			} else if row.Baseline == nil {
				row.Reason = "local_exists"
			}
			r.Conflicts++
		case e != nil:
			return nil, errors.Join(ErrLocalReview, safeError(e))
		default:
			r.Clean++
		}
		data, _ := json.Marshal(row)
		budget -= len(data) + 1
		if budget < 0 {
			return nil, ErrBounds
		}
		r.Rows = append(r.Rows, row)
	}
	// A failed lineage fence remains unknown even with no affected paths.
	if unknownReason != "" || r.Unknown > 0 {
		r.Disposition = "unknown"
	} else if r.Conflicts > 0 {
		r.Disposition = "conflict"
	}
	data, _ := json.Marshal(r)
	if len(data)+64 > MaxReportBytes {
		return nil, ErrBounds
	}
	r.Digest = collectDigest(r)
	if r.Disposition == "unknown" {
		return r, ErrUnknown
	}
	if r.Disposition == "conflict" {
		return r, ErrConflict
	}
	return r, nil
}
