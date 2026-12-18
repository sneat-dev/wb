package cmdcatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func runnable(use string) *cobra.Command {
	return &cobra.Command{Use: use, Run: func(*cobra.Command, []string) {}}
}

// docsTestTree is a three-deep tree with a hidden branch, cobra's help and
// completion commands, a runnable parent and root persistent flags.
// oldDigest is a well-formed source digest that matches no English page.
var oldDigest = "sha256:" + strings.Repeat("0", 64)

func docsTestTree() *cobra.Command {
	root := &cobra.Command{Use: "wb", Short: "root"}
	root.PersistentFlags().String("projects-root", "/home/someone/projects", "root dir")
	root.PersistentFlags().Bool("non-interactive", false, "never prompt")
	root.PersistentFlags().String("filter", "", "repo filter")
	agent := &cobra.Command{Use: "agent", Short: "agents"}
	image := &cobra.Command{Use: "image", Short: "images"}
	verify := runnable("verify")
	verify.Short = "Verify an image"
	verify.Flags().StringP("tag", "t", "", "image tag")
	verify.Flags().Bool("strict", false, "strict mode")
	verify.Flags().String("secret", "", "hidden")
	_ = verify.Flags().MarkHidden("secret")
	image.AddCommand(verify, runnable("build"))
	agent.AddCommand(image, runnable("run"))
	hidden := &cobra.Command{Use: "internal", Hidden: true}
	hidden.AddCommand(runnable("nested"))
	merge := runnable("merge")
	merge.Short = "Merge work"
	merge.AddCommand(runnable("land"))
	root.AddCommand(agent, hidden, merge, runnable("help"), runnable("completion"))
	return root
}

func find(t *testing.T, root *cobra.Command, path string) *cobra.Command {
	t.Helper()
	command, _, err := root.Find(strings.Fields(path)[1:])
	if err != nil || command.CommandPath() != path {
		t.Fatalf("find %q: %v (%v)", path, command, err)
	}
	return command
}

func TestDocsURLFollowsTheCommandPathAndSkipsInternalCommands(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	for path, want := range map[string]string{
		"wb":                    "https://sneat.dev/workbench/commands/",
		"wb agent":              "https://sneat.dev/workbench/commands/agent/",
		"wb agent image verify": "https://sneat.dev/workbench/commands/agent/image/verify/",
		"wb merge land":         "https://sneat.dev/workbench/commands/merge/land/",
	} {
		if got, ok := DocsURL(find(t, root, path)); !ok || got != want {
			t.Errorf("DocsURL(%s) = %q, %v; want %q", path, got, ok, want)
		}
	}
	for _, path := range []string{"wb internal", "wb internal nested", "wb help", "wb completion"} {
		if got, ok := DocsURL(find(t, root, path)); ok || got != "" {
			t.Errorf("DocsURL(%s) = %q, want none", path, got)
		}
	}
	hiddenRoot := &cobra.Command{Use: "wb", Hidden: true}
	if _, ok := DocsURL(hiddenRoot); ok {
		t.Error("a hidden root has a docs URL")
	}
}

func TestRelationsAreSymmetricAndSkipCommandsThatCannotBeShown(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	SetRelated(find(t, root, "wb agent run"), "wb merge")
	SetRelated(find(t, root, "wb agent run"), "wb agent image verify", "wb internal", "wb agent run", "")
	SetRelated(find(t, root, "wb internal nested"), "wb merge")
	if got := RelatedPaths(find(t, root, "wb agent run")); !reflect.DeepEqual(got, []string{"wb agent image verify", "wb merge"}) {
		t.Fatalf("declared side = %v", got)
	}
	if got := RelatedPaths(find(t, root, "wb merge")); !reflect.DeepEqual(got, []string{"wb agent run"}) {
		t.Fatalf("other side = %v (a hidden declaration must not show)", got)
	}
	if got := RelatedPaths(find(t, root, "wb agent")); got != nil {
		t.Fatalf("unrelated command = %v", got)
	}
}

func TestValidateRelationsNamesEveryUnshowableRelation(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	if problems := ValidateRelations(root); problems != nil {
		t.Fatalf("clean tree problems = %v", problems)
	}
	SetRelated(find(t, root, "wb agent run"), "wb agent run", "wb gone", "wb internal nested", "wb merge")
	SetRelated(find(t, root, "wb internal"), "wb merge")
	got := ValidateRelations(root)
	want := []string{
		`wb agent run: related command "wb gone" does not exist`,
		`wb agent run: related command "wb internal nested" is hidden or internal`,
		"wb agent run: relates to itself",
		"wb internal: declares related commands but is not a public command",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("problems =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func colourfulStyles() HelpStyles {
	colour := func(c string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(c)) }
	return HelpStyles{
		Title:       lipgloss.NewStyle().Bold(true).Transform(strings.ToUpper).Padding(1, 0).Margin(0, 2),
		Text:        colour("#111111"),
		Name:        colour("#222222"),
		Command:     colour("#333333"),
		Current:     colour("#444444").Bold(true),
		Description: colour("#555555"),
		Muted:       colour("#666666"),
		Link:        colour("#777777").Underline(true),
	}
}

func footerTree() (*cobra.Command, []Workflow) {
	root := docsTestTree()
	run, _, _ := root.Find([]string{"agent", "run"})
	SetRelated(run, "wb merge", "wb agent image verify")
	workflows := []Workflow{
		NewWorkflow("one", "First flow", "wb agent run", "wb merge"),
		NewWorkflow("two", "Second flow", "wb agent image verify", "wb agent run"),
		NewWorkflow("three", "Third flow", "wb agent run"),
		NewWorkflow("four", "Fourth flow", "wb agent run"),
		NewWorkflow("other", "Other flow", "wb merge"),
	}
	return root, workflows
}

const agentRunPlainFooter = `  WORKFLOWS

    First flow
      [wb agent run] → wb merge
      https://sneat.dev/workbench/workflows/one/

    Second flow
      wb agent image verify → [wb agent run]
      https://sneat.dev/workbench/workflows/two/

    Third flow
      [wb agent run]
      https://sneat.dev/workbench/workflows/three/

  SEE ALSO

    wb agent image verify  Verify an image
    wb merge               Merge work

  DOCS

    https://sneat.dev/workbench/commands/agent/run/

`

func TestPlainHelpFooterMatchesTheGoldenLayout(t *testing.T) {
	t.Parallel()
	root, workflows := footerTree()
	got := trimLines(RenderHelpFooter(find(t, root, "wb agent run"), workflows, PlainHelpStyles(), false))
	if got != agentRunPlainFooter {
		t.Fatalf("plain footer:\n%s\nwant:\n%s", got, agentRunPlainFooter)
	}
	if strings.Contains(got, "\x1b") || strings.Contains(got, "Fourth flow") {
		t.Fatal("plain footer has escapes or more than three workflows")
	}
	if got := trimLines(RenderHelpFooter(find(t, root, "wb agent"), workflows, PlainHelpStyles(), false)); got != "  DOCS\n\n    https://sneat.dev/workbench/commands/agent/\n\n" {
		t.Fatalf("docs-only footer = %q", got)
	}
	if got := RenderHelpFooter(find(t, root, "wb internal nested"), workflows, PlainHelpStyles(), false); got != "" {
		t.Fatalf("hidden command footer = %q", got)
	}
}

func trimLines(text string) string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.Join(lines, "\n")
}

