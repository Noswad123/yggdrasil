//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBtrfsSingletonReaderUsesActualDirectoryEOF(t *testing.T) {
	for _, count := range []int{0, 1, 2} {
		t.Run(string(rune('0'+count)), func(t *testing.T) {
			base := destinationTemp(t)
			folder := filepath.Join(base, "selected")
			destinationMkdir(t, folder)
			for index := 0; index < count; index++ {
				destinationFile(t, filepath.Join(folder, string(rune('a'+index))), "fixture")
			}
			anchor := destinationOpen(t, base)
			q := kernelMetadata{ctx: context.Background(), sys: anchor}
			name, err := q.SingleName("selected")
			if count == 1 {
				if err != nil || name != "a" {
					t.Fatalf("valid singleton refused: %q %v", name, err)
				}
			} else if !errors.Is(err, ErrBacking) || name != "" {
				t.Fatalf("non-singleton accepted: %q %v", name, err)
			}
			if q.queries != 1 {
				t.Fatal("unbounded or unaccounted reader query")
			}
			if _, err := os.Stat(folder); err != nil {
				t.Fatal("reader changed directory", err)
			}
		})
	}
}
