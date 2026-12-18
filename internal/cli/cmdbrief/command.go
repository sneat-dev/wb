// Package cmdbrief binds `wb brief check`, `checks`, `show`, `stats` and `label` to the
// brief-check operation (spec/features/brief-check).
package cmdbrief

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// Dependencies are the effects supplied by composition.
type Dependencies struct {
	DefaultConfigPath func() string
	LoadConfig        func(path string) (wbconfig.Decisions, wbconfig.Briefs, error)
	NewProvider       func(wbconfig.DecisionProfile) (briefcheck.Provider, error)
	// NewArbiter builds the arbiter; excludeEnv names the variables it must
	// never receive (every configured voter's key variable).
	NewArbiter func(profile wbconfig.DecisionProfile, excludeEnv []string) (briefcheck.Arbiter, error)
	ReadFile   func(path string) ([]byte, error)
	// OriginalPrompt returns the original prompt recorded for the WB
	// worktree containing dir, if there is one.
	OriginalPrompt func(ctx context.Context, projectsRoot, dir string) (string, bool)
	// Getenv reads a voter's key variable for the check before any call.
	Getenv func(string) string
	// StoreDir is the default store directory for a projects root.
	StoreDir func(projectsRoot string) (string, error)
	Run      func(context.Context, briefcheck.Plan, func() time.Time) briefcheck.Outcome
	Now      func() time.Time
	NewID    func() string
	Version  string
}

// New constructs the brief command family.
func New(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	command := &cobra.Command{
		Use:   "brief",
		Short: "Check agent task briefs with decision models, and analyse past checks",
		Args:  cobra.NoArgs,
	}
	command.AddCommand(newCheckCmd(runtime, deps), newStatsCmd(runtime, deps), newLabelCmd(runtime, deps), newShowCmd(runtime, deps), newChecksCmd(runtime, deps))
	return command
}

// session is what every brief verb resolves first: the configuration and the
// store.
type session struct {
	configPath string
	decisions  wbconfig.Decisions
	briefs     wbconfig.Briefs
	store      briefcheck.Store
}

func openSession(runtime shared.Runtime, deps Dependencies, configPath string) (session, error) {
	state, err := loadSession(runtime, deps, configPath)
	if err != nil {
		return session{}, err
	}
	return state, state.openStore(runtime, deps)
}

// loadSession reads the configuration; openStore then resolves the store.
func loadSession(runtime shared.Runtime, deps Dependencies, configPath string) (session, error) {
	if configPath == "" {
		configPath = deps.DefaultConfigPath()
	}
	decisions, briefs, err := deps.LoadConfig(configPath)
	if err != nil {
		return session{}, runtime.ExitError(shared.ExitUsage, err.Error())
	}
	return session{configPath: configPath, decisions: decisions, briefs: briefs, store: briefcheck.Store{Dir: briefs.Store}}, nil
}

func (state *session) openStore(runtime shared.Runtime, deps Dependencies) error {
	if state.store.Dir != "" {
		return nil
	}
	dir, err := deps.StoreDir(runtime.Flags().ProjectsRoot)
	if err != nil {
		// The invocation was valid; the machine could not provide the
		// store, which is an operational failure.
		return runtime.ExitError(shared.ExitFindings, "resolve the brief store: "+err.Error())
	}
	state.store.Dir = dir
	return nil
}

// maxInputBytes bounds every input read: the brief, the original prompt and
// the standard travel to models whole.
const maxInputBytes = 1 << 20

// readInput reads one bounded, non-empty input; "-" reads stdin.
func readInput(stdin io.Reader, readFile func(string) ([]byte, error), path, label string) ([]byte, error) {
	var raw []byte
	var err error
	if path == "-" {
		raw, err = io.ReadAll(io.LimitReader(stdin, maxInputBytes+1))
		path = "stdin"
	} else {
		raw, err = readFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s %s: %w", label, path, err)
	}
	if len(raw) > maxInputBytes {
		return nil, fmt.Errorf("%s %s is larger than %d bytes", label, path, maxInputBytes)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, fmt.Errorf("%s %s is empty", label, path)
	}
	return raw, nil
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
