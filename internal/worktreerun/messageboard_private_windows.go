//go:build windows

package worktreerun

import "fmt"

func readSharedPilotConfiguration(string, string) ([]byte, error) {
	return nil, fmt.Errorf("isolated MessageBoard is unavailable on Windows")
}
