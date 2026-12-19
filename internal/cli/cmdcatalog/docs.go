package cmdcatalog

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/cobra"
)

// DocsBaseURL is the English command reference root. Every public command's
// page lives under it at one path segment per command word, so the URL is
// derived from the command tree and never written per command.
// specscore: feature/modern-cli-help-discovery#req:command-docs-url
const DocsBaseURL = "https://sneat.dev/workbench/commands/"

// RelatedAnnotation lists, one command path per line, the commands a command
// declares as related. Relations are symmetric: RelatedPaths reports the
// union of what a command declares and what declares it.
const RelatedAnnotation = "wb.dev/related"

// IsPublic reports whether command is part of the documented surface: it and
// every ancestor are visible, and none of them is cobra's help or completion
// command. The root is public. VisitPublic, DocsURL, the help footer, the
// export and the content lint all use this one predicate.
func IsPublic(command *cobra.Command) bool {
	for ; command.Parent() != nil; command = command.Parent() {
		if command.Hidden || command.Name() == "help" || command.Name() == "completion" {
			return false
		}
	}
	return !command.Hidden
}

// DocsURL returns the English reference page of a public command; hidden and
// internal commands have none.
func DocsURL(command *cobra.Command) (string, bool) {
	if !IsPublic(command) {
		return "", false
	}
	words := commandWords(command)
	if len(words) == 0 {
		return DocsBaseURL, true
	}
	return DocsBaseURL + strings.Join(words, "/") + "/", true
}

// commandWords is the command path without the root's name.
func commandWords(command *cobra.Command) []string {
	var words []string
	for current := command; current.Parent() != nil; current = current.Parent() {
		words = append([]string{current.Name()}, words...)
	}
	return words
}

// Help section indents, matching Fang's: headings sit two columns in (the
// title style's margin), items four, and a workflow's flow and URL six.
const (
	helpItemIndent   = "    "
	helpDetailIndent = "      "
	// helpMinColumn and helpColumnGap are Fang's COMMANDS column rules: the
	// summary column starts at least ten columns after the indent and two
	// after the longest name.
	helpMinColumn = 10
	helpColumnGap = 2
)

// HelpStyles are the styles of the WORKFLOWS, SEE ALSO and DOCS sections,
// taken from the help renderer's theme so they match USAGE, COMMANDS and
// FLAGS.
type HelpStyles struct {
	// Title is the section heading.
	Title lipgloss.Style
	// Text is a workflow title.
	Text lipgloss.Style
	// Name is the program name and Command the rest of a command path.
	Name    lipgloss.Style
	Command lipgloss.Style
	// Current marks the command whose help this is inside a workflow.
	Current lipgloss.Style
	// Description is a related command's summary.
	Description lipgloss.Style
	// Muted is the arrow between workflow steps.
	Muted lipgloss.Style
	// Link is a URL.
	Link lipgloss.Style
}

// PlainHelpStyles keep the layout (upper-case, padded headings) and drop
// every colour and text attribute.
func PlainHelpStyles() HelpStyles {
	none := lipgloss.NewStyle()
	return HelpStyles{
		Title: lipgloss.NewStyle().Transform(strings.ToUpper).Padding(1, 0).Margin(0, 2),
		Text:  none, Name: none, Command: none, Current: none, Description: none, Muted: none, Link: none,
	}
}

// HelpTheme styles the sections the way Fang styles the help above them.
type HelpTheme struct {
	// Styles resolves the styled form. It is called only when the profile
	// allows styling, after the help above has rendered, so resolving it may
	// use what that render decided and never runs for plain help.
	Styles func() HelpStyles
	// Profile is the colour profile of help written to out. It must be the
	// one Fang's renderer uses for the same writer (colorprofile.Detect over
	// that writer and the process environment), so the help makes one styling
	// decision in every mode: forced colour on a pipe styles both parts,
	// NO_COLOR or a pipe styles neither.
	Profile func(out io.Writer) colorprofile.Profile
}

