// Package gitui composes the native Git UI with Yggdrasil's engine API.
package gitui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
)

const (
	maxEntries        = 4096
	maxInventoryBytes = 8 << 20
	readBudget        = 10 * time.Second
)

type Handler interface {
	Handle(context.Context, worktree.Request) worktree.Response
}

// SourceNormalizer binds an invocation subdirectory to its actual checkout root.
// It is normalization only; engine refusals never fall back to raw Git inventory.
type SourceNormalizer func(context.Context, string) (string, error)

type Backend struct {
	engine    Handler
	normalize SourceNormalizer
	sequence  atomic.Uint64
	// Set once by Prepare before publishing the backend to the embedded UI.
	protectedUIRoots []string
	mu               sync.Mutex
	applying         bool
	generation       uint64
	outcomes         []worktreebackend.Outcome
}

func NewBackend(engine Handler, normalize SourceNormalizer) *Backend {
	if normalize == nil {
		normalize = func(ctx context.Context, source string) (string, error) {
			snapshot, err := worktree.Discover(ctx, source)
			return snapshot.Repository.SourceDir, err
		}
	}
	return &Backend{engine: engine, normalize: normalize}
}

var _ worktreebackend.Backend = (*Backend)(nil)

func text(s string, max int, required bool) bool {
	return (!required || s != "") && len(s) <= max && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func token(s string, max int) bool {
	return text(s, max, true) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func path(s string) bool {
	return text(s, worktree.MaxPathBytes, true) && filepath.IsAbs(s) && filepath.Clean(s) == s
}

func validCheckout(c worktreebackend.Checkout) bool {
	return path(c.Path) && (token(c.Reference, 256) || c.Reference == "" && (!c.Available || c.Bare || c.Prunable)) && text(c.Branch, worktree.MaxPathBytes, false) &&
		text(c.Head, 64, false) && (c.ID == nil || token(*c.ID, 128)) &&
		!(c.Detached && c.Branch != "")
}

func checkout(c worktree.Checkout) worktreebackend.Checkout {
	var id *string
	if c.CheckoutID != nil {
		value := *c.CheckoutID
		id = &value
	}
	return worktreebackend.Checkout{Path: c.Path, Branch: c.Branch, Head: c.Head, Reference: c.CheckoutRef,
		ID: id, Main: c.Main, Bare: c.Bare, Detached: c.Detached, Prunable: c.Prunable, Locked: c.Locked, Available: c.Available}
}

type byteLimit struct{ remaining int }

func (w *byteLimit) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, errors.New("Git UI response byte limit exceeded")
	}
	w.remaining -= len(p)
	return len(p), nil
}

func (b *Backend) request(ctx context.Context, action, source string, params any, budget *byteLimit) (worktree.Response, error) {
	if err := ctx.Err(); err != nil {
		return worktree.Response{}, err
	}
	if b.engine == nil {
		return worktree.Response{}, errors.New("Git UI engine unavailable")
	}
	data, err := json.Marshal(params)
	if err != nil {
		return worktree.Response{}, err
	}
	req := worktree.Request{Version: worktree.Version, RequestID: fmt.Sprintf("git-ui-%d", b.sequence.Add(1)), Action: action, SourceDir: source, Params: data}
	r := b.engine.Handle(ctx, req)
	if err := ctx.Err(); err != nil {
		return worktree.Response{}, err
	}
	pageBudget := &byteLimit{remaining: worktree.MaxResponseBytes}
	if err := json.NewEncoder(pageBudget).Encode(r); err != nil {
		return worktree.Response{}, err
	}
	size := worktree.MaxResponseBytes - pageBudget.remaining
	if size > budget.remaining {
		return worktree.Response{}, errors.New("Git UI inventory byte limit exceeded")
	}
	budget.remaining -= size
	if r.Contract != worktree.Contract || r.Version != worktree.Version || r.RequestID != req.RequestID ||
		r.OperationID != nil || r.AttemptID != nil || r.OwnerEpoch != nil || r.Plan != nil || r.Phases != nil || r.Receipt != nil ||
		r.PresentationReceipt != nil || r.RecoveryOriginReceipt != nil || r.Historical || len(r.NextActions) != 0 {
		return worktree.Response{}, errors.New("Git UI read refused or returned an invalid correlated response")
	}
	if r.Disposition == "refused" && r.Error != nil && r.Repository == nil && r.Page == nil && r.Checkout == nil && r.Capabilities == nil {
		if !readErrorCode(r.Error.Code) || !text(r.Error.Message, 2048, true) {
			return worktree.Response{}, errors.New("Git UI returned an invalid native refusal")
		}
		message := fmt.Sprintf("native %s refused (%s): %s", action, r.Error.Code, strconv.QuoteToASCII(r.Error.Message))
		if r.Error.Code == "state_blocked" {
			message += "; verify the original --data-root and --state-root for this repository, or inspect blocked lifecycle metadata. No state was changed."
		}
		return worktree.Response{}, errors.New(message)
	}
	if r.Disposition != "succeeded" || r.Error != nil {
		return worktree.Response{}, errors.New("Git UI read refused or returned an invalid correlated response")
	}
	return r, nil
}

func readErrorCode(code string) bool {
	if len(code) == 0 || len(code) > 64 {
		return false
	}
	for _, r := range code {
		if r < 'a' || r > 'z' {
			if r != '_' && (r < '0' || r > '9') {
				return false
			}
		}
	}
	return true
}

