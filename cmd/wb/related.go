package main

import (
	"strings"

	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"
	"github.com/spf13/cobra"
)

// relatedCommandGroups declares, once, sets of commands that belong together.
// Every member of a set is related to every other member, and relations are
// symmetric, so a set is written once and never mirrored. Help prints them as
// "See also:" and the catalog and export carry them as related.
// specscore: feature/modern-cli-help-discovery#req:related-commands
var relatedCommandGroups = [][]string{
	{"wb worktree create", "wb worktree retire", "wb worktree end", "wb land", "wb worktree land"},
	{"wb brief check", "wb task check"},
	{"wb agent run", "wb agent await", "wb agent status", "wb agent review"},
	{"wb task park", "wb task pickup", "wb task offload", "wb session park", "wb session move"},
	{"wb pr create", "wb pr land"},
	{"wb integration merge", "wb integration promote"},
}

// commandWorkflows is the workflow registry: each workflow is an ordered set
// of commands that finish one job together. Help prints a "Workflow:" line
// on each step; the catalog and export carry the ids, and the export carries
// the full list. Its ids are the workflow pages of sneat.dev/workbench, and
// wb owns their titles: the website's page map (sneat-dev/workbench-web
// src/data/pages.json) mirrors each id and title in a workflow entry, and its
// skeleton check fails on any difference.
// specscore: feature/modern-cli-help-discovery#req:command-workflows
var commandWorkflows = []cmdcatalog.Workflow{
	cmdcatalog.NewWorkflow("land-agent-work", "Start a task in an isolated worktree and land it",
		"wb worktree create", "wb task check", "wb land"),
	// lane cut joins this workflow as its first step when that command ships.
	cmdcatalog.NewWorkflow("batch-through-integration", "Batch agent work to main through integration lanes",
		"wb integration merge", "wb integration promote", "wb pr land"),
	cmdcatalog.NewWorkflow("delegate-to-cheaper-model", "Hand a bounded task to a cheaper model and accept it safely",
		"wb agent run", "wb agent await", "wb agent diff", "wb agent review"),
	cmdcatalog.NewWorkflow("find-the-right-command", "Find the right command without reading help trees",
		"wb commands"),
	cmdcatalog.NewWorkflow("clean-up-safely", "Clean up branches and worktrees safely",
		"wb clean", "wb worktree retire"),
	cmdcatalog.NewWorkflow("park-and-resume", "Park a session or move it to another machine",
		"wb task park", "wb task pickup"),
	cmdcatalog.NewWorkflow("dependency-waves", "Upgrade a dependency across repositories",
		"wb deps graph", "wb deps drift", "wb deps bump"),
}

// applyRelatedCommandGroups records each group on its members. A member that
// does not resolve is still named by the others, so
// cmdcatalog.ValidateRelations reports it.
func applyRelatedCommandGroups(root *cobra.Command, groups [][]string) {
	for _, group := range groups {
		for _, member := range group {
			command := commandAtPath(root, member)
			if command == nil {
				continue
			}
			var others []string
			for _, other := range group {
				if other != member {
					others = append(others, other)
				}
			}
			cmdcatalog.SetRelated(command, others...)
		}
	}
}

// commandAtPath walks root's children by name to the command at path, or
// returns nil. It never uses cobra's Find, which merges persistent flags into
// every command it passes and so changes how help renders their usage.
func commandAtPath(root *cobra.Command, path string) *cobra.Command {
	words := strings.Fields(path)
	if len(words) == 0 || words[0] != root.Name() {
		return nil
	}
	command := root
	for _, word := range words[1:] {
		var next *cobra.Command
		for _, child := range command.Commands() {
			if child.Name() == word {
				next = child
				break
			}
		}
		if next == nil {
			return nil
		}
		command = next
	}
	return command
}
