// Package worktreebackend is the neutral read-only boundary for an embedded host.
// It deliberately exposes no Git mutation, raw JSON, or application resource API.
package worktreebackend

import (
	"context"
	"errors"
)

var ErrMutationUnavailable = errors.New("worktree changes are unavailable in this development Git UI; use the existing reviewed Yggdrasil worktree interface")

// Checkout carries observations and an opaque physical selection reference.
// ID is optional: an absent registration does not prevent read-only switching.
type Checkout struct {
	Path      string
	Branch    string
	Head      string
	Reference string
	ID        *string
	Main      bool
	Bare      bool
	Detached  bool
	Prunable  bool
	Locked    bool
	Available bool
}

type Inventory struct {
	SourceDir string
	RepoID    string
	CommonDir string
	Revision  string
	Checkouts []Checkout
	// Labels are presentation only and keyed by exact physical references.
	// A read failure is distinct from an empty, successfully read document.
	Labels      map[string]string
	LabelsError string
}

// Selection is captured by value before dispatching background work. A result
// still needs the UI owner's source/request/selection and busy-state checks.
type Selection struct {
	SourceDir string
	RepoID    string
	CommonDir string
	// Native lifecycle/details callers additionally bind the captured source checkout.
	SourceReference string
	Checkout        Checkout
}

type Backend interface {
	List(context.Context, string) (Inventory, error)
	ResolveSwitch(context.Context, Selection) (Checkout, error)
}

// Services is installed once before the GUI starts. Non-nil services select
// embedded host policy, including when the backend is missing (fail closed).
// The fields must not be changed while any GUI/background work is running.
type Services struct {
	Worktrees Backend
	Lifecycle *Session
	Context   context.Context
}
