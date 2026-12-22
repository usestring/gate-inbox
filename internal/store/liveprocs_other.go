//go:build !linux

package store

// unregisteredProcesses has no process table to read here; only processes
// that registered themselves are found.
func unregisteredProcesses(string) []LiveProcess { return nil }