// StylesFor returns the styles and colour profile for help written to out.
// Under colorprofile.NoTTY, where Fang strips every escape, the styles are
// PlainHelpStyles and the current workflow step is marked with brackets.
func (theme HelpTheme) StylesFor(out io.Writer) (HelpStyles, colorprofile.Profile) {
	profile := theme.Profile(out)
	if Styled(profile) {
		return theme.Styles(), profile
	}
	return PlainHelpStyles(), profile
}

// Styled reports whether help rendered for profile carries styling.
func Styled(profile colorprofile.Profile) bool { return profile > colorprofile.NoTTY }

// WithDocsFooter wraps a help renderer so every public command's help ends
// with WORKFLOWS (the workflows it is a step of, at most MaxHelpWorkflows),
// SEE ALSO (its related commands) and DOCS (its reference page), as sections
// after Fang's FLAGS. An empty section is left out; DOCS is always present.
// The sections are downsampled to the theme's profile, never re-detected.
// It is installed once on the root, so a new command gets the sections with
// no code of its own.
// specscore: feature/modern-cli-help-discovery#req:help-docs-footer
func WithDocsFooter(render func(*cobra.Command, []string), workflows []Workflow, theme HelpTheme) func(*cobra.Command, []string) {
	return func(command *cobra.Command, args []string) {
		render(command, args)
		out := command.OutOrStdout()
		styles, profile := theme.StylesFor(out)
		if footer := RenderHelpFooter(command, workflows, styles, Styled(profile)); footer != "" {
			_, _ = fmt.Fprint(&colorprofile.Writer{Forward: out, Profile: profile}, footer)
		}
	}
}

// RenderHelpFooter renders the sections for command, or "" when it is not a
// public command. styled selects emphasis for the current workflow step;
// without it the step is bracketed.
func RenderHelpFooter(command *cobra.Command, workflows []Workflow, styles HelpStyles, styled bool) string {
	url, ok := DocsURL(command)
	if !ok {
		return ""
	}
	// Fang ends its help with a blank line, which stands in for the first
	// heading's top padding; later headings get an explicit blank line.
	title := styles.Title.PaddingTop(0)
	path := command.CommandPath()
	var sections []string
	var flows []string
	for i, workflow := range WorkflowsFor(workflows, path) {
		if i == MaxHelpWorkflows {
			break
		}
		flows = append(flows, helpItemIndent+styles.Text.Render(workflow.Title)+"\n"+
			helpDetailIndent+styledFlow(workflow, path, styles, styled)+"\n"+
			helpDetailIndent+styles.Link.Render(workflow.URL)+"\n")
	}
	if len(flows) > 0 {
		sections = append(sections, title.Render("workflows")+"\n"+strings.Join(flows, "\n"))
	}
	if related := RelatedPaths(command); len(related) > 0 {
		sections = append(sections, title.Render("see also")+"\n"+relatedRows(command.Root(), related, styles))
	}
	sections = append(sections, title.Render("docs")+"\n"+helpItemIndent+styles.Link.Render(url)+"\n")
	return strings.Join(sections, "\n") + "\n"
}

// styledCommandPath renders a command path the way Fang's USAGE does: the
// program name in its own colour, the subcommand words in the command colour.
func styledCommandPath(path string, styles HelpStyles) string {
	name, rest, found := strings.Cut(path, " ")
	if !found {
		return styles.Name.Render(name)
	}
	return styles.Name.Render(name) + styles.Command.Render(" "+rest)
}

func styledFlow(workflow Workflow, path string, styles HelpStyles, styled bool) string {
	steps := make([]string, 0, len(workflow.Steps))
	for _, step := range workflow.Steps {
		switch {
		case step == path && styled:
			steps = append(steps, styles.Current.Render(step))
		case step == path:
			steps = append(steps, "["+step+"]")
		default:
			steps = append(steps, styledCommandPath(step, styles))
		}
	}
	return strings.Join(steps, " "+styles.Muted.Render("→")+" ")
}

