//go:build !linux

package main

import (
	"os"
	"yggdrasil/internal/handoff/destination"
)

func nativePlatform() (platform, error)                     { return platform{}, destination.ErrUnsupported }
func bundleEUID() uint32                                    { return 0 }
func bundleOpenAt(*os.File, string, bool) (*os.File, error) { return nil, destination.ErrUnsupported }
func bundleStat(*os.File) (bundleStamp, error)              { return bundleStamp{}, destination.ErrUnsupported }
func bundleSelf() (*os.File, error)                         { return nil, destination.ErrUnsupported }
