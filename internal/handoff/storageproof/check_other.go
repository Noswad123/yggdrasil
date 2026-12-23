//go:build !darwin

package storageproof

import (
	"context"
	"errors"
)

func Check(ctx context.Context, path string) (Info, error) {
	return Info{}, errors.New("native Mac storage proof required")
}
func FreeBytes(path string) (uint64, error) {
	return 0, errors.New("native Mac storage capacity required")
}
