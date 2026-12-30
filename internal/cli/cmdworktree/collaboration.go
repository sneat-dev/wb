package cmdworktree

import (
	"context"
	"fmt"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/spf13/cobra"
)

// CollaborationOperations is the custody authority used by commands.
// The existing worktreecollab.Service implements these operations.
type CollaborationOperations interface {
	Join(context.Context, string) (worktreecollab.State, error)
	Leave(context.Context, string) (worktreecollab.State, error)
	Take(context.Context, string, string, bool, string) (worktreecollab.State, error)
	Transfer(context.Context, string, string) (worktreecollab.State, error)
}

// CollaborationCommands constructs worktree collaboration verbs with lazy flags.
func CollaborationCommands(runtime shared.Runtime, factory func(string) (CollaborationOperations, error)) []*cobra.Command {
	current := func() (CollaborationOperations, error) { return factory(runtime.Flags().ProjectsRoot) }
	commands := []*cobra.Command{newJoin(current), newLeave(current), newTakeOwnership(current), newTransferOwnership(current)}
	for _, command := range commands {
		command.GroupID = "recover"
	}
	return commands
}
func newJoin(factory func() (CollaborationOperations, error)) *cobra.Command {
	return &cobra.Command{Use: "join <id-or-path>", Short: "Join an explicitly owned worktree as a participant", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := factory()
			if err != nil {
				return err
			}
			state, err := service.Join(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "joined %s (owner %s)\n", state.Checkout.ID, state.Owner)
			return err
		}}
}

func newLeave(factory func() (CollaborationOperations, error)) *cobra.Command {
	return &cobra.Command{Use: "leave <id-or-path>", Short: "Leave a shared worktree after transferring ownership", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := factory()
			if err != nil {
				return err
			}
			state, err := service.Leave(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "left %s\n", state.Checkout.ID)
			return err
		}}
}

func newTakeOwnership(factory func() (CollaborationOperations, error)) *cobra.Command {
	var expected, reason string
	var force bool
	command := &cobra.Command{Use: "take-ownership <id-or-path>", Short: "Take one worktree's ownership with an exact expected owner", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("expected-owner") {
				return fmt.Errorf("--expected-owner is required; inspect the current owner first")
			}
			service, err := factory()
			if err != nil {
				return err
			}
			state, err := service.Take(cmd.Context(), args[0], expected, force, reason)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "owner %s (epoch %d)\n", state.Owner, state.OwnerEpoch)
			return err
		}}
	command.Flags().StringVar(&expected, "expected-owner", "", "exact owner ID observed through worktree info, or none")
	command.Flags().BoolVar(&force, "force", false, "take over a live or unresolved owner after exact comparison")
	command.Flags().StringVar(&reason, "reason", "", "audited reason required with --force")
	return command
}

func newTransferOwnership(factory func() (CollaborationOperations, error)) *cobra.Command {
	var successor string
	command := &cobra.Command{Use: "transfer-ownership <id-or-path>", Short: "Appoint a live joined successor as current owner", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if successor == "" {
				return fmt.Errorf("--to-session is required")
			}
			service, err := factory()
			if err != nil {
				return err
			}
			state, err := service.Transfer(cmd.Context(), args[0], successor)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "owner %s (epoch %d)\n", state.Owner, state.OwnerEpoch)
			return err
		}}
	command.Flags().StringVar(&successor, "to-session", "", "live joined successor WB session ID")
	return command
}