func TestStyledHelpFooterSeparatesCommandsFromDescriptionsAndEmphasisesTheCurrentStep(t *testing.T) {
	t.Parallel()
	root, workflows := footerTree()
	styles := colourfulStyles()
	styled := RenderHelpFooter(find(t, root, "wb agent run"), workflows, styles, true)
	for _, want := range []string{
		styles.Current.Render("wb agent run"),
		styles.Name.Render("wb") + styles.Command.Render(" merge"),
		styles.Description.Render("Merge work"),
		styles.Muted.Render("→"),
		styles.Link.Render("https://sneat.dev/workbench/workflows/one/"),
		styles.Text.Render("First flow"),
	} {
		if !strings.Contains(styled, want) {
			t.Errorf("styled footer lacks %q", want)
		}
	}
	if got := styledCommandPath("wb", styles); got != styles.Name.Render("wb") {
		t.Errorf("root path styled as %q", got)
	}
	if strings.Contains(styled, "[wb agent run]") {
		t.Error("styled footer brackets the current step")
	}
	if styles.Command.Render("x") == styles.Description.Render("x") {
		t.Fatal("command and description spans are styled alike")
	}
	if got := RenderHelpFooter(find(t, root, "wb"), workflows, styles, true); !strings.Contains(got, styles.Link.Render(DocsBaseURL)) {
		t.Fatalf("root footer = %q", got)
	}
}

func TestDocsFooterFollowsTheThemesProfileWithoutRedetecting(t *testing.T) {
	t.Parallel()
	root, workflows := footerTree()
	var rendered []string
	render := func(command *cobra.Command, _ []string) { rendered = append(rendered, command.CommandPath()) }
	colour := regexp.MustCompile(`\x1b\[[0-9;]*3[0-9;]*m`)
	for _, profile := range []colorprofile.Profile{colorprofile.NoTTY, colorprofile.ASCII, colorprofile.TrueColor} {
		var out bytes.Buffer
		root.SetOut(&out)
		var asked io.Writer
		help := WithDocsFooter(render, workflows, HelpTheme{Styles: colourfulStyles, Profile: func(w io.Writer) colorprofile.Profile { asked = w; return profile }})
		help(find(t, root, "wb agent run"), nil)
		if asked != &out {
			t.Fatal("the theme was not asked about the command's own writer")
		}
		// A buffer is no terminal: had the footer been re-detected, a
		// TrueColor profile would be stripped to nothing.
		footer := out.String()
		if styled := profile > colorprofile.NoTTY; styled != strings.Contains(footer, "\x1b") || styled == strings.Contains(footer, "[wb agent run]") {
			t.Fatalf("profile %v: footer styling does not follow it:\n%q", profile, footer)
		}
		if (profile == colorprofile.TrueColor) != colour.MatchString(footer) {
			t.Fatalf("profile %v: colour codes do not follow it:\n%q", profile, footer)
		}
		out.Reset()
		help(find(t, root, "wb internal"), nil)
		if out.Len() != 0 {
			t.Fatalf("hidden command got a footer: %q", out.String())
		}
	}
	if len(rendered) != 6 {
		t.Fatalf("renderer ran %d times, want 6", len(rendered))
	}
}

func TestFlagPolicyHidesRejectedSelectorsAndTheHelpFlag(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	verify := find(t, root, "wb agent image verify")
	verify.InitDefaultHelpFlag()
	id := func(c *cobra.Command) string { return strings.TrimPrefix(c.CommandPath(), "wb ") }
	policy := FlagPolicy{PersistentSupport: map[string]map[string]bool{
		"projects-root": {"agent image build": true},
		"filter":        {"agent image verify": true},
	}, CommandID: id}
	var names []string
	for _, flag := range policy.AcceptedFlags(verify) {
		names = append(names, flag.Flag.Name+map[bool]string{true: "*", false: ""}[flag.Inherited])
	}
	if want := []string{"filter*", "non-interactive*", "strict", "tag"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("accepted = %v, want %v", names, want)
	}
	if !policy.AcceptsInherited(find(t, root, "wb agent image"), "projects-root") {
		t.Fatal("a parent whose child accepts the selector rejects it")
	}
	if policy.AcceptsInherited(find(t, root, "wb merge"), "projects-root") || !policy.AcceptsInherited(root, "projects-root") {
		t.Fatal("selector policy wrong for a runnable parent or the root")
	}
}

