//go:build !linux && !darwin

package main

func handoffInteractiveTerminal(fd uintptr) bool { return false }
