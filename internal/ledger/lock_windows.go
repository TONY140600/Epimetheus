//go:build windows

package ledger

import "os"

// Single-writer assumption on Windows for v0.1.
func lockFile(f *os.File) error   { return nil }
func unlockFile(f *os.File) error { return nil }