func TestParseContentFileReportsEveryStructuralProblem(t *testing.T) {
	t.Parallel()
	valid := "---\ncommand: wb merge\n---\n\n## What it is for\n<!-- section: what-it-is-for -->\nA.\n\n```sh\n## not a heading\n```\n\n## When to use it\n<!-- section: when-to-use-it -->\nB.  \r\n\n## Example\n<!-- section:example -->\n`wb merge`\n\n## Pitfalls\n<!-- section: pitfalls -->\nD.\n"
	file := ParseContentFile("merge/index.en.md", []byte(valid))
	if len(file.Problems) != 0 || file.Command != "wb merge" || file.Language != "en" {
		t.Fatalf("valid page: %+v", file)
	}
	if file.Sections["what-it-is-for"] != "A.\n\n```sh\n## not a heading\n```" || file.Sections["when-to-use-it"] != "B." {
		t.Fatalf("sections = %q", file.Sections)
	}
	if file.Dir() != "merge" || file.RepoPath() != "docs/commands/merge/index.en.md" {
		t.Fatalf("paths = %s %s", file.Dir(), file.RepoPath())
	}
	cases := map[string]struct{ name, data, want string }{
		"bad name":         {"merge/README.md", valid, "file name must be index.<lang>.md"},
		"bad tag":          {"merge/index.EN-gb.md", valid, `malformed language tag "EN-gb"`},
		"no front matter":  {"index.en.md", "## What it is for\n", "missing front matter"},
		"empty":            {"index.en.md", "", "missing front matter"},
		"unclosed":         {"index.en.md", "---\ncommand: wb\n", "front matter is not closed"},
		"no command":       {"index.en.md", "---\nsource_digest: x\n---\n", "front matter has no command field"},
		"not a field":      {"index.en.md", "---\ncommand: wb\nnonsense\n---\n", `front matter line "nonsense" is not a key: value field`},
		"unknown field":    {"index.en.md", "---\ncommand: wb\ntitle: x\n---\n", `unknown front matter field "title"`},
		"text first":       {"index.en.md", "---\ncommand: wb\n---\nhello\n", `text before the first section: "hello"`},
		"no anchor":        {"index.en.md", "---\ncommand: wb\n---\n## What it is for\nA.\n", "has no <!-- section: <id> --> anchor"},
		"no anchor at end": {"index.en.md", "---\ncommand: wb\n---\n## What it is for", "has no <!-- section: <id> --> anchor"},
		"unknown id":       {"index.en.md", "---\ncommand: wb\n---\n## Notes\n<!-- section: notes -->\nA.\n", `unknown section id "notes"`},
		"duplicate":        {"index.en.md", "---\ncommand: wb\n---\n## What it is for\n<!-- section: what-it-is-for -->\nA.\n## What it is for\n<!-- section: what-it-is-for -->\nB.\n", `section "what-it-is-for" appears twice`},
		"order":            {"index.en.md", "---\ncommand: wb\n---\n## When to use it\n<!-- section: when-to-use-it -->\nA.\n", `section "when-to-use-it" is out of order`},
		"heading":          {"index.en.md", "---\ncommand: wb\n---\n## Purpose\n<!-- section: what-it-is-for -->\nA.\n", `English pages use "What it is for"`},
		"missing":          {"index.en.md", "---\ncommand: wb\n---\n", `missing section "pitfalls"`},
		"empty section":    {"index.en.md", "---\ncommand: wb\n---\n## What it is for\n<!-- section: what-it-is-for -->\n\n", `section "what-it-is-for" is empty`},
	}
	for name, test := range cases {
		file := ParseContentFile(test.name, []byte(test.data))
		if !strings.Contains(strings.Join(file.Problems, "\n"), test.want) {
			t.Errorf("%s: problems %q lack %q", name, file.Problems, test.want)
		}
	}
	translated := ParseContentFile("index.uk.md", []byte("---\ncommand: wb\nsource_digest: \""+oldDigest+"\"\n---\n## Для чого\n<!-- section: what-it-is-for -->\nA.\n"))
	for name, test := range map[string]struct{ frontMatter, want string }{
		"garbage digest":  {"command: wb\nsource_digest: garbage", `source_digest "garbage" is not sha256: followed by 64 lowercase hex digits`},
		"short digest":    {"command: wb\nsource_digest: sha256:abc", "is not sha256: followed by 64"},
		"duplicate field": {"command: wb\ncommand: wb agent", `duplicate front matter field "command"`},
	} {
		parsed := ParseContentFile("index.uk.md", []byte("---\n"+test.frontMatter+"\n---\n## Для чого\n<!-- section: what-it-is-for -->\nA.\n"))
		if !strings.Contains(strings.Join(parsed.Problems, "\n"), test.want) || parsed.Command != "wb" || parsed.SourceDigest != "" {
			t.Errorf("%s: problems = %q, command = %q, digest = %q", name, parsed.Problems, parsed.Command, parsed.SourceDigest)
		}
	}
	if translated.Language != "uk" || translated.SourceDigest != oldDigest || strings.Contains(strings.Join(translated.Problems, "\n"), "English pages use") {
		t.Fatalf("translation = %+v", translated)
	}
}

func TestContentDigestIgnoresWhitespaceOnlyEdits(t *testing.T) {
	t.Parallel()
	a := ContentDigest(map[string]string{"example": "x\n", "pitfalls": "y"})
	b := ContentDigest(map[string]string{"example": "\n\nx  \r\n", "pitfalls": "y\t"})
	c := ContentDigest(map[string]string{"example": "x", "pitfalls": "z"})
	if a != b || a == c || !strings.HasPrefix(a, "sha256:") || len(a) != len("sha256:")+64 {
		t.Fatalf("digests a=%s b=%s c=%s", a, b, c)
	}
}

