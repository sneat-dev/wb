package worktreerun

import (
	"encoding/json"
	"fmt"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/sneat-dev/wb/internal/worktreesecure"
	"path/filepath"

	"github.com/sneat-dev/wb/internal/wbhome"
)

const SharedPilotEnv = "WB_MESSAGEBOARD_SHARED_PILOT"

type SharedPilotConfiguration struct {
	Board     string `json:"board"`
	BaseURL   string `json:"base_url"`
	SpaceID   string `json:"space_id"`
	SessionID string `json:"session_id"`
	Token     string `json:"token"`
}

// SharedPilot binds a named fixture to the local, corroborated invoking
// process. The operator supplies a private config in the disposable root.
// Only the shared CLI path calls this function.
func SharedPilot(projectsRoot, path, selectedBoard string) (SharedPilotConfiguration, error) {
	if path == "" {
		return SharedPilotConfiguration{}, fmt.Errorf("shared boards are unavailable without an isolated %s configuration", SharedPilotEnv)
	}
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return SharedPilotConfiguration{}, err
	}
	root := filepath.Dir(home)
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil || !filepath.IsAbs(path) || parent != root || !worktrees.IsPilotTemporaryRoot(root) {
		return SharedPilotConfiguration{}, fmt.Errorf("shared MessageBoard configuration must be a file inside the disposable projects root")
	}
	if err := worktreesecure.RequirePrivatePilotDirectory(root); err != nil {
		return SharedPilotConfiguration{}, err
	}
	configBytes, err := readSharedPilotConfiguration(root, filepath.Base(path))
	if err != nil {
		return SharedPilotConfiguration{}, err
	}
	var config SharedPilotConfiguration
	if err := json.Unmarshal(configBytes, &config); err != nil || config.BaseURL == "" || config.SpaceID == "" || config.SessionID == "" || config.Token == "" {
		return SharedPilotConfiguration{}, fmt.Errorf("shared MessageBoard configuration is incomplete or invalid")
	}
	if selectedBoard == "local" || selectedBoard == "" || config.Board != selectedBoard {
		return SharedPilotConfiguration{}, fmt.Errorf("shared MessageBoard selection does not match the isolated configuration")
	}
	service, err := defaultCollaborationSessionPorts().service(root)
	if err != nil {
		return SharedPilotConfiguration{}, err
	}
	actor, err := service.Ports.Caller()
	if err != nil || actor != config.SessionID {
		return SharedPilotConfiguration{}, fmt.Errorf("shared MessageBoard requires the exact registered fixture session")
	}
	return config, nil
}
