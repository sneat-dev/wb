// Command wb is the workbench CLI: fleet-wide operations across the user's
// GitHub repositories, plus repo-sync.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sneat-dev/wb/internal/agents"
	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/hooks"
	"github.com/sneat-dev/wb/internal/sessionlaunch"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

// Exit codes are part of wb's contract. Agents and CI branch on them, so they
// are documented in the root help and must not be renumbered.
const (
	exitOK       = 0 // the command ran and reported nothing that needs attention
	exitFindings = 1 // the command ran and reported failures, drift, or findings
	exitUsage    = 2 // the invocation was rejected before any work started
	// exitLandedIncomplete: a landing (pr land, worktree land, pr create
	// --land) merged and verified its change on the base branch, but a
	// follow-up step did not finish. The work is landed; the output names the
	// exact resume command. Never re-land, re-review or revert on this status.
	exitLandedIncomplete = 3
)

// invocation carries the mutable state one run()/runWithStdin() call reads
// and writes, in place of package-level `var` globals (#733): a real CLI
// process calls run() exactly once, so package-level globals never raced
// there, but many cmd/wb tests call run()/runWithStdin() directly with
// t.Parallel(), and every such call shared the same package-level storage —
// a genuine data race the race detector catches (issue #733). Building one
// *invocation per call and closing over it while constructing the command
// tree (newRootCmdFor below) removes the shared mutable state.
//
// commandStarted, extraOrgs, nonInteractive, filterFlag and projectsRoot
// have all moved off package-level globals onto this struct: it binds every
// persistent flag directly to a field here instead of to a package-level
// var, which is why this seam builds the invocation before the command tree
// rather than after — a flag's bound target has to exist when
// PersistentFlags().XxxVar(&target, ...) runs, during tree construction, not
// later when the tree executes. cmd/wb/noglobals_test.go statically enforces
// that no new package-level flag-bound global reappears here.
type invocation struct {
	// commandStarted records that cobra accepted the invocation and began
	// running a command. See the PersistentPreRunE in newRootCmdFor.
	commandStarted bool
	// extraOrgs holds --org, repeatable additional GitHub owners a fleet
	// command queries beyond the ones --projects-root discovers locally.
	extraOrgs []string
	// nonInteractive holds --non-interactive: never use a terminal UI or
	// wait for input, even on a terminal.
	nonInteractive bool
	// quiet holds --quiet, or WB_QUIET on a verb that consumes it: print only
	// the outcome and any refusal, with no progress or heartbeat lines. It is
	// true only for a verb in persistentFlagSupport["quiet"], so a helper
	// shared with a verb that ignores the flag never reads a stray value.
	quiet bool
	// filterFlag holds --filter: only repos whose org/name contains this
	// substring.
	filterFlag string
	// projectsRoot holds --projects-root: the root dir containing
	// {host}/{org}/{repo} clones.
	projectsRoot string
	// helpGroup is the command group the arguments select, when it has no
	// action of its own: it only prints its help. See rejectUnknownSubcommand.
	helpGroup *cobra.Command
}

// defaultProjectsRoot is the root a command uses when --projects-root is not
// given: WB_PROJECTS_ROOT when set, else ~/projects. It is the only place the
// environment is consulted, so the flag always wins over it.
func defaultProjectsRoot() string {
	if override := strings.TrimSpace(os.Getenv(wbhome.EnvOverride)); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "projects")
}

const rootLongHelp = `Workbench CLI — fleet-wide operations across your GitHub repositories.

The fastest agent workflow is:

  Start isolated work:
    wb create <task> [owner/repo]... --model <exact model, or unknown> \
      --original-prompt-file <private file, or - for stdin>

  Inspect progress      wb worktree summary <task>
  Open fleet dashboard  wb dashboard
  Land and clean up     wb land <worktree>...
  Land an open PR       wb pr land <owner/repo#n>
  Clean up the fleet    wb clean            (dry run; --apply retires)

wb create/wb land are root-level aliases for wb worktree create/wb worktree
land, built from the same code so they never drift apart. wb land takes
worktrees of ONE repository only per call — it refuses worktrees from more
than one repository — so a task spanning several repositories still needs
one wb land call per repository, not one call for the whole task.

Not sure which command matches an intent? Search the structured catalog:

  wb commands --search "finish work" --format json

wb is designed for scripts and AI agents as well as people. Every command
terminates, writes results to stdout and diagnostics to stderr, and never waits
for input that was not explicitly piped in. Reporting commands accept a
machine-readable output format.

Exit codes:
  0  success  — the command ran and reported nothing that needs attention
  1  findings — the command ran and reported failures, drift, or policy findings
  2  usage    — the invocation was rejected before any work started
  3  landed, follow-up incomplete — wb land, wb pr land and wb pr create --land
     only: the change IS on the base branch, but canonical sync, branch
     retirement or cleanup did not finish; the output prints the resume command

Terminal-only behaviour, including styled help and live progress reporting,
activates only when its output stream is a terminal. Pass --non-interactive, or
set WB_NON_INTERACTIVE=1, to suppress terminal styling, UIs, and progress lines
even when a terminal is attached.`

