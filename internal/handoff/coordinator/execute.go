package coordinator

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"time"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/transfer"
)

type executeDeps struct {
	qualification           func(SendPlan) error
	journal                 journalIO
	timeout, cleanupReserve time.Duration
	checkpoint              func(string) error
}

// The admitted local qualification set is intentionally EMPTY. Peer metadata,
// caller booleans and candidate availability cannot open production execution.
func fixedQualification(SendPlan) error { return ErrQualification }

func Execute(ctx context.Context, plan SendPlan, approval ExecuteApproval, source *payload.Retained, peer transport) (Result, error) {
	return execute(ctx, plan, approval, source, peer, executeDeps{qualification: fixedQualification, journal: defaultJournalIO(), timeout: AttemptTimeout, cleanupReserve: CleanupReserve})
}

func execute(ctx context.Context, plan SendPlan, approval ExecuteApproval, source *payload.Retained, peer transport, deps executeDeps) (result Result, err error) {
	result = Result{Contract: ResultContract, Disposition: "refused", Receive: "not_attempted", Sender: "not_attempted", HalfClose: "not_attempted", Reply: "not_attempted"}
	if source == nil {
		return result, ErrRequest
	}
	var journal *attemptJournal
	started := false
	defer func() {
		if closeErr := source.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
		if journal != nil {
			if closeErr := journal.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
		if err == nil && ctx != nil {
			err = ctx.Err()
		}
		if err != nil {
			result.Receipt = nil
			if started {
				result.Disposition = "unknown"
				err = errors.Join(ErrUnknown, err)
			}
		}
	}()
	if ctx == nil || peer == nil {
		return result, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if ValidatePlan(plan) != nil || approval.inspection != source {
		return result, ErrApproval
	}
	plan.LocalRoots = append([]string{}, plan.LocalRoots...)
	plan.Capabilities.Commands = append([]string{}, plan.Capabilities.Commands...)
	approval, err = NewFreshExecuteApproval(plan, source, approval)
	if err != nil {
		return result, err
	}
	if err := source.ValidateExport(approval.Source); err != nil {
		return result, ErrApproval
	}
	result.OperationID = plan.OperationID
	result.AttemptID = plan.AttemptID
	if err := deps.qualification(plan); err != nil {
		result.Disposition = "qualification_blocked"
		return result, err
	}
	if deps.timeout <= 0 || deps.timeout > AttemptTimeout || deps.cleanupReserve <= 0 || deps.cleanupReserve >= deps.timeout || deps.cleanupReserve > CleanupReserve {
		return result, ErrRequest
	}
	end := time.Now().Add(deps.timeout)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(end) {
		end = deadline
	}
	workCtx, stop := context.WithDeadline(ctx, end.Add(-deps.cleanupReserve))
	defer stop()
	cleanupCtx, cleanupStop := context.WithDeadline(context.WithoutCancel(ctx), end)
	defer cleanupStop()
	fresh, err := Preview(workCtx, PlanRequest(plan), source, peer)
	if err != nil {
		return result, err
	}
	if fresh.Digest != plan.Digest || !reflect.DeepEqual(fresh, plan) {
		return result, ErrStale
	}
	if err := source.ValidateExport(approval.Source); err != nil {
		return result, ErrApproval
	}
	if deps.checkpoint != nil {
		if err := deps.checkpoint("before_fence"); err != nil {
			return result, err
		}
	}
	journal, err = beginJournal(workCtx, plan, deps.journal)
	if err != nil {
		return result, err
	}
	if deps.checkpoint != nil {
		if err := deps.checkpoint("before_receive_started"); err != nil {
			return result, err
		}
	}
	if err := journal.Record(workCtx, "receive-started.json", newJournalRecord(plan, "receive-started")); err != nil {
		return result, err
	}
	// Durable started intent makes every later error conservatively unknown,
	// including StartReceive returning an error without an owned session.
	started = true
	result.Disposition = "unknown"
	result.Receive = "unknown"
	if deps.checkpoint != nil {
		if err := deps.checkpoint("before_start"); err != nil {
			return result, err
		}
	}
	if err := workCtx.Err(); err != nil {
		return result, err
	}
	e := transfer.Expected{OperationID: plan.OperationID, WorkspaceID: plan.WorkspaceID, Incarnation: plan.Incarnation, PolicyDigest: plan.PolicyDigest, ManifestDigest: plan.ManifestDigest}
	session, startErr := peer.StartReceive(workCtx, destination.ReceiveApproval{Confirmed: true, Quiescent: true, Root: plan.Root, Expected: e, DestinationPolicyDigest: plan.Capabilities.DestinationPolicyDigest, StagingPolicyDigest: plan.Capabilities.StagingPolicyDigest})
	exchange, exchangeErr := exchangeSession(workCtx, cleanupCtx, session, startErr, source, approval.Source)
	result.Sender = exchange.sender
	result.HalfClose = exchange.halfClose
	result.Reply = exchange.reply
	result.Process = exchange.exit
	if exchangeErr != nil {
		record := newJournalRecord(plan, "result")
		record.Disposition = "unknown"
		record.Sender = result.Sender
		record.HalfClose = result.HalfClose
		record.Reply = result.Reply
		record.Process = result.Process
		return result, errors.Join(exchangeErr, journal.Record(cleanupCtx, "result.json", record))
	}
	if len(exchange.data) > plan.Capabilities.MaxResponseBytes {
		result.Reply = "invalid"
		record := newJournalRecord(plan, "result")
		record.Disposition = "unknown"
		record.Sender = result.Sender
		record.HalfClose = result.HalfClose
		record.Reply = result.Reply
		record.Process = result.Process
		return result, errors.Join(ErrUnknown, ErrNegotiation, journal.Record(cleanupCtx, "result.json", record))
	}
	receipt, ackErr := helper.AcceptReceive(bytes.NewReader(exchange.data), source.Manifest(), helper.ReceiptExpectation{Transfer: e, DestinationPolicyDigest: plan.Capabilities.DestinationPolicyDigest, StagingPolicyDigest: plan.Capabilities.StagingPolicyDigest}, exchange.exit)
	if ackErr != nil || !exchange.eof {
		record := newJournalRecord(plan, "result")
		record.Disposition = "unknown"
		record.Sender = result.Sender
		record.HalfClose = result.HalfClose
		record.Reply = "invalid"
		record.Process = result.Process
		result.Reply = "invalid"
		return result, errors.Join(ErrUnknown, ackErr, journal.Record(cleanupCtx, "result.json", record))
	}
	result.Reply = "verified"
	result.Receive = "acknowledged"
	if err := source.Close(); err != nil {
		return result, err
	}
	if deps.checkpoint != nil {
		if err := deps.checkpoint("before_result"); err != nil {
			return result, err
		}
	}
	if err := workCtx.Err(); err != nil {
		return result, err
	}
	record := newJournalRecord(plan, "result")
	record.Disposition = "acknowledged"
	record.Sender = result.Sender
	record.HalfClose = result.HalfClose
	record.Reply = result.Reply
	record.Process = result.Process
	record.Receipt = &receipt
	if err := journal.Record(workCtx, "result.json", record); err != nil {
		return result, err
	}
	if err := journal.Close(); err != nil {
		return result, err
	}
	if err := workCtx.Err(); err != nil {
		return result, err
	}
	result.Disposition = "acknowledged"
	result.Receipt = &receipt
	return result, nil
}