// relatedRows lays out related commands like Fang's COMMANDS section: one
// per line, sorted by path, with each one-line summary in an aligned column.
func relatedRows(root *cobra.Command, paths []string, styles HelpStyles) string {
	summaries := map[string]string{}
	visitAll(root, func(command *cobra.Command) { summaries[command.CommandPath()] = command.Short })
	column := helpMinColumn
	for _, path := range paths {
		column = max(column, len(path)+helpColumnGap)
	}
	var rows strings.Builder
	for _, path := range paths {
		rows.WriteString(helpItemIndent + styledCommandPath(path, styles) + strings.Repeat(" ", column-len(path)) +
			styles.Description.Render(summaries[path]) + "\n")
	}
	return rows.String()
}

// SetRelated declares paths (full command paths such as "wb worktree end") as
// related to command. Declaring one end is enough.
func SetRelated(command *cobra.Command, paths ...string) {
	if command.Annotations == nil {
		command.Annotations = map[string]string{}
	}
	declared := declaredRelated(command)
	command.Annotations[RelatedAnnotation] = strings.Join(append(declared, paths...), "\n")
}

func declaredRelated(command *cobra.Command) []string {
	var paths []string
	for _, line := range strings.Split(command.Annotations[RelatedAnnotation], "\n") {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	return paths
}

// relatedIndex maps each public command path to the sorted, de-duplicated
// union of the public commands it declares and the public commands that
// declare it.
func relatedIndex(root *cobra.Command) map[string][]string {
	public := map[string]bool{root.CommandPath(): IsPublic(root)}
	VisitPublic(root, func(command *cobra.Command) { public[command.CommandPath()] = true })
	sets := map[string]map[string]bool{}
	link := func(from, to string) {
		if sets[from] == nil {
			sets[from] = map[string]bool{}
		}
		sets[from][to] = true
	}
	visitAll(root, func(command *cobra.Command) {
		from := command.CommandPath()
		if !public[from] {
			return
		}
		for _, to := range declaredRelated(command) {
			if to == from || !public[to] {
				continue
			}
			link(from, to)
			link(to, from)
		}
	})
	index := make(map[string][]string, len(sets))
	for from, set := range sets {
		paths := make([]string, 0, len(set))
		for to := range set {
			paths = append(paths, to)
		}
		sort.Strings(paths)
		index[from] = paths
	}
	return index
}

// RelatedPaths returns the public commands related to command, in both
// directions, sorted and de-duplicated.
func RelatedPaths(command *cobra.Command) []string {
	return relatedIndex(command.Root())[command.CommandPath()]
}

// ValidateRelations reports every relation that cannot be shown: one declared
// by a hidden or internal command, one naming no command, a hidden or
// internal command, or the declaring command itself.
// specscore: feature/modern-cli-help-discovery#req:related-commands
func ValidateRelations(root *cobra.Command) []string {
	byPath := map[string]*cobra.Command{}
	visitAll(root, func(command *cobra.Command) { byPath[command.CommandPath()] = command })
	var problems []string
	visitAll(root, func(command *cobra.Command) {
		from := command.CommandPath()
		declared := declaredRelated(command)
		if len(declared) > 0 && !IsPublic(command) {
			problems = append(problems, fmt.Sprintf("%s: declares related commands but is not a public command", from))
		}
		for _, to := range declared {
			target, found := byPath[to]
			switch {
			case to == from:
				problems = append(problems, fmt.Sprintf("%s: relates to itself", from))
			case !found:
				problems = append(problems, fmt.Sprintf("%s: related command %q does not exist", from, to))
			case !IsPublic(target):
				problems = append(problems, fmt.Sprintf("%s: related command %q is hidden or internal", from, to))
			}
		}
	})
	sort.Strings(problems)
	return problems
}

// visitAll visits root and every descendant, hidden or not.
func visitAll(root *cobra.Command, visit func(*cobra.Command)) {
	visit(root)
	for _, child := range root.Commands() {
		visitAll(child, visit)
	}
}