// newRootCmdFor builds the command tree for one invocation, closing over inv
// so PersistentPreRunE and flag bindings write into it directly instead of
// into a package-level var or a value fished back out of cobra's context.
// runWithStdin is the only caller that keeps inv afterwards to read
// commandStarted.
func newRootCmdFor(inv *invocation) *cobra.Command {
	root := &cobra.Command{
		Use:           "wb",
		Short:         "Workbench CLI — fleet-wide operations across your GitHub repositories",
		Long:          rootLongHelp,
		SilenceErrors: true,
		SilenceUsage:  true,
		// Without this, cobra runs the root command for a bare `wb` and prints
		// nothing at all. An agent reads an empty successful run as "the tool
		// works and there is nothing to do", so show the help instead.
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
		// Cobra validates flags and arguments before any PersistentPreRun, so
		// reaching this hook proves the invocation itself was accepted. That is
		// what separates a usage error (exit 2) from a command that ran and
		// found problems (exit 1) — far more reliable than matching on the text
		// of cobra's error messages. No subcommand may define its own
		// PersistentPreRun, which would shadow this one.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// A bare command group only renders help, as --help does.
			if cmd == inv.helpGroup {
				return nil
			}
			if err := rejectIgnoredPersistentFlags(cmd, args); err != nil {
				return err
			}
			// WB_HOME no longer selects anything. Report the ignored value
			// before any work starts, on stderr, without touching the exit
			// code — a retired variable must not become a rejected command.
			warnIgnoredWBHome(inv, cmd)
			inv.commandStarted = true
			id := persistentCommandID(cmd)
			// WB_QUIET is the environment spelling of --quiet. Unlike the flag
			// it is not rejected where it cannot apply, because a caller may
			// export it for a whole shell; it simply has no effect there.
			if console.QuietRequested() && persistentFlagSupport["quiet"][id] {
				inv.quiet = true
			}
			// Probes and planned operations keep the invoking worktree
			// untouched. Messaging has its own selected authority and must
			// never publish activity to a different checkout by cwd.
			if sideEffectFreeCommand(id) || dependencyCachePlan(cmd) {
				return nil
			}
			// Publish which command is running so anything it writes into a
			// worktree records what touched it, without each call site having
			// to thread the name through.
			worktrees.SetInvokedCommand(id)
			// A lane working in a worktree is using it, whatever it happens to
			// be running. Recording that here — once, from the working
			// directory the command was run in — is what lets WB tell a
			// checkout someone is sitting in from one nobody has touched for a
			// day, without every verb having to remember to say so. It is
			// deliberately keyed to the current directory: a fleet-wide sweep
			// run from somewhere else must not make every lane look busy.
			// A restore refusal or an already-restored checkout must leave
			// even the invoking checkout's journal unchanged.
			if id != "worktree restore" {
				worktrees.TouchHeartbeatForCurrentDirectory(id)
			}
			return nil
		},
	}
	root.PersistentFlags().StringVar(&inv.projectsRoot, "projects-root", defaultProjectsRoot(), "root dir containing {host}/{org}/{repo} clones")
	// The reference documents the declared default, not this machine's
	// resolution of it (a home directory, or WB_PROJECTS_ROOT).
	cmdcatalog.DeclareDefault(root.PersistentFlags().Lookup("projects-root"), "~/projects")
	root.PersistentFlags().StringVar(&inv.filterFlag, "filter", "", "only repos whose org/name contains this substring, or matches this glob (e.g. 'datatug/*')")
	root.PersistentFlags().StringArrayVar(&inv.extraOrgs, "org", nil, "additional GitHub owner to query (repeatable)")
	root.PersistentFlags().BoolVar(&inv.nonInteractive, "non-interactive", false, "never use a terminal UI or wait for input, even on a terminal")
	root.PersistentFlags().BoolVar(&inv.quiet, "quiet", false, "print only the outcome and any refusal, with no progress lines, so the verb's output never needs a pipe (also WB_QUIET=1)")

	// --version is what people and agents reach for first; `wb version` carries
	// the same information and adds --json for programmatic use.
	root.Flags().BoolP("version", "v", false, "print the wb version and exit")

	configureRootHelp(root)
	root.AddCommand(
		groupedRootCommand(newWorktreeCmd(inv), rootGroupAgent),
		groupedRootCommand(newMsgCmd(inv), rootGroupAgent),
		groupedRootCommand(newGitCmd(inv), rootGroupAgent),
		groupedRootCommand(newCreateCmd(inv), rootGroupAgent),
		groupedRootCommand(newLandCmd(inv), rootGroupAgent),
		groupedRootCommand(newCleanCmd(inv), rootGroupAgent),
		groupedRootCommand(newPRCmd(inv), rootGroupAgent),
		groupedRootCommand(newBranchCmd(inv), rootGroupAgent),
		groupedRootCommand(newSessionCmd(inv), rootGroupAgent),
		groupedRootCommand(newLaneCmd(inv), rootGroupAgent),
		groupedRootCommand(newAgentCmd(inv), rootGroupAgent),
		groupedRootCommand(newTaskCmd(inv), rootGroupAgent),
		groupedRootCommand(newBriefCmd(inv), rootGroupAgent),
		groupedRootCommand(newStreamCmd(inv), rootGroupChange),
		groupedRootCommand(newUmbrellaCmd(inv), rootGroupChange),
		groupedRootCommand(newIntegrationCmd(inv), rootGroupChange),
		groupedRootCommand(newHistoryCmd(), rootGroupChange),
		groupedRootCommand(newStatusCmd(inv), rootGroupFleet),
		groupedRootCommand(newFleetCmd(inv), rootGroupFleet),
		groupedRootCommand(newSyncCmd(inv), rootGroupFleet),
		groupedRootCommand(newSyncReportCmd(inv), rootGroupFleet),
		groupedRootCommand(newRepoCmd(inv), rootGroupFleet),
		groupedRootCommand(newCoverageCmd(inv), rootGroupQuality),
		groupedRootCommand(newVerifyCmd(inv), rootGroupQuality),
		groupedRootCommand(newCheckCmd(inv), rootGroupQuality),
		groupedRootCommand(newDeadcodeCmd(), rootGroupQuality),
		groupedRootCommand(newDiskCmd(inv), rootGroupMaintain),
		groupedRootCommand(newCICmd(inv), rootGroupQuality),
		groupedRootCommand(newWaitCmd(inv), rootGroupAgent),
		groupedRootCommand(newHooksCmd(inv), rootGroupQuality),
		groupedRootCommand(newDepsCmd(inv), rootGroupChange),
		groupedRootCommand(newMigrateCmd(inv), rootGroupChange),
		groupedRootCommand(newRunCmd(inv), rootGroupChange),
		groupedRootCommand(newWorkerCmd(inv, defaultDaemonDependencies()), rootGroupMaintain),
		groupedRootCommand(newDashboardCmd(inv), rootGroupFleet),
		groupedRootCommand(newCockpitCmd(inv), rootGroupFleet),
		groupedRootCommand(newDaemonCmd(inv), rootGroupMaintain),
		groupedRootCommand(newRemoteCmd(inv), rootGroupMaintain),
		groupedRootCommand(newPeersCmd(inv), rootGroupMaintain),
		groupedRootCommand(newLayoutCmd(inv), rootGroupMaintain),
		groupedRootCommand(newArchiveCmd(inv), rootGroupMaintain),
		groupedRootCommand(newSelfUpdateCmd(), rootGroupLearn),
		groupedRootCommand(newInstallCmd(), rootGroupLearn),
		groupedRootCommand(newUpgradeCmd(), rootGroupLearn),
		groupedRootCommand(newSkillsCmd(), rootGroupLearn),
		groupedRootCommand(newVersionCmd(), rootGroupLearn),
		groupedRootCommand(newCommandsCmd(), rootGroupLearn),
	)
	applyRelatedCommandGroups(root, relatedCommandGroups)

	return root
}

