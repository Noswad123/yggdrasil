//go:build !linux && !darwin

package store

import "os"

func historyLinksOK(os.FileInfo, bool) bool { return false }
