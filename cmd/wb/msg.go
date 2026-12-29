package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/sneat-dev/wb/internal/cli/cmdmsg"
	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/messageboardclient"
	"github.com/sneat-dev/wb/internal/worktreerun"
	"github.com/spf13/cobra"
)

const messageboardPilotKeyEnv = "WB_MESSAGEBOARD_PILOT_KEY"

func newMsgCmd(inv *invocation) *cobra.Command {
	return cmdmsg.NewWithShared(func(ctx context.Context, request cmdmsg.Request) (cmdmsg.Result, error) {
		root, err := worktreerun.PilotRoot(inv.projectsRoot, os.Getenv(worktreerun.PilotRootEnv))
		if err != nil {
			return cmdmsg.Result{}, err
		}
		if root == "" {
			run := cmdmsg.Local(func() (cmdmsg.LocalOperations, error) {
				return worktreerun.NewCollaborationService(inv.projectsRoot)
			})
			return run(ctx, request)
		}
		if request.Verb == "remove" {
			service, err := worktreerun.NewCollaborationService(inv.projectsRoot)
			if err != nil {
				return cmdmsg.Result{}, err
			}
			if err := service.RemovePilotPeer(ctx, request.Worktree, request.Recipient); err != nil {
				return cmdmsg.Result{}, err
			}
			return cmdmsg.Result{Text: "removed " + request.Recipient + "\n",
				JSON: map[string]string{"status": "removed", "session": request.Recipient}}, nil
		}
		key, err := hex.DecodeString(os.Getenv(messageboardPilotKeyEnv))
		if err != nil || len(key) != 32 {
			return cmdmsg.Result{}, fmt.Errorf("isolated MessageBoard requires a private 32-byte key in %s (hex)", messageboardPilotKeyEnv)
		}
		service, err := worktreerun.NewCollaborationService(inv.projectsRoot)
		if err != nil {
			return cmdmsg.Result{}, err
		}
		actor, err := service.Ports.Caller()
		if err != nil {
			return cmdmsg.Result{}, err
		}
		authority := worktreerun.PilotAuthority{Service: service, Actor: actor}
		board, err := messageboard.Open(ctx, root, authority, key)
		if err != nil {
			return cmdmsg.Result{}, err
		}
		defer func() { _ = board.Close() }()
		return cmdmsg.Pilot(board, actor)(ctx, request)
	}, func(board string) (cmdmsg.Execute, error) {
		config, err := worktreerun.SharedPilot(inv.projectsRoot, os.Getenv(worktreerun.SharedPilotEnv), board)
		if err != nil {
			return nil, err
		}
		client, err := messageboardclient.New(messageboardclient.Config{BaseURL: config.BaseURL, SpaceID: config.SpaceID,
			SessionID: config.SessionID, Token: config.Token})
		if err != nil {
			return nil, err
		}
		return cmdmsg.Shared(client), nil
	})
}
