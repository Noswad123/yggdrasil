package gitui

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
)

type nativeDetailsReader interface {
	ReadCheckoutDetails(context.Context, worktree.DetailsSelection) (worktree.CheckoutDetails, error)
}

var _ worktreebackend.DetailsReader = (*Backend)(nil)

// ReadDetails uses the optional native Go read service, never a generalized
// JSON action, raw Git fallback, receipt catalog or private-body reader.
func (b *Backend) ReadDetails(parent context.Context, selection worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return worktreebackend.CheckoutDetails{}, err
	}
	if !path(selection.SourceDir) || !path(selection.CommonDir) || !token(selection.RepoID, 128) ||
		!token(selection.SourceReference, 256) || !validCheckout(selection.Checkout) {
		return worktreebackend.CheckoutDetails{}, errors.New("invalid native worktree details selection")
	}
	reader, ok := b.engine.(nativeDetailsReader)
	if !ok {
		return worktreebackend.CheckoutDetails{}, errors.New("native worktree details service unavailable")
	}
	var id *string
	if selection.Checkout.ID != nil {
		value := *selection.Checkout.ID
		id = &value
	}
	r, err := reader.ReadCheckoutDetails(ctx, worktree.DetailsSelection{
		SourceDir: selection.SourceDir, RepositoryID: selection.RepoID, CommonDir: selection.CommonDir,
		SourceReference: selection.SourceReference, Path: selection.Checkout.Path, CheckoutRef: selection.Checkout.Reference, CheckoutID: id,
	})
	if err := ctx.Err(); err != nil {
		return worktreebackend.CheckoutDetails{}, err
	}
	if err != nil {
		// Native storage errors are intentionally not forwarded verbatim; some
		// originate below private metadata reads. Preserve only known categories.
		if errors.Is(err, worktree.ErrOperationBusy) {
			return worktreebackend.CheckoutDetails{}, errors.New("native lifecycle is busy; no current details inferred")
		}
		return worktreebackend.CheckoutDetails{}, errors.New("native details refused; refresh the selection and verify the original --data-root and --state-root; no state was changed")
	}
	fresh := checkout(r.Checkout)
	if r.Repository.SourceDir != selection.SourceDir || r.Repository.ID != selection.RepoID || r.Repository.CommonDir != selection.CommonDir ||
		!validCheckout(fresh) || !sameDetailsTarget(selection.Checkout, fresh) {
		return worktreebackend.CheckoutDetails{}, errors.New("native details source or checkout identity changed")
	}
	private := worktreebackend.PrivateFilesDetails{State: r.PrivateFiles.State}
	if (private.State == "observed" || private.State == "unconfigured") && (!fresh.Available || fresh.Bare || fresh.Prunable || fresh.Reference == "") {
		return worktreebackend.CheckoutDetails{}, errors.New("private status for unavailable checkout")
	}
	switch private.State {
	case "observed":
	case "unconfigured", "busy", "blocked", "limit", "unavailable":
		if len(r.PrivateFiles.Files) != 0 {
			return worktreebackend.CheckoutDetails{}, errors.New("unexpected private status rows")
		}
	default:
		return worktreebackend.CheckoutDetails{}, errors.New("invalid private status state")
	}
	if len(r.PrivateFiles.Files) > 128 {
		return worktreebackend.CheckoutDetails{}, errors.New("private status mapping limit exceeded")
	}
	seen := make(map[string]bool)
	for _, file := range r.PrivateFiles.Files {
		if !detailsRelativePath(file.Path) || seen[file.Path] {
			return worktreebackend.CheckoutDetails{}, errors.New("invalid or duplicate private mapping path")
		}
		seen[file.Path] = true
		switch file.State {
		case "linked", "tracked", "store-missing", "conflict", "missing":
		default:
			return worktreebackend.CheckoutDetails{}, errors.New("invalid private mapping status")
		}
		private.Files = append(private.Files, worktreebackend.PrivateFileStatus{Path: file.Path, State: file.State})
	}
	selection.Checkout = fresh
	return worktreebackend.CheckoutDetails{Selection: selection, PrivateFiles: private}, nil
}

func sameDetailsTarget(expected, actual worktreebackend.Checkout) bool {
	return actual.Path == expected.Path && actual.Reference == expected.Reference &&
		(expected.ID == nil || actual.ID != nil && *actual.ID == *expected.ID)
}

func detailsRelativePath(value string) bool {
	if !text(value, worktree.MaxPathBytes, true) || filepath.IsAbs(value) || filepath.ToSlash(filepath.Clean(value)) != value || strings.ContainsAny(value, "\\\r\n") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") || strings.EqualFold(part, ".gitignore") {
			return false
		}
	}
	return true
}