// sideEffectFreeCommand reports whether the command with this id must record no
// heartbeat and no invoked-command marker: `version` (a status probe, see
// cli-install#req:version-json-side-effect-free), `cockpit export` (a
// read-only export, cockpit-views#req:cockpit-export-verb) and `disk prune`,
// whose plan must change nothing (disk-prune#req:plan-by-default). Messaging
// verifies its selected authority independently of the invoking directory.
func sideEffectFreeCommand(id string) bool {
	return id == "version" || id == "cockpit export" || id == "disk prune" || strings.HasPrefix(id, "msg ")
}

// persistentFlagSupport is an executable counterpart to
// docs/cli-flag-matrix.md. A persistent flag must either affect the selected
// command or be rejected before that command starts; accepting a flag and
// silently ignoring it is unsafe for scripts and agents.
var persistentFlagSupport = map[string]map[string]bool{
	"projects-root": {
		"lane release": true, "lane cut": true,
		"sync": true, "run": true, "migrate": true,
		"sync-report publish": true,
		"dashboard":           true,
		"cockpit":             true,
		"cockpit export":      true,
		"daemon serve":        true, "daemon start": true, "daemon status": true, "daemon stop": true, "daemon restart": true, "daemon recover": true,
		"daemon operation submit": true, "daemon operation get": true, "daemon operation wait": true, "daemon operation cancel": true,
		// The verb-first spellings run the same implementations, so they take
		// the same persistent flags. Keeping them beside their originals makes
		// a divergence obvious.
		"wait operation": true, "wait agent": true,
		"worker connect": true,
		"deps graph":     true, "deps set": true, "deps bump": true, "deps publish npm": true, "deps drift": true,
		"deps propagate local": true,
		"ci audit":             true,
		"hooks install":        true, "hooks check": true, "hooks repair": true, "hooks run": true,
		"hooks measure": true, "hooks lint": true,
		"hooks lifecycle backfill": true,
		"hooks agent pre-tool-use": true, "hooks agent install": true,
		"coverage": true, "verify": true, "check": true, "status": true, "disk": true,
		"verify receipt": true, "repo transfer cleanup": true,
		"fleet": true, "fleet overview": true, "fleet stats": true, "fleet status": true, "fleet merge-policy": true, "fleet default-branch": true, "remote publish": true,
		"remote status": true, "remote machines": true, "remote enroll": true,
		"cockpit connect": true, "cockpit disconnect": true, "cockpit push": true,
		"remote claim": true, "remote release": true, "remote claims": true,
		"peers invite": true, "peers join": true, "peers list": true, "peers get": true,
		"peers block": true, "peers unblock": true, "peers disconnect": true,
		"layout audit": true, "layout clean": true, "layout migrate": true, "archive clean": true,
		"worktree abort": true, "worktree restore": true, "worktree create": true, "create": true, "worktree guard": true, "worktree marker": true, "worktree rescue": true,
		"worktree active": true, "worktree list": true, "worktree retire": true, "clean": true, "worktree relocate": true, "worktree rename": true,
		"worktree land": true, "land": true,
		"pr land": true, "pr create": true, "pr update": true,
		"git commit": true, "git push": true,
		"pr batch add": true, "integration merge": true,
		"worktree merge acknowledge-unpublished-conflict": true,
		"worktree merge": true, "worktree merge prepare": true, "worktree merge land": true, "worktree merge resume": true, "worktree merge revert": true, "worktree merge acknowledge-landed-failed": true, "worktree merge acknowledge-stranded-landing": true, "worktree merge acknowledge-attested-landing": true, "worktree merge acknowledge-absorbed-conflict": true, "worktree merge acknowledge-retired-prepare-candidate": true, "worktree merge seal-validation-failed": true, "worktree merge supersede-validation-failed": true, "worktree merge prepare-conflict-replacement": true,
		"worktree backfill": true, "worktree adopt": true, "worktree repair-missing-registration": true, "worktree log": true, "worktree info": true,
		"msg send": true, "msg inbox": true, "msg ack": true, "msg read": true, "msg history": true, "msg thread": true, "msg search": true, "msg reply": true, "msg wait": true, "msg ask": true, "msg pending": true, "msg answer": true, "msg cancel": true, "msg remove": true,
		"worktree own": true,
		"stream start": true, "stream join": true, "stream status": true, "stream end": true, "stream delete": true, "stream sync": true,
		"umbrella show": true, "umbrella close": true,
		"worktree set":     true,
		"session register": true, "session list": true, "session prune": true, "session move": true, "session receive": true, "session receive-park": true, "session park": true, "session resume": true,
		"brief check": true, "brief checks": true, "brief show": true, "brief stats": true, "brief label": true,
		"agent dispatch": true, "agent run": true, "agent status": true, "agent await": true, "agent list": true, "agent logs": true, "agent stop": true,
		"session send": true, "session recall": true, "session receive-message": true,
		"task offload": true, "task park": true, "task pickup": true, "task check": true,
		"branch list": true, "branch count": true, "branch quarantine": true, "branch saved": true,
		"worktree log init": true, "worktree log steer": true, "worktree log show": true,
		"worktree log checkpoint": true, "worktree log refresh": true, "worktree log integrate": true,
		"worktree log handoff": true, "worktree log recover": true, "worktree log finalize": true,
		"worktree log sync": true, "worktree log archive": true,
		"worktree summary": true,
	},
	"filter": {
		"sync": true, "run": true,
		"deps graph": true, "deps set": true, "deps bump": true, "deps publish npm": true, "deps drift": true,
		"ci audit":      true,
		"hooks install": true, "hooks check": true, "hooks repair": true,
		"hooks lifecycle backfill": true,
		"coverage":                 true, "verify": true, "check": true, "status": true,
		"fleet": true, "fleet overview": true, "fleet stats": true, "fleet status": true, "fleet merge-policy": true, "fleet default-branch": true, "remote publish": true,
		"worktree active": true, "worktree list": true, "worktree retire": true, "clean": true, "worktree relocate": true, "worktree rename": true,
		"worktree summary": true, "worktree abort": true, "worktree marker": true, "worktree rescue": true, "worktree adopt": true,
		"branch list": true, "branch count": true, "branch quarantine": true,
		"archive clean": true,
	},
	"org": {"clean": true, "sync": true, "run": true, "deps graph": true, "deps set": true, "deps bump": true, "deps publish npm": true, "deps drift": true, "fleet prs": true, "fleet merge-policy": true, "fleet default-branch": true},
	// --quiet is consumed by the lifecycle verbs whose progress lines made a
	// caller pipe their output through tail, which hid a refusal's exit status.
	// wb run and worktree guard keep their own local --quiet.
	"quiet": {
		"create": true, "worktree create": true, "land": true, "worktree land": true,
		"worktree merge": true, "worktree merge prepare": true, "worktree merge land": true, "worktree merge resume": true, "worktree merge revert": true,
		"pr create": true, "pr land": true, "worktree retire": true,
		"git commit": true, "git push": true,
	},
	// This is a root rendering/input-safety guarantee. Commands without a TUI
	// still consume it by inheriting the non-blocking contract; rejecting it
	// would make scripts need command-specific conditionals for no benefit.
	"non-interactive": {"*": true},
}