// page renders a complete page for command in language.
func page(command, language, digest, example string) string {
	titles := []string{"What it is for", "When to use it", "Example", "Pitfalls"}
	var b strings.Builder
	b.WriteString("---\ncommand: " + command + "\n")
	if digest != "" {
		b.WriteString("source_digest: " + digest + "\n")
	}
	b.WriteString("---\n")
	for i, section := range ContentSections {
		title := titles[i]
		if language != "en" {
			title = "Розділ " + section.ID
		}
		body := "Body of " + section.ID + "."
		if section.ID == "example" {
			body = example
		}
		b.WriteString("\n## " + title + "\n<!-- section: " + section.ID + " -->\n" + body + "\n")
	}
	return b.String()
}

func englishDigest(command, example string) string {
	return ContentDigest(ParseContentFile("index.en.md", []byte(page(command, "en", "", example))).Sections)
}

func TestLintContentEnforcesPagesPendingAndInvocations(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	example := "```sh\nwb agent image verify --tag v1 -t v2 --strict\n```"
	fsys := fstest.MapFS{
		"embed.go":                       {Data: []byte("package commanddocs")},
		"index.en.md":                    {Data: []byte(page("wb", "en", "", "`wb --non-interactive merge`"))},
		"agent/image/verify/index.en.md": {Data: []byte(page("wb agent image verify", "en", "", example))},
		"agent/image/verify/index.uk.md": {Data: []byte(page("wb agent image verify", "uk", englishDigest("wb agent image verify", example), example))},
		"agent/image/verify/index.de.md": {Data: []byte(page("wb agent image verify", "de", oldDigest, example))},
		"merge/index.en.md":              {Data: []byte(page("wb merge", "en", "", "`wb merge land --bogus` and `wb agent nope`"))},
		"merge/index.uk.md":              {Data: []byte(page("wb merge", "uk", "", "`wb merge`"))},
		"merge/land/index.en.md":         {Data: []byte(page("wb agent", "en", oldDigest, "`wb merge land`"))},
		"agent/run/index.uk.md":          {Data: []byte(page("wb agent run", "uk", oldDigest, "`wb agent run`"))},
		"internal/index.en.md":           {Data: []byte(page("wb internal", "en", "", "`wb`"))},
		"agent/notes.txt":                {Data: []byte("stray")},
		"agent/image/build/index.EN.md":  {Data: []byte(page("wb agent image build", "en", "", "`wb`"))},
	}
	pending := map[string]bool{"wb agent": true, "wb agent image": true, "wb agent image build": true, "wb gone": true, "wb merge": true}
	report := LintContent(root, fsys, pending, FlagPolicy{})
	errorsText := strings.Join(report.Errors, "\n")
	for _, want := range []string{
		"docs/commands/agent/notes.txt: only index.<lang>.md pages belong under docs/commands",
		`docs/commands/merge/index.en.md: example: ` + "`wb merge land --bogus`" + `: wb merge land does not accept --bogus`,
		`docs/commands/merge/index.en.md: example: ` + "`wb agent nope`" + `: "nope" is not a subcommand of wb agent`,
		"docs/commands/merge/index.uk.md: missing source_digest; set it to the English digest sha256:",
		`docs/commands/merge/land/index.en.md: front matter names "wb agent" but the page belongs to "wb merge land"`,
		"docs/commands/merge/land/index.en.md: the English page is the source and carries no source_digest",
		"docs/commands/agent/run/index.uk.md: a translation needs the English page docs/commands/agent/run/index.en.md",
		"docs/commands/internal/index.en.md: wb internal is not a public command; delete the page or restore the command",
		`docs/commands/agent/image/build/index.EN.md: malformed language tag "EN"`,
		"wb merge: has an English page at docs/commands/merge/index.en.md but is still listed as pending",
		"wb agent run: missing docs/commands/agent/run/index.en.md (or list it as pending)",
		"wb gone: listed as pending but is not a public command; remove the stale entry",
	} {
		if !strings.Contains(errorsText, want) {
			t.Errorf("errors lack %q", want)
		}
	}
	if strings.Contains(errorsText, "agent/image/verify/index.uk.md") || strings.Contains(errorsText, "index.de.md") || strings.Contains(errorsText, "docs/commands/index.en.md") {
		t.Errorf("valid pages reported:\n%s", errorsText)
	}
	if len(report.Stale) != 1 || !strings.Contains(report.Stale[0], "agent/image/verify/index.de.md: translated from "+oldDigest) {
		t.Fatalf("stale = %v", report.Stale)
	}
	if clean := LintContent(root, nil, map[string]bool{"wb": true, "wb agent": true, "wb agent image": true, "wb agent image verify": true, "wb agent image build": true, "wb agent run": true, "wb merge": true, "wb merge land": true}, FlagPolicy{}); len(clean.Errors) != 0 {
		t.Fatalf("all-pending tree errors = %v", clean.Errors)
	}
}

type failingFS struct {
	fstest.MapFS
	openErr string
}

func (f failingFS) Open(name string) (fs.File, error) {
	if name == f.openErr {
		return nil, errors.New("disk on fire")
	}
	return f.MapFS.Open(name)
}

func (f failingFS) ReadFile(name string) ([]byte, error) {
	if name == f.openErr {
		return nil, errors.New("disk on fire")
	}
	return f.MapFS.ReadFile(name)
}

func (f failingFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.openErr {
		return nil, errors.New("disk on fire")
	}
	return f.MapFS.ReadDir(name)
}

func TestLoadContentReportsUnreadableTrees(t *testing.T) {
	t.Parallel()
	pages := fstest.MapFS{"a/index.en.md": {Data: []byte("x")}}
	if set := LoadContent(failingFS{pages, "a/index.en.md"}); !strings.Contains(strings.Join(set.Problems, ""), "read docs/commands: disk on fire") {
		t.Fatalf("read failure = %v", set.Problems)
	}
	if set := LoadContent(failingFS{pages, "."}); !strings.Contains(strings.Join(set.Problems, ""), "disk on fire") {
		t.Fatalf("walk failure = %v", set.Problems)
	}
	if set := LoadContent(nil); len(set.Pages) != 0 || set.Problems != nil {
		t.Fatalf("nil fs = %+v", set)
	}
}

