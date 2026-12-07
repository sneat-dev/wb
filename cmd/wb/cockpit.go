package main

import (
	"context"
	"crypto/rand"
	"net/http"
	"os"
	"time"

	"github.com/sneat-dev/wb/internal/buildinfo"
	"github.com/sneat-dev/wb/internal/cli/cmdcockpit"
	"github.com/sneat-dev/wb/internal/cockpit"
	"github.com/sneat-dev/wb/internal/cockpitaction"
	"github.com/sneat-dev/wb/internal/cockpitcloud"
	"github.com/sneat-dev/wb/internal/cockpitrun"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/daemonruntime"
	"github.com/sneat-dev/wb/internal/nodeidentity"
	"github.com/sneat-dev/wb/internal/remoterun"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/spf13/cobra"
)

func newCockpitCmd(inv *invocation) *cobra.Command {
	command := cmdcockpit.New(newCLIRuntime(inv), newCockpitDependencies())
	command.AddCommand(newCockpitApplyActionCmd(os.Executable))
	return command
}

func newCockpitApplyActionCmd(currentExecutable func() (string, error)) *cobra.Command {
	return &cobra.Command{
		Use:    "apply-action <public-key> <signed-action>",
		Hidden: true,
		Args:   cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			executable, err := currentExecutable()
			if err != nil {
				return err
			}
			return cockpitaction.ApplySigned(c.Context(), args[0], args[1], executable, c.OutOrStdout(), c.ErrOrStderr())
		},
	}
}

// cockpitMachineName names this machine as the daemon's fleet document does:
// remote.machine, else cockpit.cloud.machine, else the hostname, else "local".
func cockpitMachineName(configPath string, hostname func() (string, error)) string {
	if config, err := remotestate.LoadConfig(configPath); err == nil && config.Machine != "" {
		return config.Machine
	}
	if config, err := wbconfig.LoadCockpitCloud(configPath); err == nil && config.Machine != "" {
		return config.Machine
	}
	if host, err := hostname(); err == nil && host != "" {
		return host
	}
	return "local"
}

func defaultCockpitCloudDependencies() cockpitcloud.Dependencies {
	return cockpitcloud.DefaultPlatform(cockpitcloud.Dependencies{
		ConfigPath:  wbconfig.DefaultPath,
		NewClient:   cockpitcloud.NewClient,
		MachineName: func(configPath string) string { return cockpitMachineName(configPath, os.Hostname) },
		MachineID:   func(projectsRoot string) (string, error) { return nodeidentity.Load(projectsRoot, rand.Reader) },
		OpenBrowser: openBrowser,
		Restart:     remoterun.RestartDaemonAfterEnroll,
		Sleep:       cockpitcloud.Sleep,
		Now:         time.Now,
		Random:      rand.Reader,
		Export:      cockpitcloud.ExportFromDaemon,
		WBVersion:   buildinfo.Version(),
	})
}

func newCockpitDependencies() cmdcockpit.Dependencies {
	cloud := cockpitcloud.New(defaultCockpitCloudDependencies(), newCLIErrorRuntime().ExitError)
	return cmdcockpit.Dependencies{
		Local: func(ctx context.Context, request cockpitrun.LocalRequest) (cockpitrun.LocalSession, error) {
			return cockpitrun.NewLocalService(daemonruntime.DefaultDependencies(usageError), requestCockpitLogin).Local(ctx, request)
		},
		HostedURL: func() (string, error) {
			return loadHostedCockpitURL(wbconfig.DefaultPath())
		},
		Export: func(ctx context.Context, request cockpitrun.ExportRequest) cockpitrun.ExportResult {
			return cockpitrun.Export(ctx, cockpitrun.DefaultExportDependencies(), request)
		},
		Cloud: cmdcockpit.CloudOperations{
			Connect: cloud.Connect, Disconnect: cloud.Disconnect, Status: cloud.Status, Push: cloud.Push,
			ExportTaskKey: cloud.ExportTaskKey, Now: time.Now,
		},
		Open: openBrowser, IsTerminal: console.IsTerminal,
	}
}
func requestCockpitLogin(ctx context.Context, client *http.Client) (cockpit.LoginCode, string, error) {
	var issued struct {
		Code string `json:"code"`
		Key  string `json:"key"`
		Path string `json:"path"`
	}
	err := (&peerAdminClient{httpClient: client}).call(ctx, cockpit.LoginCodeRPCPath, struct{}{}, &issued)
	return cockpit.LoginCode{Code: issued.Code, Key: issued.Key}, issued.Path, err
}

func loadHostedCockpitURL(path string) (string, error) {
	config, err := wbconfig.LoadCockpit(path)
	return config.HostedURL, err
}