func rejectIgnoredPersistentFlags(cmd *cobra.Command, args []string) error {
	commandID := persistentCommandID(cmd)
	for flag, supported := range persistentFlagSupport {
		// Inspect only the root flag. A command-local flag may intentionally
		// shadow a persistent name (sync --org restricts owners); treating that
		// local flag as the root contract previously rejected valid invocations.
		candidate := cmd.Root().PersistentFlags().Lookup(flag)
		if candidate == nil || !candidate.Changed {
			continue
		}
		if !supported[commandID] && !supported["*"] {
			return fmt.Errorf("--%s is not supported by %s; see docs/cli-flag-matrix.md", flag, commandID)
		}
		if flag == "filter" && commandID == "worktree adopt" {
			allExternal := cmd.Flags().Lookup("all-external")
			if allExternal == nil || allExternal.Value.String() != "true" {
				return fmt.Errorf("--filter requires --all-external for worktree adopt; see docs/cli-flag-matrix.md")
			}
		}
		// Some leaves have both direct and fleet modes. A root selector cannot
		// truthfully affect a named path, so accept it only when the invocation
		// selected the fleet. Status is fleet-by-default when no path is given;
		// the other leaves use an explicit --fleet flag.
		if persistentFlagNeedsFleet(flag, commandID) && !persistentCommandSelectedFleet(cmd, commandID, args) {
			if commandID == "status" {
				return fmt.Errorf("--%s is not supported by status with repository-path; omit the path to select the --projects-root fleet", flag)
			}
			return fmt.Errorf("--%s requires --fleet for %s; see docs/cli-flag-matrix.md", flag, commandID)
		}
	}
	return nil
}

