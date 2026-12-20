//go:build linux || darwin

package worktreeui

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/worktree"
)

func TestRecoveryWorkerCorrelatesActualPreparedApplyAndRetiresOnClose(t *testing.T) {
	for _, kind := range []EffectKind{PreviewAttachmentRetry, PreviewObserveReconcile} {
		t.Run(string(kind), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			var m Model
			var engine worktree.Engine
			if kind == PreviewAttachmentRetry {
				m, engine, _, _, _ = recoveryFailedAttachment(t, ctx)
				m, _ = click(m, Recovery)
				m, _ = click(m, ToggleRecoveryChoice)
			} else {
				m, engine, _, _ = recoveryUnknownGit(t, ctx)
			}
			m, effects := click(m, Preview)
			m, _, _ = recoveryStep(t, ctx, engine, m, effects, "preview", "")
			m, effects = click(m, Apply)
			if len(effects) != 1 {
				t.Fatal("native recovery plan was not admitted")
			}
			e := effects[0]
			for _, test := range []struct {
				name  string
				edit  func(*worktree.Response)
				valid bool
			}{
				{name: "matching_success", valid: true},
				{name: "matching_partial", valid: true, edit: func(r *worktree.Response) {
					r.Disposition = "partial"
					r.Error = &worktree.Error{Code: "native_partial"}
				}},
				{name: "matching_unknown", valid: true, edit: func(r *worktree.Response) {
					r.Disposition = "unknown"
					r.Error = &worktree.Error{Code: "outcome_unknown"}
				}},
				{name: "matching_without_receipt", valid: true, edit: func(r *worktree.Response) { r.Receipt = nil }},
				{name: "refused_without_ids", valid: true, edit: func(r *worktree.Response) {
					r.Disposition = "refused"
					r.OperationID, r.AttemptID, r.Receipt = nil, nil, nil
					r.Error = &worktree.Error{Code: "native_refusal"}
				}},
				{name: "refused_matching_ids", valid: true, edit: func(r *worktree.Response) { r.Disposition = "refused" }},
				{name: "wrong_contract", edit: func(r *worktree.Response) { r.Contract = "unrelated" }},
				{name: "wrong_version", edit: func(r *worktree.Response) { r.Version++ }},
				{name: "wrong_request", edit: func(r *worktree.Response) { r.RequestID = "unrelated" }},
				{name: "wrong_parent", edit: func(r *worktree.Response) { id := "44444444-4444-4444-8444-444444444444"; r.OperationID = &id }},
				{name: "wrong_attempt", edit: func(r *worktree.Response) { id := "44444444-4444-4444-8444-444444444444"; r.AttemptID = &id }},
				{name: "success_missing_parent", edit: func(r *worktree.Response) { r.OperationID = nil }},
				{name: "success_missing_attempt", edit: func(r *worktree.Response) { r.AttemptID = nil }},
				{name: "partial_missing_parent", edit: func(r *worktree.Response) { r.Disposition, r.OperationID = "partial", nil }},
				{name: "unknown_missing_attempt", edit: func(r *worktree.Response) { r.Disposition, r.AttemptID = "unknown", nil }},
				{name: "wrong_receipt", edit: func(r *worktree.Response) { r.Receipt.OperationID = "44444444-4444-4444-8444-444444444444" }},
				{name: "receipt_parent_attempt_swapped", edit: func(r *worktree.Response) {
					if kind == PreviewAttachmentRetry {
						r.Receipt.OperationID = e.OperationID
					} else {
						r.Receipt.OperationID = e.AttemptID
					}
				}},
				{name: "refused_wrong_parent", edit: func(r *worktree.Response) {
					r.Disposition = "refused"
					id := "44444444-4444-4444-8444-444444444444"
					r.OperationID = &id
				}},
				{name: "refused_wrong_attempt", edit: func(r *worktree.Response) {
					r.Disposition = "refused"
					id := "44444444-4444-4444-8444-444444444444"
					r.AttemptID = &id
				}},
				{name: "refused_wrong_receipt", edit: func(r *worktree.Response) {
					r.Disposition = "refused"
					r.Receipt.OperationID = "44444444-4444-4444-8444-444444444444"
				}},
				{name: "unexpected_preview", edit: func(r *worktree.Response) { r.Disposition = "preview" }},
			} {
				t.Run(test.name, func(t *testing.T) {
					d := newFakeDriver()
					jobs, results, done := make(chan Effect, 1), make(chan Completion, 1), make(chan struct{})
					t.Cleanup(func() { waitTest(t, done); d.Fini() })
					calls := 0
					var expected worktree.Response
					backend := backendFunc(func(_ context.Context, req worktree.Request) worktree.Response {
						calls++
						parent, attempt := req.OperationID, req.AttemptID
						receiptID := parent
						if kind == PreviewAttachmentRetry {
							receiptID = attempt
						}
						r := worktree.Response{Contract: worktree.Contract, Version: worktree.Version, RequestID: req.RequestID, OperationID: &parent, AttemptID: &attempt, Disposition: "succeeded", Receipt: &worktree.Receipt{OperationID: receiptID, Intent: worktree.OriginalIntent{Params: []byte(`{}`)}}, Repository: &worktree.Repository{GitDir: "/native-response"}}
						if test.edit != nil {
							test.edit(&r)
						}
						expected = clone(r)
						return r
					})
					jobs <- e
					close(jobs)
					go worker(ctx, backend, d, jobs, results, done)
					c := waitTest(t, results)
					waitTest(t, done)
					if calls != 1 || !reflect.DeepEqual(c.Effect, e) || !reflect.DeepEqual(c.Response, expected) {
						t.Fatal("worker made extra calls or changed admitted effect/native response")
					}
					if test.valid && c.Err != nil || !test.valid && (c.Err == nil || !strings.Contains(c.Err.Error(), "correlation")) {
						t.Fatal("incorrect recovery Apply response boundary outcome", c.Err)
					}
					closed, _ := Update(m, Input{Kind: Close})
					completed, follow := Complete(closed, c)
					if len(follow) != 0 || completed.Busy || completed.Pending != nil || !completed.Closing || completed.LastStage == nil || completed.LatestMutation == nil || completed.LastStage.OperationID != e.OperationID || completed.LastStage.AttemptID != e.AttemptID || completed.LastStage.SourceDir != e.SourceDir || !reflect.DeepEqual(completed.LastStage.Response, expected) || !reflect.DeepEqual(completed.LatestMutation, completed.LastStage) || !reflect.DeepEqual(completed.Operation, m.Operation) || !reflect.DeepEqual(completed.RecoveryBaseline, m.RecoveryBaseline) {
						t.Fatal("correlation result hung admission, lost native evidence or misattributed closed outcome")
					}
					if c.Err != nil && completed.LastStage.Err != c.Err.Error() {
						t.Fatal("correlation failure was not retained in outcome")
					}
					n, follow := click(completed, Preview)
					if len(follow) != 0 || !reflect.DeepEqual(n, completed) {
						t.Fatal("closed recovery started more effects")
					}
					n, follow = Complete(completed, c)
					if len(follow) != 0 || !reflect.DeepEqual(n, completed) {
						t.Fatal("duplicate worker completion overwrote retained outcome")
					}
				})
			}
		})
	}
}
