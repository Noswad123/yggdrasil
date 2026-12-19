package worktree

import "reflect"

// Public caller choices are immutable intent, not a reconstruction from the
// resolved checkout or inherited presentation lineage. Internal callers omit it.
type publicHostedIntent struct {
	Action string     `json:"action"`
	Params OpenParams `json:"params"`
}

func bindPublicHostedIntent(review hostedOpenReview, original *publicHostedIntent) (hostedOpenReview, error) {
	if original == nil {
		return review, nil
	}
	p, err := decodeHostedOpenParams(review.Intent)
	if err != nil || original.Action != "open" || p.RetryOfOperationID != "" || !publicHostedResolvedChoicesMatch(original.Params, p, review.Plan) {
		return hostedOpenReview{}, ErrOperationConflict
	}
	// Freeze caller-owned pointers before retaining them in the review.
	data, err := marshalState(original)
	var frozen publicHostedIntent
	if err != nil || completePublicJSON(data, &frozen) != nil {
		return hostedOpenReview{}, ErrOperationConflict
	}
	p.Public = &frozen
	review.Intent.Params, err = marshalState(p)
	if err != nil {
		return hostedOpenReview{}, err
	}
	review.Intent, review.Plan.OriginalIntentDigest, err = canonicalIntent(review.Intent)
	if err != nil {
		return hostedOpenReview{}, err
	}
	review.Plan.Digest, err = planDigest(review.Plan)
	return review, err
}

func publicHostedResolvedChoicesMatch(p OpenParams, internal hostedOpenParams, plan Plan) bool {
	if p.Presentation == nil {
		return false
	}
	v := p.Presentation
	if internal.Destination != (hostDestination{v.AdapterID, v.EndpointID, v.HostInstance}) || internal.Mode != v.Mode || internal.SourceHostedOperationID != v.ReuseSourceOperationID || internal.ReadyRetryOperationID != v.ReadyRetryOperationID {
		return false
	}
	count := 0
	for _, value := range []string{p.CheckoutID, p.Path, p.Branch} {
		if value != "" {
			count++
		}
	}
	return count == 1 && (p.CheckoutID != "" && p.CheckoutID == internal.CheckoutID || p.Path != "" && p.Path == plan.Path || p.Branch != "" && p.Branch == plan.Branch)
}

func publicHostedChoicesMatch(p OpenParams, review hostedOpenReview) bool {
	internal, err := decodeHostedOpenParams(review.Intent)
	return err == nil && internal.Public != nil && internal.Public.Action == "open" && internal.RetryOfOperationID == "" && reflect.DeepEqual(p, internal.Public.Params) && publicHostedResolvedChoicesMatch(p, internal, review.Plan)
}