func persistentFlagNeedsFleet(flag, commandID string) bool {
	if flag == "org" && strings.HasPrefix(commandID, "deps ") {
		return true
	}
	switch flag {
	case "filter":
		switch commandID {
		case "ci audit", "hooks install", "hooks check", "hooks repair", "coverage", "verify", "check", "status",
			"fleet", "fleet overview", "fleet stats", "fleet status", "fleet merge-policy", "fleet default-branch":
			return true
		}
	case "projects-root":
		switch commandID {
		case "ci audit", "coverage", "verify", "check", "status",
			"fleet", "fleet overview", "fleet stats", "fleet status", "fleet merge-policy", "fleet default-branch":
			return true
		}
	}
	return false
}

func persistentCommandSelectedFleet(cmd *cobra.Command, commandID string, args []string) bool {
	switch commandID {
	case "status":
		return len(args) == 0
	case "fleet", "fleet overview", "fleet stats", "fleet status", "fleet merge-policy", "fleet default-branch":
		return true
	case "repo status":
		return false
	}
	fleet := cmd.Flags().Lookup("fleet")
	return fleet != nil && fleet.Value.String() == "true"
}

func persistentCommandID(cmd *cobra.Command) string {
	var parts []string
	for current := cmd; current != nil && current.Parent() != nil; current = current.Parent() {
		parts = append([]string{current.Name()}, parts...)
	}
	return strings.Join(parts, " ")
}

