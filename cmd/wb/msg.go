package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sneat-dev/wb/internal/cli/cmdmsg"
	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/messageboardclient"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktreerun"
	"github.com/spf13/cobra"
)

const messageboardPilotKeyEnv = "WB_MESSAGEBOARD_PILOT_KEY"

func newMsgCmd(inv *invocation) *cobra.Command {
	return newMsgCmdWithService(inv, worktreerun.NewCollaborationService)
}

func newMsgCmdWithService(inv *invocation, newService func(string) (worktreecollab.Service, error)) *cobra.Command {
	return cmdmsg.NewWithShared(func(ctx context.Context, request cmdmsg.Request) (cmdmsg.Result, error) {
		service, err := newService(inv.projectsRoot)
		if err != nil {
			return cmdmsg.Result{}, err
		}
		useBoard := service.Store.PilotFence != nil
		if service.Store.AllowLegacy && request.Worktree != "" {
			selected, closeSelection, err := selectMessageCheckout(ctx, &service, request.Worktree)
			if err != nil {
				return cmdmsg.Result{}, err
			}
			defer closeSelection()
			useBoard = selected
		}
		if !useBoard {
			run := cmdmsg.Local(func() (cmdmsg.LocalOperations, error) {
				return service, nil
			})
			return run(ctx, request)
		}
		if request.Verb == "remove" {
			if err := service.RemovePilotPeer(ctx, request.Worktree, request.Recipient); err != nil {
				return cmdmsg.Result{}, err
			}
			return cmdmsg.Result{Text: "removed " + request.Recipient + "\n",
				JSON: map[string]string{"status": "removed", "session": request.Recipient}}, nil
		}
		root := filepath.Dir(service.Store.Home)
		open := messageboard.Open
		var key []byte
		if service.Store.AllowLegacy {
			open = messageboard.OpenLocal
			key, err = messageboard.LocalKey(root, false)
			if err != nil {
				return cmdmsg.Result{}, err
			}
		} else {
			key, err = hex.DecodeString(os.Getenv(messageboardPilotKeyEnv))
			if err != nil || len(key) != 32 {
				return cmdmsg.Result{}, fmt.Errorf("isolated MessageBoard requires a private 32-byte key in %s (hex)", messageboardPilotKeyEnv)
			}
		}
		actor, err := service.Ports.Caller()
		if err != nil {
			return cmdmsg.Result{}, err
		}
		authority := worktreerun.PilotAuthority{Service: service, Actor: actor}
		board, err := open(ctx, root, authority, key)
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
