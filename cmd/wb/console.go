package main

import (
	"crypto/rand"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/buildinfo"
	"github.com/sneat-dev/wb/internal/cli/cmdconsole"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/consolerun"
	"github.com/sneat-dev/wb/internal/nodeidentity"
	"github.com/sneat-dev/wb/internal/remoterun"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// consoleMachineName names this machine as the daemon's fleet document does:
// remote.machine, else console.machine, else the hostname, else "local".
func consoleMachineName(configPath string, hostname func() (string, error)) string {
	if config, err := remotestate.LoadConfig(configPath); err == nil && config.Machine != "" {
		return config.Machine
	}
	if config, err := wbconfig.LoadConsole(configPath); err == nil && config.Machine != "" {
		return config.Machine
	}
	if host, err := hostname(); err == nil && host != "" {
		return host
	}
	return "local"
}

func defaultConsoleDependencies() consolerun.Dependencies {
	return consolerun.DefaultPlatform(consolerun.Dependencies{
		ConfigPath:  wbconfig.DefaultPath,
		NewClient:   consolerun.NewConsoleClient,
		MachineName: func(configPath string) string { return consoleMachineName(configPath, os.Hostname) },
		MachineID:   func(projectsRoot string) (string, error) { return nodeidentity.Load(projectsRoot, rand.Reader) },
		OpenBrowser: openBrowser,
		Restart:     remoterun.RestartDaemonAfterEnroll,
		Sleep:       consolerun.Sleep,
		Now:         time.Now,
		Random:      rand.Reader,
		Export:      consolerun.ExportFromDaemon,
		WBVersion:   buildinfo.Version(),
	})
}

func newConsoleCmd(inv *invocation) *cobra.Command {
	service := consolerun.New(defaultConsoleDependencies(), newCLIErrorRuntime().ExitError)
	return cmdconsole.New(newCLIRuntime(inv), cmdconsole.Operations{
		Connect: service.Connect, Disconnect: service.Disconnect, Status: service.Status, Push: service.Push,
		ExportTaskKey: service.ExportTaskKey, IsTerminal: console.IsTerminal, Now: time.Now,
	})
}