func TestInvocationsFindEveryWBCommandLine(t *testing.T) {
	t.Parallel()
	markdown := strings.Join([]string{
		"Run `wb commands` or `git status`, or `WB_X=1 wb version`.",
		"",
		"```sh",
		"$ wb agent run \\",
		"  --task-file task.md && wb land | tee out; echo ok",
		"cd x || wb merge 'a;b'",
		"# comment",
		"wb\tcommands --search \"#example\" --bogus",
		"echo \"$(wb worktree list --format json)\" > out",
		"command wb clean; sudo -E wb setup; env A=1 wb a",
		"wb merge <task> 2>&1 # a comment",
		"env -u wb wb version",
		"```",
		"Also `wb`.",
		"",
		"    wb indented --code",
		"    time wb timed",
		"Not code:",
		"    wb not-a-code-block",
	}, "\n")
	got := Invocations(markdown)
	want := [][]string{
		{"wb", "agent", "run", "--task-file", "task.md"},
		{"wb", "land"},
		{"wb", "merge", "a;b"},
		{"wb", "commands", "--search", "#example", "--bogus"},
		{"wb", "worktree", "list", "--format", "json"},
		{"wb", "clean"},
		{"wb", "setup"},
		{"wb", "a"},
		{"wb", "merge", "<task>"},
		{"env", "-u", "wb", "wb", "version"},
		{"wb", "indented", "--code"},
		{"wb", "timed"},
		{"wb", "commands"},
		{"wb", "version"},
		{"wb"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("invocations =\n%q\nwant\n%q", got, want)
	}
}

func TestShellCommandsLexLikeTheShell(t *testing.T) {
	t.Parallel()
	for _, words := range [][]string{{"A=1", "sudo", "-E"}, {"git", "x", "wb"}, {"git", "wb", "wb"}, {}} {
		if got, ambiguous := unwrapCommand(words); ambiguous || !reflect.DeepEqual(got, words) {
			t.Errorf("%q unwrapped to %q (ambiguous %v)", words, got, ambiguous)
		}
	}
	for _, words := range [][]string{{"sudo", "-u", "nobody", "wb", "x"}, {"env", "-u", "NAME", "wb", "x"}, {"env", "NAME=x", "wb", "x"}, {"A=1", "time", "wb", "x"}} {
		if got, ambiguous := unwrapCommand(words); ambiguous || !reflect.DeepEqual(got, []string{"wb", "x"}) {
			t.Errorf("%q unwrapped to %q (ambiguous %v)", words, got, ambiguous)
		}
	}
	for _, words := range [][]string{{"env", "-u", "wb", "wb", "version"}, {"A=1", "wb", "wb"}} {
		if got, ambiguous := unwrapCommand(words); !ambiguous || !reflect.DeepEqual(got, words) {
			t.Errorf("%q unwrapped to %q (ambiguous %v), want it whole and ambiguous", words, got, ambiguous)
		}
	}
	for line, want := range map[string][][]string{
		`a "b c" 'd e' f\ g`:               {{"a", "b c", "d e", "f g"}},
		`a "x \" \$y" b#c # comment`:       {{"a", `x " $y`, "b#c"}},
		`a 'unclosed`:                      {{"a", "unclosed"}},
		`a && b || c | d & e ; f`:          {{"a"}, {"b"}, {"c"}, {"d"}, {"e"}, {"f"}},
		`a > out b >> log c < in d &> all`: {{"a", "b", "c", "d"}},
		`a 2>/dev/null 2>&1 x`:             {{"a", "x"}},
		`a <b> <c d`:                       {{"a", "<b>", "d"}},
		`a <> b`:                           {{"a"}},
		`x $(wb a "$(wb b)" ')' ) y`:       {{"wb", "b"}, {"wb", "a", "$(wb b)", ")"}, {"x", `$(wb a "$(wb b)" ')' )`, "y"}},
		`x "$(wb q ")")" $(unclosed`:       {{"wb", "q", ")"}, {"unclosed"}, {"x", `$(wb q ")")`, "$(unclosed"}},
		`x $(a (b) \) c)`:                  {{"a", "(b)", ")", "c"}, {"x", `$(a (b) \) c)`}},
		`trailing\`:                        {{"trailing\\"}},
		"a &>> log b":                      {{"a", "b"}},
		`x $(a "q\"r")`:                    {{"a", `q"r`}, {"x", `$(a "q\"r")`}},
		"a <b":                             {{"a"}},
		``:                                 nil,
	} {
		if got := shellCommands(line); !reflect.DeepEqual(got, want) {
			t.Errorf("shellCommands(%q) =\n%q\nwant\n%q", line, got, want)
		}
	}
}

func TestCheckInvocationResolvesCommandsAndFlags(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	id := func(c *cobra.Command) string { return strings.TrimPrefix(c.CommandPath(), "wb ") }
	policy := FlagPolicy{PersistentSupport: map[string]map[string]bool{"filter": {"merge": true}}, CommandID: id}
	words := func(line string) []string { return shellCommands(line)[0] }
	valid := []string{
		"wb",
		"wb agent",
		"wb --projects-root /tmp/x agent image verify -t v1",
		`wb agent image verify --tag "a b" --strict=true -h`,
		"wb merge --filter x -- --anything",
		"wb merge <task> --help # trailing --comment",
		"wb merge > out.txt",
		"wb merge 2>&1",
		"wb agent image verify -",
		"wb merge --non-interactive",
		"wb <command> --help",
		"wb merge <task> --anything",
		"wb agent <subcommand> --whatever",
		"wb --projects-root /x <command>",
		`wb merge --filter "#not-a-comment"`,
	}
	for _, line := range valid {
		if problem := CheckInvocation(root, words(line), policy); problem != "" {
			t.Errorf("CheckInvocation(%q) = %q, want valid", line, problem)
		}
	}
	for line, want := range map[string]string{
		"wb nope":                          `unknown command "nope" for "wb"`,
		"wb agent nope":                    `"nope" is not a subcommand of wb agent`,
		"wb internal":                      "wb internal is not a public command",
		"wb merge > out.txt --redirected":  "wb merge does not accept --redirected",
		"wb agent image verify --missing":  "wb agent image verify does not accept --missing",
		"wb agent image verify -tz":        "does not accept -z",
		"wb agent image verify --filter x": "does not accept --filter",
		"wb agent image verify --secret x": "does not accept --secret",
		`wb merge --filter "#x" --bogus`:   "wb merge does not accept --bogus",
		"wb\tmerge --bogus":                "wb merge does not accept --bogus",
		"env -u wb wb merge":               "invocation-ambiguous: `env -u wb wb merge`: a wrapped command names wb more than once, so which wb runs depends on the wrapper's options; write the example without the wrapper, or so that wb appears once",
	} {
		if problem := CheckInvocation(root, words(line), policy); !strings.Contains(problem, want) {
			t.Errorf("CheckInvocation(%q) = %q, want %q", line, problem, want)
		}
	}
}

func TestCheckInvocationRefusesUnknownWordsUnderARunnableRoot(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	root.RunE = func(*cobra.Command, []string) error { return nil }
	agent := find(t, root, "wb agent")
	agent.Run = func(*cobra.Command, []string) {}
	words := func(line string) []string { return shellCommands(line)[0] }
	policy := FlagPolicy{}
	for line, want := range map[string]string{
		"wb definitely-not-a-command": `unknown command "definitely-not-a-command" for "wb"`,
		"wb agent nope":               `"nope" is not a subcommand of wb agent`,
	} {
		if problem := CheckInvocation(root, words(line), policy); !strings.Contains(problem, want) {
			t.Errorf("CheckInvocation(%q) = %q, want %q", line, problem, want)
		}
	}
	// A command with an Args validator of its own takes positional words.
	agent.Args = cobra.ArbitraryArgs
	if problem := CheckInvocation(root, words("wb agent value"), policy); problem != "" {
		t.Errorf("custom Args: %q", problem)
	}
}

func TestADeclaredDefaultIsExportedInPlaceOfTheResolvedOne(t *testing.T) {
	t.Parallel()
	flags := pflag.NewFlagSet("x", pflag.ContinueOnError)
	flags.String("projects-root", "/mnt/builds", "")
	flags.String("cache", "/home/ada/.cache/wb", "")
	declared := flags.Lookup("projects-root")
	DeclareDefault(declared, "~/projects")
	environment := Environment{Home: "/home/ada"}
	if got := exportedDefault(declared, environment); got != "~/projects" {
		t.Errorf("declared default exported as %q", got)
	}
	if got := exportedDefault(flags.Lookup("cache"), environment); got != "~/.cache/wb" {
		t.Errorf("undeclared default exported as %q", got)
	}
	declared.Annotations["other"] = []string{"kept"}
	DeclareDefault(declared, "~/src")
	if got := exportedDefault(declared, environment); got != "~/src" || declared.Annotations["other"][0] != "kept" {
		t.Errorf("redeclared default = %q, annotations = %v", got, declared.Annotations)
	}
}

func TestEnvironmentNormalisesTheHomeDirectoryInFlagDefaults(t *testing.T) {
	t.Parallel()
	environment := Environment{Home: "/home/ada/"}
	for input, want := range map[string]string{
		"/home/ada":            "~",
		"/home/ada/projects":   "~/projects",
		"/home/adam/projects":  "/home/adam/projects",
		"/srv/home/ada/x":      "/srv/home/ada/x",
		"see /home/ada/config": "see /home/ada/config",
		"":                     "",
	} {
		if got := environment.Normalise(input); got != want {
			t.Errorf("Normalise(%q) = %q, want %q", input, got, want)
		}
	}
	windows := Environment{Home: `C:\Users\ada`}
	for input, want := range map[string]string{
		`C:\Users\ada\projects`: "~/projects",
		`C:\Users\ada/projects`: "~/projects",
		`C:\Users\ada`:          "~",
		`C:\Users\adam\x`:       `C:\Users\adam\x`,
	} {
		if got := windows.Normalise(input); got != want {
			t.Errorf("Windows Normalise(%q) = %q, want %q", input, got, want)
		}
	}
	if got := (Environment{}).Normalise("/x"); got != "/x" {
		t.Errorf("an unknown home rewrote %q", got)
	}
	if got := (Environment{Home: "/"}).Normalise("/x"); got != "/x" {
		t.Errorf("a root home rewrote %q", got)
	}
	if CurrentEnvironment().Home == "" {
		t.Fatal("current environment has no home")
	}
}

func TestBuildExportIsCompleteSortedAndMachineIndependent(t *testing.T) {
	t.Parallel()
	example := "`wb merge`"
	content := LoadContent(fstest.MapFS{
		"merge/index.en.md": {Data: []byte(page("wb merge", "en", "", example))},
		"merge/index.uk.md": {Data: []byte(page("wb merge", "uk", oldDigest, example))},
		"merge/index.de.md": {Data: []byte(page("wb merge", "de", englishDigest("wb merge", example), example))},
		"merge/README.md":   {Data: []byte("x")},
	})
	workflows := []Workflow{NewWorkflow("zeta", "Z", "wb merge"), NewWorkflow("alpha", "A", "wb merge", "wb agent run")}
	inputs := func(home string) ExportInputs {
		return ExportInputs{Content: content, Workflows: workflows, Features: []FeatureSpec{{ID: "f", Status: "Stable"}},
			Environment: Environment{Home: home}, Version: "1.2.3"}
	}
	encode := func(home string) []byte {
		root := docsTestTree()
		root.PersistentFlags().Lookup("projects-root").DefValue = home + "/projects"
		root.Example = "wb merge"
		SetRelated(find(t, root, "wb merge"), "wb agent run")
		data, err := json.MarshalIndent(BuildExport(root, inputs(home)), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	first := encode("/home/ada")
	if second := encode("/Users/bob"); !bytes.Equal(first, second) {
		t.Fatalf("export differs between machines:\n%s\n---\n%s", first, second)
	}
	var reference Export
	if err := json.Unmarshal(first, &reference); err != nil {
		t.Fatal(err)
	}
	var paths []string
	byPath := map[string]ExportEntry{}
	for _, entry := range reference.Commands {
		paths = append(paths, entry.Path)
		byPath[entry.Path] = entry
	}
	if want := []string{"wb", "wb agent", "wb agent image", "wb agent image build", "wb agent image verify", "wb agent run", "wb merge", "wb merge land"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v", paths)
	}
	if reference.Workflows[0].ID != "alpha" || reference.FeatureSpecs[0].ID != "f" || reference.Kind != ExportKind || len(reference.Sections) != 4 || reference.WBVersion != "1.2.3" {
		t.Fatalf("header = %+v", reference)
	}
	merge := byPath["wb merge"]
	if !reflect.DeepEqual(merge.Workflows, []string{"alpha", "zeta"}) || !reflect.DeepEqual(merge.Related, []string{"wb agent run"}) ||
		!reflect.DeepEqual(merge.Subcommands, []string{"wb merge land"}) || !merge.HasSubcommands || !merge.Runnable {
		t.Fatalf("merge entry = %+v", merge)
	}
	if merge.Content["en"].Stale || merge.Content["en"].SourceDigest != englishDigest("wb merge", example) ||
		!merge.Content["uk"].Stale || merge.Content["de"].Stale || len(merge.Content) != 3 ||
		merge.Content["en"].File != "docs/commands/merge/index.en.md" || merge.Content["en"].Sections["example"] != example {
		t.Fatalf("merge content = %+v", merge.Content)
	}
	// Each language carries its own headings, keyed by section id.
	if merge.Content["en"].Titles["what-it-is-for"] != "What it is for" || merge.Content["uk"].Titles["what-it-is-for"] != "Розділ what-it-is-for" ||
		len(merge.Content["uk"].Titles) != len(ContentSections) {
		t.Fatalf("merge titles = %v / %v", merge.Content["en"].Titles, merge.Content["uk"].Titles)
	}
	verify := byPath["wb agent image verify"]
	if verify.Content != nil || verify.Parent != "wb agent image" || len(verify.Flags) != 5 {
		t.Fatalf("verify entry = %+v", verify)
	}
	for _, flag := range byPath["wb"].Flags {
		if flag.Name == "projects-root" && (flag.Default != "~/projects" || flag.Inherited) {
			t.Fatalf("root projects-root = %+v", flag)
		}
	}
	if byPath["wb"].Parent != "" || byPath["wb"].DocsURL != DocsBaseURL || !reflect.DeepEqual(byPath["wb"].Examples, []string{"wb merge"}) {
		t.Fatalf("root entry = %+v", byPath["wb"])
	}
	empty := BuildExport(&cobra.Command{Use: "wb"}, ExportInputs{})
	if empty.FeatureSpecs == nil || empty.Workflows == nil {
		t.Fatal("empty export has null arrays")
	}
}

func TestCommandsFullExportShapeAndWriterErrors(t *testing.T) {
	t.Parallel()
	newTree := func(options Options) (*cobra.Command, *cobra.Command) {
		root := docsTestTree()
		command := NewCommandsWith(options)
		root.AddCommand(command)
		return root, command
	}
	// The combination is refused by the Args check, before the command runs.
	for _, flags := range [][2]string{{"format", "text"}, {"search", "x"}, {"search", ""}} {
		_, command := newTree(Options{})
		_ = command.Flags().Set("full", "true")
		_ = command.Flags().Set("format", "json")
		_ = command.Flags().Set(flags[0], flags[1])
		if err := command.Args(command, nil); !errors.Is(err, errFullExportShape) {
			t.Fatalf("%v: err = %v", flags, err)
		}
	}
	_, plain := newTree(Options{})
	if err := plain.Args(plain, []string{"x"}); err == nil {
		t.Fatal("a positional argument was accepted")
	}
	_ = plain.Flags().Set("full", "true")
	_ = plain.Flags().Set("format", "json")
	if err := plain.Args(plain, nil); err != nil {
		t.Fatalf("--full --format json refused: %v", err)
	}
	unversioned, bare := newTree(Options{})
	var bareOut bytes.Buffer
	unversioned.SetOut(&bareOut)
	_ = bare.Flags().Set("full", "true")
	_ = bare.Flags().Set("format", "json")
	if err := bare.RunE(bare, nil); err != nil || !bytes.Contains(bareOut.Bytes(), []byte(`"wb_version": ""`)) || !bytes.Contains(bareOut.Bytes(), []byte(`"feature_specs": []`)) {
		t.Fatalf("export without options = %v\n%s", err, bareOut.String())
	}
	broken := errors.New("unreadable manifest")
	_, failing := newTree(Options{Features: func() ([]FeatureSpec, error) { return nil, broken }})
	_ = failing.Flags().Set("full", "true")
	_ = failing.Flags().Set("format", "json")
	if err := failing.RunE(failing, nil); !errors.Is(err, broken) {
		t.Fatalf("manifest error = %v", err)
	}
	features := fstest.MapFS{"x/README.md": {Data: []byte("---\nstatus: Draft\n---\n")}}
	manifest := FeatureManifest(LoadFeatureSpecs(features))
	root, command := newTree(Options{Workflows: []Workflow{NewWorkflow("w", "W", "wb merge")}, Features: func() ([]FeatureSpec, error) { return ParseFeatureManifest(manifest) }, Environment: func() Environment { return Environment{} }, Version: func() string { return "9.9.9" }})
	var out bytes.Buffer
	root.SetOut(&out)
	_ = command.Flags().Set("full", "true")
	_ = command.Flags().Set("format", "json")
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	var reference Export
	if err := json.Unmarshal(out.Bytes(), &reference); err != nil || reference.SchemaVersion != ExportSchemaVersion ||
		len(reference.FeatureSpecs) != 1 || reference.FeatureSpecs[0].Status != "Draft" || reference.WBVersion != "9.9.9" {
		t.Fatalf("export = %+v, err = %v", reference.FeatureSpecs, err)
	}
	sentinel := errors.New("refused")
	root.SetOut(refusalWriter{sentinel})
	if err := command.RunE(command, nil); !errors.Is(err, sentinel) {
		t.Fatalf("writer refusal = %v", err)
	}
	root, command = newTree(Options{Workflows: []Workflow{NewWorkflow("w", "W", "wb merge")}})
	out.Reset()
	root.SetOut(&out)
	_ = command.Flags().Set("format", "json")
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	var catalog Catalog
	_ = json.Unmarshal(out.Bytes(), &catalog)
	for _, entry := range catalog.Commands {
		wantWorkflows := entry.Path == "wb merge"
		if (len(entry.Workflows) == 1) != wantWorkflows || entry.DocsURL == "" {
			t.Fatalf("catalog entry = %+v", entry)
		}
	}
}

func TestValidateWorkflowsNamesEveryBrokenEntry(t *testing.T) {
	t.Parallel()
	root := docsTestTree()
	good := NewWorkflow("ship-it", "Ship it", "wb agent run", "wb merge")
	if problems := ValidateWorkflows(root, []Workflow{good}); problems != nil {
		t.Fatalf("valid registry problems = %v", problems)
	}
	broken := []Workflow{
		good,
		NewWorkflow("ship-it", "Again", "wb merge"),
		{ID: "Bad_ID", Title: " ", URL: WorkflowURL("Bad_ID")},
		{ID: "off-scheme", Title: "Off", Steps: []string{"wb internal", "wb gone"}, URL: "https://example.invalid/off-scheme"},
	}
	got := strings.Join(ValidateWorkflows(root, broken), "\n")
	for _, want := range []string{
		`workflow 1 ("ship-it"): duplicate id`,
		`workflow 2 ("Bad_ID"): id must be lower-case words joined by hyphens`,
		`workflow 2 ("Bad_ID"): empty title`,
		`workflow 2 ("Bad_ID"): no steps`,
		`workflow 3 ("off-scheme"): step "wb internal" is not a public command`,
		`workflow 3 ("off-scheme"): step "wb gone" is not a public command`,
		`workflow 3 ("off-scheme"): url "https://example.invalid/off-scheme" does not match https://sneat.dev/workbench/workflows/off-scheme/`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("problems lack %q:\n%s", want, got)
		}
	}
}

