//go:build linux || darwin

package store

import (
	"os"
	"syscall"
)

func historyLinksOK(st os.FileInfo, published bool) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && (s.Nlink == 1 || published && s.Nlink == 2)
}
