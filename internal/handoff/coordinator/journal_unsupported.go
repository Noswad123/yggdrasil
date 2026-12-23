//go:build !linux && !darwin

package coordinator

import (
	"context"
	"os"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
)

const (
	MaxJournalRecords = 3
	MaxJournalBytes   = 64 << 10
	MaxJournalFences  = 128
	journalContract   = "ygg.handoff.attempt-journal.v1"
)

type journalIO struct {
	sync  func(*os.File) error
	close func(*os.File) error
	write func(*os.File, []byte) (int, error)
}

func defaultJournalIO() journalIO {
	return journalIO{sync: (*os.File).Sync, close: (*os.File).Close, write: (*os.File).Write}
}

type journalRecord struct {
	Contract           string                        `json:"contract"`
	Phase              string                        `json:"phase"`
	OperationID        string                        `json:"operation_id"`
	AttemptID          string                        `json:"attempt_id"`
	WorkspaceID        string                        `json:"workspace_id"`
	Incarnation        string                        `json:"incarnation"`
	ManifestDigest     string                        `json:"manifest_digest"`
	SourcePolicyDigest string                        `json:"source_policy_digest"`
	ProfileDigest      string                        `json:"profile_digest"`
	PeerID             string                        `json:"peer_id"`
	HelperDigest       string                        `json:"helper_digest"`
	RootIdentity       string                        `json:"root_identity"`
	PlanDigest         string                        `json:"plan_digest"`
	Disposition        string                        `json:"disposition"`
	Sender             string                        `json:"sender"`
	HalfClose          string                        `json:"half_close"`
	Reply              string                        `json:"reply"`
	Process            helper.ProcessExit            `json:"process"`
	Receipt            *destination.WorkspaceReceipt `json:"receipt"`
}

func newJournalRecord(plan SendPlan, phase string) journalRecord {
	return journalRecord{Contract: journalContract, Phase: phase, OperationID: plan.OperationID,
		AttemptID: plan.AttemptID, WorkspaceID: plan.WorkspaceID, Incarnation: plan.Incarnation,
		ManifestDigest: plan.ManifestDigest, SourcePolicyDigest: plan.PolicyDigest,
		ProfileDigest: plan.ProfileDigest, PeerID: plan.Peer.ID, HelperDigest: plan.Peer.HelperDigest,
		RootIdentity: plan.Root.Identity, PlanDigest: plan.Digest}
}

type attemptJournal struct{}

func validateJournalRoot(context.Context, SendPlan) error { return ErrQualification }

func beginJournal(context.Context, SendPlan, journalIO) (*attemptJournal, error) {
	return nil, ErrQualification
}

func (*attemptJournal) Record(context.Context, string, journalRecord) error {
	return ErrQualification
}

func (*attemptJournal) Close() error { return nil }
