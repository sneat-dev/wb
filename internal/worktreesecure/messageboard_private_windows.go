//go:build windows

package worktreesecure

import "fmt"

// RequirePrivatePilotDirectory checks the owner and permissions of a pilot directory.
func RequirePrivatePilotDirectory(string) error {
	return fmt.Errorf("isolated MessageBoard is unavailable on Windows")
}
