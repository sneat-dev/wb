package cmdcockpit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sneat-dev/wb/api/cockpit"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/cockpitcloud"
	"github.com/spf13/cobra"
)

// CloudOperations are the Cockpit Cloud operations the command family calls.
type CloudOperations struct {
	Connect       func(context.Context, cockpitcloud.ConnectRequest) (cockpitcloud.ConnectResult, error)
	Disconnect    func(ctx context.Context, projectsRoot string, noRestart bool) (cockpitcloud.DisconnectResult, error)
	Status        func(context.Context) (cockpitcloud.StatusResult, error)
	Push          func(ctx context.Context, projectsRoot string) (cockpitcloud.PushResult, error)
	ExportTaskKey func(out io.Writer, stdoutIsTerminal bool) error
	Now           func() time.Time
}

func newConnect(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var cockpitURL, machine, detail, space string
	var noBrowser, noRestart, taskKeyStdin, jsonOut bool
	command := &cobra.Command{
		Use:   "connect",
		Short: "Connect this machine to Cockpit with a browser-approved code",
		Long: `Prints a short code and opens Cockpit in the browser. After you approve the
machine there (personal only, or personal plus a team space), the credential is
verified, stored in a private file, the cockpit.cloud section of wb.yaml is
updated without touching other settings, and a running daemon is restarted.

On a machine that is already connected, --detail alone changes what the
machine sends without connecting again:

  wb cockpit connect
  wb cockpit connect --detail full
  wb cockpit task-key export | ssh build-host wb cockpit connect --task-key-stdin`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Cloud.Connect(command.Context(), cockpitcloud.ConnectRequest{
				ProjectsRoot: runtime.Flags().ProjectsRoot, CockpitURL: cockpitURL, Machine: machine,
				Detail: cockpit.Level(strings.TrimSpace(detail)), DetailChanged: command.Flags().Changed("detail"),
				SpaceHint: space, NoBrowser: noBrowser, CanOpen: deps.IsTerminal(command.ErrOrStderr()),
				NoRestart: noRestart, TaskKeyStdin: taskKeyStdin, Input: command.InOrStdin(), Notice: command.ErrOrStderr(),
			})
			if err != nil {
				return err
			}
			return writeConnect(command.OutOrStdout(), result, jsonOut)
		},
	}
	command.Flags().StringVar(&cockpitURL, "url", "", "Cockpit API origin (default: cockpit.cloud.url, else https://api.sneat.cloud)")
	command.Flags().StringVar(&machine, "machine", "", "name for this machine (default: remote.machine, else cockpit.cloud.machine, else the hostname)")
	command.Flags().StringVar(&detail, "detail", string(cockpit.LevelRepositories), "what this machine sends: repositories or full")
	command.Flags().StringVar(&space, "space", "", "preselect a team or company space on the approval page")
	command.Flags().BoolVar(&noBrowser, "no-browser", false, "print the address instead of opening a browser")
	command.Flags().BoolVar(&noRestart, "no-restart", false, "do not restart a running daemon")
	command.Flags().BoolVar(&taskKeyStdin, "task-key-stdin", false, "adopt the task key piped in from your other machine")
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

func newStatus(runtime shared.Runtime, operations CloudOperations) *cobra.Command {
	var jsonOut bool
	command := &cobra.Command{
		Use:   "status",
		Short: "Show this machine's Cockpit Cloud connection",
		Long: `Reads the cockpit.cloud section of wb.yaml and Cockpit's record of this
machine: its spaces and shares, and when Cockpit last accepted a snapshot and
a heartbeat. Exits 1 when the machine is not connected or Cockpit reports an
error.`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := operations.Status(command.Context())
			if err != nil {
				return err
			}
			if err := writeStatus(command.OutOrStdout(), result, jsonOut, operations.Now()); err != nil {
				return err
			}
			if !result.Connected {
				return runtime.ExitError(shared.ExitFindings, "this machine is not connected to Cockpit")
			}
			if result.Problem != "" {
				return runtime.ExitError(shared.ExitFindings, result.Problem)
			}
			if result.CockpitError != "" {
				return runtime.ExitError(shared.ExitFindings, "Cockpit answered "+string(result.CockpitError))
			}
			return nil
		},
	}
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

func newPush(runtime shared.Runtime, operations CloudOperations) *cobra.Command {
	var jsonOut bool
	command := &cobra.Command{
		Use:   "push",
		Short: "Publish this machine's state to Cockpit now",
		Long: `Reads this machine's state from the running WB daemon, reduces it to the
machine's detail level exactly as the daemon's own publisher does, publishes it
to Cockpit and sends a heartbeat. The daemon publishes on its own after every
change; push is for not waiting. Exits 1 when the machine is not connected,
the daemon is not running, or Cockpit refuses the snapshot.`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := operations.Push(command.Context(), runtime.Flags().ProjectsRoot)
			if err != nil {
				return err
			}
			return writePush(command.OutOrStdout(), result, jsonOut)
		},
	}
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

func writePush(out io.Writer, result cockpitcloud.PushResult, jsonOut bool) error {
	if jsonOut {
		return json.NewEncoder(out).Encode(result)
	}
	text := fmt.Sprintf("Published to %s\n  detail      %s\n  snapshot    %s\n  heartbeat   %s\n",
		result.CockpitURL, result.Detail, result.Hash, map[bool]string{true: "sent", false: "failed (the daemon will retry)"}[result.Heartbeat])
	for _, warning := range result.Warnings {
		text += "  warning     " + warning + "\n"
	}
	_, err := io.WriteString(out, text)
	return err
}

