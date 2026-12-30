package cmdhooks

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/spf13/cobra"
)

func (family commands) newHooksAgentInstallCmd() *cobra.Command {
	var settingsPath, inbox string
	var dryRun bool
	command := &cobra.Command{
		Use:   "install",
		Short: "Register the Claude Code guard or install inbox reminders for Codex or Claude Code",
		Long: `Add the WB pre-tool-use guard to a Claude Code settings file.

Merges one PreToolUse entry into the settings document, preserving every other
key and every other hook. Re-running it changes nothing once the entry is
present, so it is safe to run from any automation.

Use --inbox codex or --inbox claude to install only the unread reminders
for SessionStart, UserPromptSubmit and PostToolUse. This preserves existing
guards. Codex uses hooks.json under CODEX_HOME (default ~/.codex). Claude
uses settings.json under CLAUDE_CONFIG_DIR (default ~/.claude).

The guard defaults to ~/.claude/settings.json. Use --dry-run to print the merged
document without writing it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if inbox != "" && inbox != "claude" && inbox != "codex" {
				return fmt.Errorf("--inbox expects codex or claude")
			}
			path := settingsPath
			if path == "" {
				home, err := family.agent.Home()
				if err != nil {
					return fmt.Errorf("locate the home directory: %w", err)
				}
				path = filepath.Join(home, ".claude", "settings.json")
				if inbox != "" {
					env, file := "CLAUDE_CONFIG_DIR", "settings.json"
					if inbox == "codex" {
						env, file = "CODEX_HOME", "hooks.json"
					}
					dir := family.agent.Getenv(env)
					if dir == "" {
						dir = filepath.Join(home, "."+inbox)
					}
					path = filepath.Join(dir, file)
				}
			}
			shellCommand := agentHookShellCommand(family.agent.Executable(), family.agent.Quote)
			merge, label := family.agent.MergeSettings, "pre-tool-use guard"
			if inbox != "" {
				merge, label = family.agent.MergeInbox, "inbox reminders"
				shellCommand = family.agent.Quote(family.agent.Executable()) + " hooks agent inbox 2>/dev/null; exit 0"
			}
			if cmd.Flags().Changed("projects-root") {
				root := family.runtime.Flags().ProjectsRoot
				if !filepath.IsAbs(root) {
					return fmt.Errorf("install requires an absolute --projects-root")
				}
				shellCommand = strings.TrimSuffix(shellCommand, " 2>/dev/null; exit 0") + " --projects-root " + family.agent.Quote(root) + " 2>/dev/null; exit 0"
			}
			if !dryRun && family.agent.LockInstall != nil {
				release, err := family.agent.LockInstall(path)
				if err != nil {
					return err
				}
				defer release()
			}
			document, changed, err := merge(path, shellCommand)
			if err != nil {
				return err
			}
			if dryRun {
				_, err := cmd.OutOrStdout().Write(document)
				return err
			}
			if !changed {
				return shared.WriteFormat(cmd.OutOrStdout(), "%s: %s already registered\n", path, label)
			}
			if err := family.agent.WriteSettings(path, document); err != nil {
				return err
			}
			return shared.WriteFormat(cmd.OutOrStdout(), "%s: %s registered\n%s\n", path, label, shellCommand)
		},
	}
	command.Flags().StringVar(&inbox, "inbox", "", "install unread reminders for codex or claude")
	command.Flags().StringVar(&settingsPath, "settings", "", "settings file to update (default ~/.claude/settings.json)")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "print the merged settings document instead of writing it")
	return command
}

// agentHookShellCommand is the exact string a settings file must run.
//
// The two suffixes are the fail-open guarantee, and they are not decoration.
// Claude Code blocks a tool call when a PreToolUse hook exits 2 and uses its
// stderr as the reason. WB already spends exit 2 on usage errors, so a WB too
// old to know this subcommand — or any typo in the settings file — would exit
// 2 and refuse every tool call on the machine, quoting cobra's help text.
// Discarding stderr and forcing exit 0 removes that channel entirely, leaving
// the JSON document on stdout as the only way this hook can ever say no.
func agentHookShellCommand(executable string, quote func(string) string) string {
	return fmt.Sprintf("%s %s 2>/dev/null; exit 0", quote(executable), agentHookInvocation)
}

const agentHookInvocation = "hooks agent pre-tool-use"
