package cmdcatalog

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// WorkflowsBaseURL is the English root of the workflow pages.
const WorkflowsBaseURL = "https://sneat.dev/workbench/workflows/"

// MaxHelpWorkflows caps how many workflows one command's help lists.
const MaxHelpWorkflows = 3

// Workflow is a named, ordered sequence of commands that together finish one
// job. The registry is code, so it is language-neutral; Title is English.
// specscore: feature/modern-cli-help-discovery#req:command-workflows
type Workflow struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Steps []string `json:"steps"`
	URL   string   `json:"url"`
}

// NewWorkflow builds a workflow whose URL follows the scheme
// WorkflowsBaseURL/<id>/.
func NewWorkflow(id, title string, steps ...string) Workflow {
	return Workflow{ID: id, Title: title, Steps: steps, URL: WorkflowURL(id)}
}

// WorkflowURL is the page of the workflow id.
func WorkflowURL(id string) string { return WorkflowsBaseURL + id + "/" }

var workflowID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// WorkflowsFor returns the workflows that include the command at path, in
// registry order.
func WorkflowsFor(workflows []Workflow, path string) []Workflow {
	var out []Workflow
	for _, workflow := range workflows {
		for _, step := range workflow.Steps {
			if step == path {
				out = append(out, workflow)
				break
			}
		}
	}
	return out
}

// workflowIDs returns the sorted ids of the workflows that include path.
func workflowIDs(workflows []Workflow, path string) []string {
	ids := []string{}
	for _, workflow := range WorkflowsFor(workflows, path) {
		ids = append(ids, workflow.ID)
	}
	sort.Strings(ids)
	return ids
}

// ValidateWorkflows reports every registry entry that cannot be shown: an
// empty or duplicated id, a malformed id, an empty title, no steps, a step
// that is not a public command, or a URL off the scheme.
func ValidateWorkflows(root *cobra.Command, workflows []Workflow) []string {
	public := map[string]bool{root.CommandPath(): IsPublic(root)}
	VisitPublic(root, func(command *cobra.Command) { public[command.CommandPath()] = true })
	seen := map[string]bool{}
	var problems []string
	for i, workflow := range workflows {
		label := fmt.Sprintf("workflow %d (%q)", i, workflow.ID)
		if !workflowID.MatchString(workflow.ID) {
			problems = append(problems, label+": id must be lower-case words joined by hyphens")
		}
		if seen[workflow.ID] {
			problems = append(problems, label+": duplicate id")
		}
		seen[workflow.ID] = true
		if strings.TrimSpace(workflow.Title) == "" {
			problems = append(problems, label+": empty title")
		}
		if len(workflow.Steps) == 0 {
			problems = append(problems, label+": no steps")
		}
		for _, step := range workflow.Steps {
			if !public[step] {
				problems = append(problems, fmt.Sprintf("%s: step %q is not a public command", label, step))
			}
		}
		if workflow.URL != WorkflowURL(workflow.ID) {
			problems = append(problems, fmt.Sprintf("%s: url %q does not match %s", label, workflow.URL, WorkflowURL(workflow.ID)))
		}
	}
	return problems
}
