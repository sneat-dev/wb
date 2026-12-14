package runexec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/user"
	"strings"

	"github.com/sneat-dev/wb/internal/process"
	"github.com/sneat-dev/wb/internal/worktrees"
)

type principalOperations struct {
	LookupEnv       func(string) (string, bool)
	CurrentIdentity func() worktrees.AgentIdentity
	GitUserEmail    func() string
	CurrentUser     func() (*user.User, error)
}

func defaultPrincipalOperations() principalOperations {
	return principalOperations{
		LookupEnv:       os.LookupEnv,
		CurrentIdentity: worktrees.CurrentIdentity,
		GitUserEmail:    defaultGitUserEmail,
		CurrentUser:     user.Current,
	}
}

func defaultGitUserEmail() string {
	return gitGlobalUserEmail(func(name string, args ...string) ([]byte, error) {
		// Interactive leaves the child in wb's process group with no
		// cancellation: the same command exec.Command builds.
		return process.CommandContextInteractive(context.Background(), true, name, args...).Output()
	})
}

func gitGlobalUserEmail(run func(string, ...string) ([]byte, error)) string {
	output, err := run("git", "config", "--global", "--get", "user.email")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

func resolvePrincipalWith(ops principalOperations) string {
	if value, ok := ops.LookupEnv("WB_CCI_PRINCIPAL"); ok && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	if sessionPrincipal := currentSessionPrincipal(ops.LookupEnv, ops.CurrentIdentity); sessionPrincipal != "" {
		return sessionPrincipal
	}
	if email := strings.TrimSpace(ops.GitUserEmail()); email != "" {
		sum := sha256.Sum256([]byte(strings.ToLower(email)))
		return "git:" + hex.EncodeToString(sum[:])
	}
	if currentUser, err := ops.CurrentUser(); err == nil && currentUser != nil {
		if name := strings.TrimSpace(currentUser.Username); name != "" {
			return "user:" + name
		}
		if uid := strings.TrimSpace(currentUser.Uid); uid != "" {
			return "uid:" + uid
		}
	}
	return ""
}

func currentSessionPrincipal(lookupEnv func(string) (string, bool), currentIdentity func() worktrees.AgentIdentity) string {
	identity := currentIdentity()
	if sessionID := strings.TrimSpace(identity.WBSessionID); sessionID != "" {
		return "session:" + sessionID
	}
	if sessionID, ok := lookupEnv(worktrees.EnvSessionID); ok && strings.TrimSpace(sessionID) != "" {
		return "session:" + strings.TrimSpace(sessionID)
	}
	if agent := strings.TrimSpace(identity.Agent()); agent != "" {
		return "agent:" + agent
	}
	return ""
}