func TestFeatureManifestRoundTripsAndRefusesGarbage(t *testing.T) {
	t.Parallel()
	specs := []FeatureSpec{{ID: "a", Status: "Stable"}}
	manifest := FeatureManifest(specs)
	if got, err := ParseFeatureManifest(manifest); err != nil || !reflect.DeepEqual(got, specs) {
		t.Fatalf("round trip = %v, %v", got, err)
	}
	if !bytes.Contains(manifest, []byte(FeatureManifestGenerator)) || !bytes.Equal(manifest, FeatureManifest(specs)) {
		t.Fatalf("manifest = %s", manifest)
	}
	if got, err := ParseFeatureManifest(FeatureManifest(nil)); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty manifest = %v, %v", got, err)
	}
	if got, err := ParseFeatureManifest([]byte("{}")); err != nil || got == nil {
		t.Fatalf("manifest without features = %v, %v", got, err)
	}
	if _, err := ParseFeatureManifest([]byte("not json")); err == nil || !strings.Contains(err.Error(), "feature manifest") {
		t.Fatalf("garbage = %v", err)
	}
}

func TestLoadFeatureSpecsReadsEveryStatus(t *testing.T) {
	t.Parallel()
	specs := LoadFeatureSpecs(failingFS{fstest.MapFS{
		"b/README.md":        {Data: []byte("---\nformat: x\nstatus: Stable\n---\n**Status:** Draft\n")},
		"a/README.md":        {Data: []byte("# A\r\n**Status:** Approved\r\n")},
		"c/README.md":        {Data: []byte("---\nformat: x\n---\nno status\n")},
		"d/README.md":        {Data: []byte("unreadable")},
		"e/nested/README.md": {Data: []byte("**Status:** Draft")},
	}, "d/README.md"})
	want := []FeatureSpec{{ID: "a", Status: "Approved"}, {ID: "b", Status: "Stable"}, {ID: "c", Status: ""}}
	if !reflect.DeepEqual(specs, want) {
		t.Fatalf("specs = %+v", specs)
	}
	if got := LoadFeatureSpecs(nil); got == nil || len(got) != 0 {
		t.Fatalf("nil fs = %v", got)
	}
}

