package main

import (
	"io"
	"os"
	"strings"

	"charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"

	"github.com/spf13/cobra"
)

const (
	rootGroupAgent    = "agent-workflow"
	rootGroupFleet    = "fleet-operations"
	rootGroupQuality  = "quality-delivery"
	rootGroupChange   = "dependencies-change"
	rootGroupMaintain = "maintenance"
	rootGroupLearn    = "learn"
)

func configureRootHelp(root *cobra.Command) {
	root.AddGroup(
		&cobra.Group{ID: rootGroupAgent, Title: "Agent workflow"},
		&cobra.Group{ID: rootGroupFleet, Title: "Fleet operations"},
		&cobra.Group{ID: rootGroupQuality, Title: "Quality and delivery"},
		&cobra.Group{ID: rootGroupChange, Title: "Dependencies and change"},
		&cobra.Group{ID: rootGroupMaintain, Title: "Maintenance"},
		&cobra.Group{ID: rootGroupLearn, Title: "Learn and configure"},
	)
	root.SetHelpCommand(newWBHelpCommand())
	root.SetHelpCommandGroupID(rootGroupLearn)
	root.SetCompletionCommandGroupID(rootGroupLearn)
}

func groupedRootCommand(command *cobra.Command, group string) *cobra.Command {
	command.GroupID = group
	return command
}

func newWBHelpCommand() *cobra.Command { return cmdcatalog.NewHelp(newCLIErrorRuntime().ExitError) }
func prepareHelpPresentation(root *cobra.Command, args []string) {
	cmdcatalog.PrepareHelp(root, args, persistentFlagSupport, persistentCommandID)
}
func usageRecoveryHint(root *cobra.Command, args []string) string {
	return cmdcatalog.UsageRecoveryHint(root, args)
}

// fangHelpStyles styles the WORKFLOWS, SEE ALSO and DOCS sections with the
// colour scheme Fang resolved for the help they follow, so they match USAGE,
// COMMANDS and FLAGS: headings in Fang's title style, command paths in its
// program and command colours, summaries in its description colour, arrows in
// its muted comment colour. Fang exports its colour scheme but not its styles,
// so the styles are rebuilt from the scheme. The theme has no link role; URLs
// are underlined in the program colour. Fang emits no OSC 8 hyperlinks, so
// neither do these sections.
func fangHelpStyles(scheme fang.ColorScheme) cmdcatalog.HelpStyles {
	return cmdcatalog.HelpStyles{
		Title:       lipgloss.NewStyle().Bold(true).Foreground(scheme.Title).Transform(strings.ToUpper).Padding(1, 0).Margin(0, 2),
		Text:        lipgloss.NewStyle().Foreground(scheme.Base),
		Name:        lipgloss.NewStyle().Foreground(scheme.Program),
		Command:     lipgloss.NewStyle().Foreground(scheme.Command),
		Current:     lipgloss.NewStyle().Foreground(scheme.Command).Bold(true),
		Description: lipgloss.NewStyle().Foreground(scheme.Description),
		Muted:       lipgloss.NewStyle().Foreground(scheme.Comment),
		Link:        lipgloss.NewStyle().Foreground(scheme.Program).Underline(true),
	}
}

// fangHelpProfile is the colour profile Fang's renderer gives help written to
// out: it wraps the command's writer in colorprofile.NewWriter(out,
// os.Environ()), which is this Detect call. Sharing the signal keeps one
// decision across the whole help: a pipe or NO_COLOR leaves both parts plain,
// CLICOLOR_FORCE styles both. --non-interactive output is stripped after
// rendering, for both parts alike.
func fangHelpProfile(out io.Writer) colorprofile.Profile {
	return colorprofile.Detect(out, os.Environ())
}