// main is deliberately only the process exit edge: every decision it used to
// make lives in dispatch, so the hidden protocol entry points and runtime
// executable handoff can be tested without invoking os.Exit.
func main() {
	os.Exit(dispatch(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// processHandlers are the pre-cobra entry points dispatch routes to. They are
// function values rather than direct calls because the secure Git helpers
// deliberately operate on inherited file descriptors 3..9: invoking one
// in-process against the test binary's own descriptors corrupts the Go
// runtime, so the routing can only be asserted by substituting the handler.
type processHandlers struct {
	privateLauncher func(args []string) int
	ownerCLI        func(args []string, deps agents.OwnerDeps) int
	agentRemote     func(inv *invocation, stdin io.Reader, stdout, stderr io.Writer) int
	// secureGitHelper resolves one hidden argv value to its helper. The second
	// result reports whether the argument named a helper at all; an unknown
	// value falls through to cobra, exactly as the previous if-chain did.
	secureGitHelper func(argument string, args []string) (code int, known bool)
	lookupEnv       func(string) (string, bool)
	executable      func() (string, error)
	setEnv          func(string, string) error
}

// secureGitHelperForArgument shares the worktrees protocol selector with every
// other process owner. Hooks keep their separate post-runtime-setup path.
func secureGitHelperForArgument(argument string) (func([]string) int, bool) {
	if helper, known := worktrees.SecureGitHelperForArgument(argument); known {
		return helper, true
	}
	if argument == hooks.SecureHooksGitHelperArgument {
		return hooks.RunSecureHooksGitHelper, true
	}
	return nil, false
}

func defaultProcessHandlers() processHandlers {
	return processHandlers{
		privateLauncher: sessionlaunch.RunPrivateLauncher,
		ownerCLI:        agents.OwnerCLI,
		agentRemote:     RunAgentRemote,
		secureGitHelper: func(argument string, args []string) (int, bool) {
			helper, known := secureGitHelperForArgument(argument)
			if !known {
				return 0, false
			}
			return helper(args), true
		},
		lookupEnv:  os.LookupEnv,
		executable: os.Executable,
		setEnv:     os.Setenv,
	}
}

func dispatch(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return dispatchWithHandlers(defaultProcessHandlers(), args, stdin, stdout, stderr)
}

// dispatchWithHandlers resolves everything that must be decided before cobra
// parses anything. The hidden protocol arguments are matched as an exact argv
// value, so a remote caller can never reach a flag parser and have its request
// reinterpreted as shell text, and the runtime-executable handoff must happen
// before any child Git hook is spawned. It returns the documented exit code
// rather than exiting, which is what keeps this routing testable in-process.
func dispatchWithHandlers(handlers processHandlers, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// A fresh invocation for the hidden pre-cobra protocol paths below: none of
	// them parse --projects-root, so this mirrors the zero-value the retired
	// package-level global always held at this point too.
	inv := &invocation{}
	// Both the first token and the argument tail are derived once, from a
	// length-checked slice: `wb` with no arguments at all is a valid invocation
	// that must reach cobra, not a slice-bounds panic.
	var first string
	var rest []string
	if len(args) > 0 {
		first = args[0]
		rest = args[1:]
	}
	switch first {
	case sessionlaunch.PrivateLauncherArgument:
		return handlers.privateLauncher(rest)
	case agents.OwnerArgument:
		return handlers.ownerCLI(rest, agents.ProductionOwnerDeps())
	case agents.RemoteArgument:
		// The private remote entry point is a validated protocol value on stdin,
		// not a command line: it is handled here so a remote caller can never
		// reach a flag parser, and so its request cannot be reinterpreted as
		// shell text.
		return handlers.agentRemote(inv, stdin, stdout, stderr)
	}
	// The former worktrees package init handled these child modes before any
	// CLI setup. Keep that ordering; hooks still run after runtime setup below.
	if _, known := worktrees.SecureGitHelperForArgument(first); known {
		code, _ := handlers.secureGitHelper(first, rest)
		return code
	}
	installSessionResolver(inv)
	if err := propagateRuntimeWBExecutable(handlers.lookupEnv, handlers.executable, handlers.setEnv); err != nil {
		_, _ = fmt.Fprintln(stderr, "wb: establish runtime executable for child Git hooks:", err)
		return exitFindings
	}
	if code, known := handlers.secureGitHelper(first, rest); known {
		return code
	}
	return run(args, stdout, stderr)
}

// propagateRuntimeWBExecutable gives Git hooks started by this WB process a
// transient, invocation-scoped route back to the same executable. Managed hook
// files deliberately contain no installer path: a caller-provided override is
// preserved, while a normal CLI invocation supplies its current executable to
// child Git processes through the inherited environment.
func propagateRuntimeWBExecutable(
	lookupEnv func(string) (string, bool),
	executable func() (string, error),
	setEnv func(string, string) error,
) error {
	if _, configured := lookupEnv("WB_EXECUTABLE"); configured {
		return nil
	}
	path, err := executable()
	if err != nil {
		return fmt.Errorf("locate current executable: %w", err)
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("current executable path is not absolute: %q", path)
	}
	if err := setEnv("WB_EXECUTABLE", filepath.Clean(path)); err != nil {
		return fmt.Errorf("export WB_EXECUTABLE: %w", err)
	}
	return nil
}

// run executes the CLI and maps the outcome onto a documented exit code. It is
// separate from main so tests can drive the whole command surface without
// spawning a process or terminating the test binary.
func run(args []string, stdout, stderr io.Writer) int {
	return runWithStdin(args, nil, stdout, stderr)
}

// runWithStdin behaves exactly like run but additionally wires stdin, so a
// test can drive a command that reads from it (worktree create
// --original-prompt-file -) without touching the real process's standard
// input. A nil stdin falls back to the real os.Stdin, matching run's
// production behavior exactly.
func runWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Handled before Execute so `wb --version` answers even when a later flag
	// is invalid, and so it never depends on subcommand wiring.
	if hasVersionFlag(args) {
		return printBareVersion(stdout)
	}

	inv := &invocation{}
	// Keep the in-process test/embedding runner on the same admission and
	// attribution path as the production main entrypoint. The resolver is
	// read-only until a command explicitly mutates state.
	installSessionResolver(inv)
	root := newRootCmdFor(inv)
	root.SetArgs(commandArguments(args))
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if terminalPresentationDisabled(args) {
		root.SetOut(ansiStrippingWriter{Writer: stdout})
	}

	prepareHelpPresentation(root, args)
	// Cobra adds its completion group during execution; it is needed here.
	root.InitDefaultCompletionCmd(args...)
	target, _, _ := root.Find(args)
	inv.rejectUnknownSubcommand(target)
	err := executeWithFang(root)
	// Always on stderr, and always after the command's own output, so a
	// --format json or yaml document on stdout stays machine-parseable.
	reportUndeclaredOwners(stderr)
	if err == nil {
		return exitOK
	}
	_, _ = fmt.Fprintln(stderr, "error:", err)
	code := exitCodeFor(err, inv.commandStarted)
	if code == exitUsage {
		_, _ = fmt.Fprintln(stderr, usageRecoveryHint(root, args))
		if onAgentHookPath(root, args) {
			return exitFindings
		}
	}
	return code
}

// commandArguments returns args as Cobra needs them: it reads os.Args when it
// is given nil, so a call without arguments passes an empty slice.
func commandArguments(args []string) []string {
	if args == nil {
		return []string{}
	}
	return args
}

// rejectUnknownSubcommand makes target accept nothing after its name when it
// is a command group without an action of its own. Cobra skips argument
// validation on such a group: it prints the help and succeeds, so
// `wb pr merge 5 && next-step` ran next-step. The group gets its handler only
// for this invocation, so command discovery and the generated capability
// manifests still see a group.
func (inv *invocation) rejectUnknownSubcommand(target *cobra.Command) {
	if target.Runnable() || !target.HasSubCommands() {
		return
	}
	inv.helpGroup = target
	target.Args = cobra.NoArgs
	target.RunE = func(cmd *cobra.Command, _ []string) error {
		return cmd.Help()
	}
}

// onAgentHookPath reports whether a rejected invocation was meant for
// `wb hooks agent` or a command below it. An agent harness reads exit 2 from a
// tool-call hook as "block this call", so the invocation exits 1 instead: a
// mistyped hook command must not stop every tool call on the machine.
//
// Whether a word after an unknown flag is that flag's value cannot be known.
// namesAgentHook reads it as a command, which finds the hook in
// `wb hooks --typo agent pre-tool-use`. Cobra reads it as the value, which
// finds it in `wb hooks --typo x agent pre-tool-use`. Either is enough.
func onAgentHookPath(root *cobra.Command, args []string) bool {
	if namesAgentHook(root, args) {
		return true
	}
	// Cobra would also take a -- after an unknown flag for its value.
	if end := slices.Index(args, "--"); end >= 0 {
		args = args[:end]
	}
	target, _, _ := root.Find(args)
	return strings.HasPrefix(persistentCommandID(target)+" ", "hooks agent ")
}

// namesAgentHook reports whether the first two words of args are hooks and
// agent. It skips flags and the values of the persistent flags that take one,
// and stops at --.
func namesAgentHook(root *cobra.Command, args []string) bool {
	var words []string
	for i := 0; i < len(args) && args[i] != "--" && len(words) < 2; i++ {
		if !strings.HasPrefix(args[i], "-") {
			words = append(words, args[i])
			continue
		}
		// --flag=value holds its value itself, and no flag has such a name.
		flag := root.PersistentFlags().Lookup(strings.TrimPrefix(args[i], "--"))
		if flag != nil && flag.NoOptDefVal == "" {
			i++
		}
	}
	return slices.Equal(words, []string{"hooks", "agent"})
}

type ansiStrippingWriter struct {
	io.Writer
}

func (writer ansiStrippingWriter) Write(data []byte) (int, error) {
	if _, err := io.WriteString(writer.Writer, ansi.Strip(string(data))); err != nil {
		return 0, err
	}
	return len(data), nil
}

func terminalPresentationDisabled(args []string) bool {
	if console.Disabled() {
		return true
	}
	for _, arg := range args {
		if arg == "--non-interactive" || arg == "--non-interactive=true" || arg == "--non-interactive=1" {
			return true
		}
	}
	return false
}

// executeWithFang runs root with Fang's help rendering, wrapped so every
// public command's help ends with its workflows, related commands and docs
// page. fang.Execute installs its renderer on the root itself, which would
// replace any wrapper set beforehand, so the renderer is captured once from a
// throwaway command and the root is executed directly with the same settings
// WB passed to Fang (no version, no manpage, errors left to the caller).
func executeWithFang(root *cobra.Command) error {
	installHelpRenderer(root)
	return root.ExecuteContext(context.Background())
}

// installHelpRenderer gives root Fang's silenced error handling and a help
// renderer that appends the WORKFLOWS, SEE ALSO and DOCS sections. Nothing
// about help is resolved here: Fang is captured, and the terminal consulted,
// only when help actually renders, so an ordinary command never touches the
// terminal.
func installHelpRenderer(root *cobra.Command) {
	root.SilenceUsage = true
	root.SilenceErrors = true
	root.SetHelpFunc(renderHelp)
}

// helpRender serialises help rendering, and guards fangScheme: Fang's colour
// scheme function records the scheme each render resolves there.
var (
	helpRender sync.Mutex
	fangScheme *fang.ColorScheme
)

// renderHelp renders Fang's help for command, then the sections. The sections
// take their colour profile from the signal Fang's writer uses and their
// colours from the scheme Fang just resolved, so Fang's own light/dark query
// (made only when stdout is a terminal) is the only one, and plain help
// resolves no colours at all.
//
// Fang pads every line to a fixed width. Plain help, which is what a pipe
// gets, is written without those trailing spaces; styled help keeps them,
// because they carry the background of its blocks.
func renderHelp(command *cobra.Command, args []string) {
	helpRender.Lock()
	defer helpRender.Unlock()
	out := command.OutOrStdout()
	if _, stripped := out.(ansiStrippingWriter); !stripped && cmdcatalog.Styled(fangHelpProfile(out)) {
		renderHelpPage(command, args)
		return
	}
	root := command.Root()
	var page bytes.Buffer
	root.SetOut(&page)
	renderHelpPage(command, args)
	root.SetOut(out)
	_, _ = io.WriteString(out, withoutTrailingSpaces(ansi.Strip(page.String())))
}

func renderHelpPage(command *cobra.Command, args []string) {
	fangScheme = nil
	theme := cmdcatalog.HelpTheme{
		Profile: fangHelpProfile,
		// Fang resolves a scheme on every render, before the sections.
		Styles: func() cmdcatalog.HelpStyles { return fangHelpStyles(*fangScheme) },
	}
	cmdcatalog.WithDocsFooter(fangHelpRenderer(), commandWorkflows, theme)(command, args)
}

func withoutTrailingSpaces(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	return strings.Join(lines, "\n")
}

// recordFangScheme is the colour scheme function given to Fang: Fang's
// default scheme, recorded for the sections. Fang passes it its own
// light/dark answer.
func recordFangScheme(lightDark lipgloss.LightDarkFunc) fang.ColorScheme {
	scheme := fang.DefaultColorScheme(lightDark)
	fangScheme = &scheme
	return scheme
}

// fangHelpRenderer is Fang's help renderer, captured the first time help
// renders. fang.Execute installs its renderer on the root itself, which would
// replace a wrapper, so it is taken from a throwaway command executed with
// the settings WB used (no version, no manpage, errors left to the caller).
// It renders whichever command it is given and holds nothing of the probe.
var fangHelpRenderer = sync.OnceValue(func() func(*cobra.Command, []string) {
	probe := &cobra.Command{Use: "wb", Run: func(*cobra.Command, []string) {}}
	probe.SetArgs([]string{})
	probe.SetOut(io.Discard)
	probe.SetErr(io.Discard)
	_ = fang.Execute(context.Background(), probe, fang.WithoutVersion(), fang.WithoutManpage(), fang.WithoutCompletions(),
		fang.WithColorSchemeFunc(recordFangScheme),
		fang.WithErrorHandler(discardFangError))
	return probe.HelpFunc()
})

// discardFangError is the throwaway probe's error handler. The probe runs
// only to capture Fang's help renderer, so it has nothing to report; WB's own
// fang.Execute keeps reporting real command errors, once.
func discardFangError(io.Writer, fang.Styles, error) {}

// exitCodeFor maps the outcome of cobra's Execute onto a documented exit code.
// A command that ran and found problems reports its own code; anything rejected
// before work started — a bad flag, a bad argument, an unknown command, a value
// the command itself rejects with a shared.UsageError — is a usage error, which
// an agent must be able to tell apart from a real finding so it retries with a
// corrected invocation rather than reporting a failure.
func exitCodeFor(err error, started bool) int {
	if err == nil {
		return exitOK
	}
	var coded *exitError
	if errors.As(err, &coded) {
		return coded.code
	}
	var usage *shared.UsageError
	if !started || errors.As(err, &usage) {
		return exitUsage
	}
	return exitFindings
}

// hasVersionFlag reports whether the root-level version flag was requested. It
// stops at the first non-flag token so a subcommand's own -v is never taken as
// a request for the wb version.
func hasVersionFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "--version" || arg == "-v" {
			return true
		}
		if len(arg) == 0 || arg[0] != '-' {
			return false
		}
	}
	return false
}

// reportUndeclaredOwners tells an agent how to identify itself, once per
// worktree this invocation wrote to without a declared owner. It is the only
// way WB can learn who is working where: WB is short-lived, so its own process
// id is dead moments after it writes, and only the driving session knows its
// identity.
func reportUndeclaredOwners(stderr io.Writer) {
	for _, worktree := range worktrees.TakeOwnerWarnings() {
		_, _ = fmt.Fprintln(stderr, worktrees.UndeclaredOwnerWarning(worktree))
	}
}
