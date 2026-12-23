//go:build darwin

package main

import (
	"context"
	"errors"
	"runtime"

	"golang.org/x/sys/unix"
)

func probePlatform(ctx context.Context) (platformInfo, error) {
	if err := ctx.Err(); err != nil {
		return platformInfo{}, err
	}
	if runtime.GOOS != "darwin" || (runtime.GOARCH != "arm64" && runtime.GOARCH != "amd64") {
		return platformInfo{}, errors.New("qualification requires native arm64 or amd64 macOS")
	}
	translated, err := unix.SysctlUint32("sysctl.proc_translated")
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return platformInfo{}, errors.New("cannot establish native execution")
	}
	if err == nil && translated != 0 {
		return platformInfo{}, errors.New("translated execution refused")
	}
	// Apple's native-process check treats ENOENT as not translated. ARM64 code
	// itself cannot be an x86 Rosetta process; other probe errors still refuse.
	metadata := func(name string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		s, err := unix.Sysctl(name)
		if err != nil || len(s) == 0 || len(s) > 128 {
			return "", errors.New("OS metadata unavailable or out of bounds")
		}
		for _, b := range []byte(s) {
			if b < 0x20 || b > 0x7e {
				return "", errors.New("nonprintable OS metadata refused")
			}
		}
		return s, ctx.Err()
	}
	product, err := metadata("kern.osproductversion")
	if err != nil {
		return platformInfo{}, err
	}
	kernel, err := metadata("kern.osrelease")
	if err != nil {
		return platformInfo{}, err
	}
	return platformInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, ProductVersion: product, KernelRelease: kernel}, nil
}

func verifyDisk(ctx context.Context, path string) (diskInfo, error) {
	if err := ctx.Err(); err != nil {
		return diskInfo{}, err
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return diskInfo{}, errors.New("cannot inspect existing cache ancestor filesystem")
	}
	filesystem := unix.ByteSliceToString(stat.Fstypename[:])
	mount := unix.ByteSliceToString(stat.Mntonname[:])
	return verifyDiskMetadata(ctx, filesystem, mount, func(ctx context.Context, args ...string) ([]byte, error) {
		return runMetadata(ctx, "/usr/sbin/diskutil", args...)
	})
}
