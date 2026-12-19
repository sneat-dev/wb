//go:build windows

package agents

import "os"

// fileOwnedByCurrentUser accepts every file on Windows, whose file metadata
// carries no POSIX owner; contained execution never runs there.
func fileOwnedByCurrentUser(os.FileInfo) bool { return true }
