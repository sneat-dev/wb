package main

import (
	commanddocs "github.com/sneat-dev/wb/docs/commands"
	"github.com/sneat-dev/wb/internal/buildinfo"
	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"
	featurespecs "github.com/sneat-dev/wb/spec/features"
	"github.com/spf13/cobra"
)

func newCommandsCmd() *cobra.Command {
	return cmdcatalog.NewCommandsWith(cmdcatalog.Options{
		Policy:    commandFlagPolicy(),
		Workflows: commandWorkflows,
		Content:   commanddocs.FS,
		Features:  embeddedFeatureSpecs,
		Version:   buildinfo.Version,
	})
}

// commandFlagPolicy is the persistent-flag contract help, the export and the
// command-page lint share with rejectIgnoredPersistentFlags.
func commandFlagPolicy() cmdcatalog.FlagPolicy {
	return cmdcatalog.FlagPolicy{PersistentSupport: persistentFlagSupport, CommandID: persistentCommandID}
}

func setDiscoveryTerms(command *cobra.Command, terms string) {
	cmdcatalog.SetDiscoveryTerms(command, terms)
}

// embeddedFeatureSpecs reads the feature manifest compiled into the binary.
func embeddedFeatureSpecs() ([]cmdcatalog.FeatureSpec, error) {
	return cmdcatalog.ParseFeatureManifest(featurespecs.Manifest)
}