func TestHelpThemeFallsBackToStylesWithoutAnyEscape(t *testing.T) {
	t.Parallel()
	root, workflows := footerTree()
	colourful := colourfulStyles()
	var asked io.Writer
	resolved := false
	theme := HelpTheme{Styles: func() HelpStyles { resolved = true; return colourful }, Profile: func(w io.Writer) colorprofile.Profile { asked = w; return colorprofile.NoTTY }}
	out := &bytes.Buffer{}
	styles, profile := theme.StylesFor(out)
	if Styled(profile) || asked != out || resolved {
		t.Fatalf("profile = %v, asked = %v, styles resolved for plain help = %v", profile, asked, resolved)
	}
	// Rendered directly, not through a downsampling writer: the plain styles
	// themselves must carry no escape, whatever the theme holds.
	if footer := RenderHelpFooter(find(t, root, "wb agent run"), workflows, styles, Styled(profile)); strings.Contains(footer, "\x1b") || !strings.Contains(footer, "[wb agent run]") {
		t.Fatalf("plain footer = %q", footer)
	}
	theme.Profile = func(io.Writer) colorprofile.Profile { return colorprofile.ASCII }
	if styles, profile := theme.StylesFor(out); !Styled(profile) || styles.Command.Render("x") != colourful.Command.Render("x") {
		t.Fatal("a styled profile did not get the theme's own styles")
	}
}