func newDisconnect(runtime shared.Runtime, operations CloudOperations) *cobra.Command {
	var noRestart, jsonOut bool
	command := &cobra.Command{
		Use:   "disconnect",
		Short: "Revoke this machine's Cockpit credential and remove it",
		Long: `Revokes the credential at Cockpit, removes the credential file and the
cockpit.cloud fields of wb.yaml that connect wrote, and restarts a running
daemon. When Cockpit cannot be reached the local credential is removed anyway,
the result says revoked: false, and the command exits 1: remove the machine in
Cockpit too.`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := operations.Disconnect(command.Context(), runtime.Flags().ProjectsRoot, noRestart)
			if err != nil {
				return err
			}
			if err := writeDisconnect(command.OutOrStdout(), result, jsonOut); err != nil {
				return err
			}
			if !result.Revoked {
				return runtime.ExitError(shared.ExitFindings, "Cockpit could not be reached: remove this machine in Cockpit as well")
			}
			return nil
		},
	}
	command.Flags().BoolVar(&noRestart, "no-restart", false, "do not restart a running daemon")
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

func newTaskKey(deps Dependencies) *cobra.Command {
	group := &cobra.Command{Use: "task-key", Short: "Manage the task key your machines share"}
	group.AddCommand(&cobra.Command{
		Use:   "export",
		Short: "Write your task key to a pipe for your next machine",
		Long: `Writes this machine's Cockpit task key to stdout so your next machine can adopt
it, and refuses when stdout is a terminal. Machines that share a task key let
Cockpit recognise the same task on both without learning its name:

  wb cockpit task-key export | ssh build-host wb cockpit connect --task-key-stdin`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return deps.Cloud.ExportTaskKey(command.OutOrStdout(), deps.IsTerminal(command.OutOrStdout()))
		},
	})
	return group
}

func writeConnect(out io.Writer, result cockpitcloud.ConnectResult, jsonOut bool) error {
	if jsonOut {
		return json.NewEncoder(out).Encode(result)
	}
	if result.DetailOnly {
		_, err := fmt.Fprintf(out, "Cockpit detail is now %s\n  config   %s\n  daemon   %s\n", result.Detail, result.ConfigPath, restarted(result.DaemonRestarted))
		return err
	}
	spaces := result.PersonalSpaceID + " (personal)"
	for _, share := range result.Shares {
		spaces += fmt.Sprintf(", %s (%s, %s)", share.SpaceID, share.Level, share.State)
	}
	_, err := fmt.Fprintf(out, "Connected %s to %s\n  spaces      %s\n  detail      %s\n  credential  %s\n  task key    %s%s\n  config      %s\n  daemon      %s\n",
		result.Machine, result.CockpitURL, spaces, result.Detail, result.CredentialFile, result.TaskKeyID,
		map[bool]string{true: " (new)", false: ""}[result.TaskKeyCreated], result.ConfigPath, restarted(result.DaemonRestarted))
	return err
}

func restarted(yes bool) string {
	if yes {
		return "restarted if running"
	}
	return "restart skipped: run wb daemon restart for a running daemon to pick it up"
}

func age(at *time.Time, now time.Time) string {
	if at == nil {
		return "never"
	}
	return now.Sub(*at).Round(time.Second).String() + " ago"
}

func writeStatus(out io.Writer, result cockpitcloud.StatusResult, jsonOut bool, now time.Time) error {
	if jsonOut {
		return json.NewEncoder(out).Encode(result)
	}
	if !result.Connected {
		_, err := fmt.Fprintf(out, "Not connected to Cockpit. Run: %s\n", result.Fix)
		return err
	}
	machine := result.MachineID
	if result.Machine != "" {
		if machine != "" {
			machine = result.Machine + " (" + machine + ")"
		} else {
			machine = result.Machine
		}
	}
	text := fmt.Sprintf("Connected to %s\n  machine     %s\n  detail      %s\n  space       %s (personal)\n",
		result.CockpitURL, machine, result.Detail, result.PersonalSpaceID)
	for _, share := range result.Shares {
		text += fmt.Sprintf("  shared      %s (%s, %s)\n", share.SpaceID, share.Level, share.State)
	}
	if result.Paused {
		text += "  publishing  paused (cockpit.cloud.enabled: false)\n"
	}
	if result.Problem != "" {
		text += fmt.Sprintf("  problem     %s\n  fix         %s\n", result.Problem, result.Fix)
	} else if result.CockpitError != "" {
		text += fmt.Sprintf("  cockpit_error  %s\n", result.CockpitError)
		if result.Fix != "" {
			text += fmt.Sprintf("  fix         %s\n", result.Fix)
		}
	} else {
		text += fmt.Sprintf("  published   %s\n  heartbeat   %s\n", age(result.LastSnapshotAt, now), age(result.LastHeartbeatAt, now))
	}
	_, err := io.WriteString(out, text)
	return err
}

func writeDisconnect(out io.Writer, result cockpitcloud.DisconnectResult, jsonOut bool) error {
	if jsonOut {
		return json.NewEncoder(out).Encode(result)
	}
	_, err := fmt.Fprintf(out, "Disconnected from Cockpit\n  revoked     %t\n  credential  %s (removed)\n  config      %s\n  daemon      %s\n",
		result.Revoked, result.CredentialFile, result.ConfigPath, restarted(result.DaemonRestarted))
	return err
}