func (b *Backend) capabilities(ctx context.Context, budget *byteLimit) error {
	r, err := b.request(ctx, "capabilities", "", struct{}{}, budget)
	if err != nil {
		return err
	}
	if r.Capabilities == nil || r.Page != nil || r.Checkout != nil || r.Repository != nil {
		return errors.New("invalid Git UI capabilities")
	}
	for _, action := range []string{"list", "open"} {
		if !slices.Contains(r.Capabilities.Actions, action) {
			return errors.New("required Git UI read action unavailable")
		}
	}
	for key, maximum := range map[string]int{"page_size": worktree.MaxPageSize, "response_bytes": worktree.MaxResponseBytes, "inventory_entries": maxEntries, "inventory_bytes": maxInventoryBytes, "read_budget_ms": 10000, "correlation_bytes": 128, "opaque_reference_bytes": 256, "path_bytes": worktree.MaxPathBytes} {
		if n := r.Capabilities.Limits[key]; n <= 0 || n > maximum {
			return errors.New("unsupported Git UI engine bounds")
		}
	}
	return nil
}

func (b *Backend) List(parent context.Context, source string) (worktreebackend.Inventory, error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	generation, idle := b.settingsGeneration()
	result, err := b.list(ctx, source)
	if err != nil {
		return worktreebackend.Inventory{}, err
	}
	b.projectLabels(ctx, &result, generation, idle)
	return result, nil
}

func (b *Backend) list(ctx context.Context, source string) (worktreebackend.Inventory, error) {
	var result worktreebackend.Inventory
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if !path(source) {
		return result, errors.New("invalid Git UI source")
	}
	source, err := b.normalize(ctx, source)
	if err != nil || !path(source) {
		return result, errors.New("cannot normalize Git UI source")
	}
	budget := &byteLimit{remaining: maxInventoryBytes}
	if err := b.capabilities(ctx, budget); err != nil {
		return result, err
	}
	paths, refs, ids, cursors := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	cursor, total := "", -1
	for {
		r, err := b.request(ctx, "list", source, worktree.ListParams{Limit: worktree.MaxPageSize, Cursor: cursor}, budget)
		if err != nil {
			return result, err
		}
		if r.Repository == nil || r.Page == nil || r.Checkout != nil || r.Capabilities != nil {
			return result, errors.New("invalid Git UI inventory envelope")
		}
		repo, page := r.Repository, r.Page
		if repo.SourceDir != source || !token(repo.ID, 128) || !path(repo.CommonDir) || !token(page.Revision, 256) ||
			page.Total < 1 || page.Total > maxEntries || len(page.Items) > worktree.MaxPageSize || len(page.Items) == 0 {
			return result, errors.New("invalid Git UI inventory page")
		}
		if total == -1 {
			total = page.Total
			result = worktreebackend.Inventory{SourceDir: source, RepoID: repo.ID, CommonDir: repo.CommonDir, Revision: page.Revision}
		} else if total != page.Total || result.RepoID != repo.ID || result.CommonDir != repo.CommonDir || result.Revision != page.Revision {
			return result, errors.New("Git UI inventory changed during pagination")
		}
		if len(page.Items) > total-len(result.Checkouts) {
			return result, errors.New("Git UI inventory overflow")
		}
		for _, item := range page.Items {
			c := checkout(item)
			if !validCheckout(c) || paths[c.Path] || c.Reference != "" && refs[c.Reference] || c.ID != nil && ids[*c.ID] {
				return result, errors.New("invalid or duplicate Git UI checkout")
			}
			paths[c.Path] = true
			if c.Reference != "" {
				refs[c.Reference] = true
			}
			if c.ID != nil {
				ids[*c.ID] = true
			}
			result.Checkouts = append(result.Checkouts, c)
		}
		if page.NextCursor == "" {
			if len(result.Checkouts) != total {
				return result, errors.New("incomplete Git UI inventory")
			}
			break
		}
		if !token(page.NextCursor, 512) || cursors[page.NextCursor] || len(result.Checkouts) >= total {
			return result, errors.New("invalid Git UI continuation")
		}
		cursors[page.NextCursor] = true
		cursor = page.NextCursor
	}
	for _, c := range result.Checkouts {
		if c.Path == source && c.Available && !c.Bare && !c.Prunable {
			return result, ctx.Err()
		}
	}
	return result, errors.New("Git UI source is not an available checkout")
}

func (b *Backend) ResolveSwitch(parent context.Context, selection worktreebackend.Selection) (worktreebackend.Checkout, error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	var empty worktreebackend.Checkout
	c := selection.Checkout
	if !path(selection.SourceDir) || !path(selection.CommonDir) || !token(selection.RepoID, 128) || !validCheckout(c) || !c.Available || c.Bare || c.Prunable {
		return empty, errors.New("unsupported Git UI selection")
	}
	source, err := b.normalize(ctx, selection.SourceDir)
	if err != nil || source != selection.SourceDir {
		return empty, errors.New("Git UI source changed")
	}
	budget := &byteLimit{remaining: maxInventoryBytes}
	if err := b.capabilities(ctx, budget); err != nil {
		return empty, err
	}
	r, err := b.request(ctx, "open", source, worktree.OpenParams{Path: c.Path}, budget)
	if err != nil {
		return empty, err
	}
	if r.Repository == nil || r.Checkout == nil || r.Page != nil || r.Capabilities != nil || r.Repository.SourceDir != source ||
		r.Repository.ID != selection.RepoID || r.Repository.CommonDir != selection.CommonDir {
		return empty, errors.New("Git UI open source or repository changed")
	}
	fresh := checkout(*r.Checkout)
	if !validCheckout(fresh) || fresh.Path != c.Path || fresh.Reference != c.Reference || !fresh.Available || fresh.Bare || fresh.Prunable ||
		c.ID != nil && (fresh.ID == nil || *fresh.ID != *c.ID) {
		return empty, errors.New("Git UI checkout selection is stale")
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return fresh, nil
}
