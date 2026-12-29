//go:build windows

package worktreerun

import "fmt"

func requirePrivatePilotDirectory(string) error {
	return fmt.Errorf("isolated MessageBoard is unavailable on Windows")
}
