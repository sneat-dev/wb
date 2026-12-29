//go:build windows

package worktreerun

import "fmt"

func requirePrivatePilotDirectory(string) error {
	return fmt.Errorf("isolated MessageBoard is unavailable on Windows")
}

func readSharedPilotConfiguration(string, string) ([]byte, error) {
	return nil, fmt.Errorf("isolated MessageBoard is unavailable on Windows")
}
