package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	commanddocs "github.com/sneat-dev/wb/docs/commands"
	"github.com/sneat-dev/wb/internal/buildinfo"
	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"
	"github.com/sneat-dev/wb/internal/quality"
	featurespecs "github.com/sneat-dev/wb/spec/features"
	"github.com/spf13/cobra"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"
)

// publicCommands returns root and every public command under it.
func publicCommands(root *cobra.Command) []*cobra.Command {
	commands := []*cobra.Command{root}
	cmdcatalog.VisitPublic(root, func(command *cobra.Command) { commands = append(commands, command) })
	return commands
}

// internalCommand reports, independently of cmdcatalog.IsPublic, whether
// command or an ancestor is hidden or is cobra's help or completion command.
func internalCommand(command *cobra.Command) bool {
	for current := command; current != nil; current = current.Parent() {
		if current.Hidden || current.Parent() != nil && (current.Name() == "help" || current.Name() == "completion") {
			return true
		}
	}
	return false
}

func everyCommand(root *cobra.Command) []*cobra.Command {
	commands := []*cobra.Command{root}
	for i := 0; i < len(commands); i++ {
		commands = append(commands, commands[i].Commands()...)
	}
	return commands
}

func TestEveryPublicCommandHasExactlyOneUniqueDocsURL(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	seen := map[string]string{}
	for _, command := range publicCommands(root) {
		url, ok := cmdcatalog.DocsURL(command)
		if !ok {
			t.Errorf("%s: public command has no docs URL", command.CommandPath())
			continue
		}
		want := cmdcatalog.DocsBaseURL
		if words := strings.Fields(command.CommandPath())[1:]; len(words) > 0 {
			want += strings.Join(words, "/") + "/"
		}
		if url != want {
			t.Errorf("%s: docs URL %q, want %q", command.CommandPath(), url, want)
		}
		if other, taken := seen[url]; taken {
			t.Errorf("%s and %s share docs URL %s", other, command.CommandPath(), url)
		}
		seen[url] = command.CommandPath()
	}
	if len(seen) < 200 {
		t.Fatalf("walked only %d public commands; the tree walk is broken", len(seen))
	}
	internal := 0
	for _, command := range everyCommand(root) {
		if internalCommand(command) {
			internal++
			if url, ok := cmdcatalog.DocsURL(command); ok {
				t.Errorf("%s: hidden or internal command has docs URL %s", command.CommandPath(), url)
			}
		}
	}
	if internal == 0 {
		t.Fatal("found no hidden or internal command; the negative half of the check is vacuous")
	}
}

// helpSections renders command's help with the production renderer and
// returns the text from the first footer section on, trailing spaces trimmed.
func helpOutput(t *testing.T, root, command *cobra.Command) string {
	t.Helper()
	var out bytes.Buffer
	root.SetOut(&out)
	if err := command.Help(); err != nil {
		t.Fatalf("%s: help: %v", command.CommandPath(), err)
	}
	return trimTrailingSpaces(out.String())
}

func trimTrailingSpaces(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	return strings.Join(lines, "\n")
}

var workflowURLLine = regexp.MustCompile(`^      (https://\S+)$`)

func TestEveryPublicCommandHelpEndsWithItsDocsSectionAndNothingElseDoes(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	installHelpRenderer(root)
	registry := map[string]cmdcatalog.Workflow{}
	for _, workflow := range commandWorkflows {
		registry[workflow.Title] = workflow
	}
	for _, command := range everyCommand(root) {
		help := helpOutput(t, root, command)
		url, _ := cmdcatalog.DocsURL(command)
		if internalCommand(command) {
			for _, heading := range []string{"\n  DOCS\n", "\n  SEE ALSO\n", "\n  WORKFLOWS\n"} {
				if strings.Contains(help, heading) {
					t.Errorf("%s: hidden or internal command help has %q", command.CommandPath(), heading)
				}
			}
			continue
		}
		wantEnd := "\n  DOCS\n\n    " + url + "\n\n"
		if !strings.HasSuffix(help, wantEnd) || strings.Count(help, "\n  DOCS\n") != 1 {
			t.Errorf("%s: help does not end with exactly one DOCS section for %s:\n%s", command.CommandPath(), url, help)
		}
		lines := strings.Split(help, "\n")
		for i, line := range lines {
			workflow, isTitle := registry[strings.TrimPrefix(line, "    ")]
			if !strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "     ") || !isTitle {
				continue
			}
			if i+2 >= len(lines) {
				t.Fatalf("%s: workflow %q is cut off", command.CommandPath(), workflow.ID)
			}
			match := workflowURLLine.FindStringSubmatch(lines[i+2])
			if match == nil || match[1] != workflow.URL || workflow.URL != cmdcatalog.WorkflowURL(workflow.ID) {
				t.Errorf("%s: workflow %q flow is not followed by its registry URL %s (got %q)", command.CommandPath(), workflow.ID, workflow.URL, lines[i+2])
			}
		}
	}
}

// The plain layout of the three sections, for a command that has all three.
const worktreeCreateHelpSectionsGolden = `
  WORKFLOWS

    Start a task in an isolated worktree and land it
      [wb worktree create] → wb task check → wb land
      https://sneat.dev/workbench/workflows/land-agent-work/

  SEE ALSO

    wb land             Validate, land, prove, and clean completed WB worktrees
    wb worktree end     Close a task: capture uncommitted work, seal a note, retire the worktrees, release the claim
    wb worktree land    Validate, land, prove, and clean completed WB worktrees
    wb worktree retire  Retire one finished task or branch: remove its worktrees and refs on landing evidence

  DOCS

    https://sneat.dev/workbench/commands/worktree/create/

`

func TestWorktreeCreateHelpSectionsMatchTheGoldenLayout(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"worktree", "create", "--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	help := trimTrailingSpaces(stdout.String())
	index := strings.Index(help, "\n  WORKFLOWS\n")
	if index < 0 {
		t.Fatalf("help has no WORKFLOWS section:\n%s", help)
	}
	if got := help[index:]; got != worktreeCreateHelpSectionsGolden {
		t.Fatalf("help sections differ from the golden layout:\n--- got\n%s\n--- want\n%s", got, worktreeCreateHelpSectionsGolden)
	}
	if strings.Contains(stdout.String(), "\x1b") {
		t.Fatal("redirected help carries escape sequences")
	}
}

func TestEveryHelpEntryPointEndsWithTheDocsSection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		args []string
		url  string
	}{
		{[]string{"--help"}, "https://sneat.dev/workbench/commands/"},
		{[]string{"-h"}, "https://sneat.dev/workbench/commands/"},
		{[]string{"help"}, "https://sneat.dev/workbench/commands/"},
		{[]string{"agent"}, "https://sneat.dev/workbench/commands/agent/"},
		{[]string{"agent", "run", "--help"}, "https://sneat.dev/workbench/commands/agent/run/"},
		{[]string{"help", "task", "check"}, "https://sneat.dev/workbench/commands/task/check/"},
		{[]string{"help", "check"}, "https://sneat.dev/workbench/commands/check/"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(test.args, &stdout, &stderr); code != exitOK {
			t.Fatalf("run(%q) exit = %d, stderr = %s", test.args, code, stderr.String())
		}
		if !strings.HasSuffix(trimTrailingSpaces(stdout.String()), "\n  DOCS\n\n    "+test.url+"\n\n") {
			t.Errorf("run(%q) does not end with DOCS %s:\n%s", test.args, test.url, stdout.String())
		}
	}
}

func TestNonHelpOutputCarriesNoHelpSections(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"version"},
		{"commands"},
		{"commands", "--search", "finish work", "--format", "json"},
		{"agent", "no-such-verb", "--bogus"},
		{"commands", "--full"},
	} {
		var stdout, stderr bytes.Buffer
		run(args, &stdout, &stderr)
		for _, stream := range []string{stdout.String(), stderr.String()} {
			for _, marker := range []string{"\n  DOCS\n", "\n  SEE ALSO\n", "\n  WORKFLOWS\n"} {
				if strings.Contains(stream, marker) {
					t.Errorf("run(%q) output carries %q:\n%s", args, marker, stream)
				}
			}
		}
	}
}

func TestCommandRelationsAndWorkflowsResolveToPublicCommands(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	if problems := cmdcatalog.ValidateRelations(root); len(problems) > 0 {
		t.Fatalf("relation problems:\n%s", strings.Join(problems, "\n"))
	}
	if problems := cmdcatalog.ValidateWorkflows(root, commandWorkflows); len(problems) > 0 {
		t.Fatalf("workflow problems:\n%s", strings.Join(problems, "\n"))
	}
	for _, group := range relatedCommandGroups {
		if len(group) < 2 {
			t.Fatalf("related group %v has fewer than two members", group)
		}
		for _, member := range group {
			command, _, err := root.Find(strings.Fields(member)[1:])
			if err != nil || command.CommandPath() != member {
				t.Fatalf("related group member %q does not resolve", member)
			}
			related := strings.Join(cmdcatalog.RelatedPaths(command), "\n")
			for _, other := range group {
				if other != member && !strings.Contains("\n"+related+"\n", "\n"+other+"\n") {
					t.Errorf("%s is not related to %s", member, other)
				}
			}
		}
	}
}

func TestApplyRelatedCommandGroupsSkipsUnresolvedMembersSoValidationNamesThem(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	applyRelatedCommandGroups(root, [][]string{{"wb pr create", "wb no-such-command"}, {"wb pr land", "wb pr"}})
	problems := strings.Join(cmdcatalog.ValidateRelations(root), "\n")
	if !strings.Contains(problems, `related command "wb no-such-command" does not exist`) {
		t.Fatalf("unresolved member not reported:\n%s", problems)
	}
}

func TestTheHelpProbeDiscardsItsErrors(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	discardFangError(&out, fang.Styles{}, errors.New("probe failed"))
	if out.Len() != 0 {
		t.Fatalf("the probe's error handler wrote %q", out.String())
	}
}

func TestCommandAtPathWalksCommandNames(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	if got := commandAtPath(root, "wb worktree create"); got == nil || got.CommandPath() != "wb worktree create" {
		t.Fatalf("wb worktree create = %v", got)
	}
	for _, path := range []string{"", "git worktree", "wb worktree no-such-command"} {
		if got := commandAtPath(root, path); got != nil {
			t.Errorf("%q resolved to %s", path, got.CommandPath())
		}
	}
}

// TestFullExportNamesTheBuildAndEachPagesHeadings checks the export's
// wb_version is this build's and that every page's titles are its own
// headings: the English titles, or a translation's own, whatever
// translations exist (none is fine).
func TestFullExportNamesTheBuildAndEachPagesHeadings(t *testing.T) {
	t.Parallel()
	var reference cmdcatalog.Export
	if err := json.Unmarshal(fullExport(t), &reference); err != nil {
		t.Fatal(err)
	}
	if reference.WBVersion != buildinfo.Version() || reference.WBVersion == "" {
		t.Fatalf("wb_version = %q, want this build's %q", reference.WBVersion, buildinfo.Version())
	}
	for _, entry := range reference.Commands {
		for language, content := range entry.Content {
			relative := strings.TrimPrefix(content.File, cmdcatalog.ContentRoot+"/")
			data, err := commanddocs.FS.ReadFile(relative)
			if err != nil {
				t.Fatal(err)
			}
			page := cmdcatalog.ParseContentFile(relative, data)
			if !reflect.DeepEqual(content.Titles, page.Titles) || len(content.Titles) != len(cmdcatalog.ContentSections) {
				t.Errorf("%s %s titles = %v, page headings %v", entry.Path, language, content.Titles, page.Titles)
			}
			for _, section := range cmdcatalog.ContentSections {
				if language == cmdcatalog.DefaultContentLanguage && content.Titles[section.ID] != section.Title {
					t.Errorf("%s en title %q = %q", entry.Path, section.ID, content.Titles[section.ID])
				}
			}
		}
	}
}

// TestCheckInvocationOnTheProductionTree runs the page lint's invocation
// check on wb's real command tree, whose root is runnable: Cobra refuses an
// unknown word there, so the lint must too.
func TestCheckInvocationOnTheProductionTree(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	policy := commandFlagPolicy()
	check := func(line string) string {
		invocations := cmdcatalog.Invocations("```sh\n" + line + "\n```")
		if len(invocations) != 1 {
			t.Fatalf("%q extracted %q", line, invocations)
		}
		return cmdcatalog.CheckInvocation(root, invocations[0], policy)
	}
	for line, want := range map[string]string{
		"wb definitely-not-a-command":             `unknown command "definitely-not-a-command" for "wb"`,
		"wb\tcommands --bogus":                    "wb commands does not accept --bogus",
		`wb commands --search "#example" --bogus`: "wb commands does not accept --bogus",
		"wb worktree definitely-not-a-subcommand": `"definitely-not-a-subcommand" is not a subcommand of wb worktree`,
		// A placeholder stands for an argument at a leaf, so flags are
		// still checked after it.
		"wb worktree create <task> --bogus": "wb worktree create does not accept --bogus",
		// Wrapper options are not the command: the invocation starts at wb.
		"sudo -u nobody wb definitely-not-a-command": `unknown command "definitely-not-a-command" for "wb"`,
		"env -u NAME wb definitely-not-a-command":    `unknown command "definitely-not-a-command" for "wb"`,
		"env NAME=x wb definitely-not-a-command":     `unknown command "definitely-not-a-command" for "wb"`,
		// A wrapped command naming wb twice is ambiguous; the lint fails
		// closed rather than guess which wb the wrapper runs.
		"env -u wb -- wb commands --bogus": cmdcatalog.InvocationAmbiguous + ": `env -u wb -- wb commands --bogus`",
		"env -u wb wb version":             cmdcatalog.InvocationAmbiguous + ": `env -u wb wb version`",
		// A -- in a flag's value position is that value, quoted or not, as
		// pflag reads it; only a -- in flag position ends the options.
		`wb commands --search "--" --bogus`: "wb commands does not accept --bogus",
		"wb commands --search -- --bogus":   "wb commands does not accept --bogus",
	} {
		if problem := check(line); !strings.Contains(problem, want) {
			t.Errorf("%q: %q, want %q", line, problem, want)
		}
	}
	for _, line := range []string{
		`wb commands --search "#example" --format json`,
		"wb <command> --help",
		"wb worktree create <task> <owner/repository>",
		"WB_NON_INTERACTIVE=1 wb version",
		"wb commands --format json -- --not-a-flag",
	} {
		if problem := check(line); problem != "" {
			t.Errorf("%q: %q, want valid", line, problem)
		}
	}
}

func TestCommandPagesMatchTheCommandTree(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	pending, err := quality.ParseCommandDocsPending(filepath.Join("..", "..", filepath.FromSlash(quality.CommandDocsPendingPath)))
	if err != nil {
		t.Fatal(err)
	}
	report := cmdcatalog.LintContent(root, commanddocs.FS, pending, commandFlagPolicy())
	for _, stale := range report.Stale {
		t.Logf("stale translation (reported, not failing): %s", stale)
	}
	if len(report.Errors) > 0 {
		t.Fatalf("%d command page problem(s):\n%s\nA new or renamed command ships with docs/commands/<word>/…/index.en.md; see spec/features/modern-cli-help-discovery.",
			len(report.Errors), strings.Join(report.Errors, "\n"))
	}
}

func fullExport(t *testing.T) []byte {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"commands", "--format", "json", "--full"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("export exit = %d, stderr = %s", code, stderr.String())
	}
	return stdout.Bytes()
}

func TestFullExportCoversEveryCatalogEntryAndIsByteStable(t *testing.T) {
	t.Parallel()
	first, second := fullExport(t), fullExport(t)
	if !bytes.Equal(first, second) {
		t.Fatal("two exports in one process differ")
	}
	var reference cmdcatalog.Export
	if err := json.Unmarshal(first, &reference); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"commands", "--format", "json"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("catalog exit = %d", code)
	}
	var catalog commandCatalog
	if err := json.Unmarshal(stdout.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	exported := map[string]cmdcatalog.ExportEntry{}
	for _, entry := range reference.Commands {
		exported[entry.Path] = entry
	}
	if len(exported) != len(catalog.Commands)+1 || exported["wb"].DocsURL != cmdcatalog.DocsBaseURL {
		t.Fatalf("export has %d commands, want the %d catalog entries plus the root", len(exported), len(catalog.Commands))
	}
	for _, entry := range catalog.Commands {
		if exported[entry.Path].DocsURL != entry.DocsURL || entry.DocsURL == "" {
			t.Errorf("%s: export docs_url %q, catalog %q", entry.Path, exported[entry.Path].DocsURL, entry.DocsURL)
		}
	}
	if reference.SchemaVersion != cmdcatalog.ExportSchemaVersion || len(reference.Workflows) != len(commandWorkflows) || len(reference.FeatureSpecs) == 0 {
		t.Fatalf("export header = %+v", reference.SchemaVersion)
	}
	// Content follows the committed pages, whatever their state: a pending
	// command exports none, any other exports its English page, and a
	// translation is stale exactly when its source digest is not the English
	// page's digest. Fixtures in cmdcatalog cover the stale and pending cases.
	pending, err := quality.ParseCommandDocsPending(filepath.Join("..", "..", filepath.FromSlash(quality.CommandDocsPendingPath)))
	if err != nil {
		t.Fatal(err)
	}
	isPending := pending
	for path, entry := range exported {
		english := entry.Content[cmdcatalog.DefaultContentLanguage]
		if isPending[path] != (entry.Content == nil) || (!isPending[path] && english == nil) {
			t.Errorf("%s: pending = %v, content = %+v", path, isPending[path], entry.Content)
			continue
		}
		for language, page := range entry.Content {
			if language != cmdcatalog.DefaultContentLanguage && page.Stale != (page.SourceDigest != english.SourceDigest) {
				t.Errorf("%s: %s translation stale = %v with source digest %s against English %s", path, language, page.Stale, page.SourceDigest, english.SourceDigest)
			}
		}
	}
	home, _ := os.UserHomeDir()
	workDir, _ := os.Getwd()
	hostname, _ := os.Hostname()
	for _, machineValue := range []string{home, workDir, hostname} {
		if len(machineValue) > 3 && bytes.Contains(first, []byte(machineValue)) {
			t.Errorf("export contains the machine-specific value %q", machineValue)
		}
	}
	if !bytes.Contains(first, []byte(`"default": "~/projects"`)) {
		t.Error("the --projects-root default is not normalised to ~/projects")
	}
}

// depsPolicyCheckExportGolden pins the export entry of one deep command. A
// deliberate change to this command's flags or text updates the golden in the
// same change.
const depsPolicyCheckExportGolden = "testdata/export_deps_policy_check.golden.json"

// TestFullExportIgnoresProjectsRootOverridesAndWindowsHomes exports under
// three environments that change the runtime --projects-root default and
// requires identical bytes. It sets the environment, so it is serial.
func TestFullExportIgnoresProjectsRootOverridesAndWindowsHomes(t *testing.T) {
	var exports [][]byte
	for _, env := range []map[string]string{
		{"HOME": t.TempDir(), "WB_PROJECTS_ROOT": ""},
		{"HOME": t.TempDir(), "WB_PROJECTS_ROOT": "/mnt/builds"},
		{"HOME": `C:\Users\ada`, "WB_PROJECTS_ROOT": `D:\src`},
	} {
		for key, value := range env {
			t.Setenv(key, value)
		}
		if root := newRootCmdFor(&invocation{}); env["WB_PROJECTS_ROOT"] != "" &&
			root.PersistentFlags().Lookup("projects-root").DefValue != env["WB_PROJECTS_ROOT"] {
			t.Fatalf("WB_PROJECTS_ROOT=%s did not change the runtime default", env["WB_PROJECTS_ROOT"])
		}
		exports = append(exports, fullExport(t))
	}
	for i, export := range exports[1:] {
		if !bytes.Equal(export, exports[0]) {
			t.Errorf("export %d differs from the export under a plain home", i+1)
		}
	}
	for _, leaked := range []string{"/mnt/builds", `D:\\src`, "Users"} {
		if bytes.Contains(exports[2], []byte(leaked)) {
			t.Errorf("export carries %q", leaked)
		}
	}
}

// exportDenylist names real machines that examples once used; the public
// reference uses generic names (build-host, laptop) instead.
var exportDenylist = regexp.MustCompile(`(?i)hetzner|\bvm1\b|studio-mac|/Users/[a-z]|/home/[a-z]|C:\\\\Users\\\\[a-z]`)

// exampleActor finds the actor an example passes to --actor.
var exampleActor = regexp.MustCompile(`--actor[ =]("?)([^\s"]+)`)

// TestFullExportNamesNoRealPeopleOrMachines scans the whole public reference
// for a home path, this machine's name, a real machine from the denylist, and
// an --actor in an example that is not a generic one.
func TestFullExportNamesNoRealPeopleOrMachines(t *testing.T) {
	t.Parallel()
	export := fullExport(t)
	if match := exportDenylist.Find(export); match != nil {
		t.Errorf("export names %q; use a generic name such as build-host or laptop", match)
	}
	if hostname, err := os.Hostname(); err == nil && len(hostname) > 3 && bytes.Contains(bytes.ToLower(export), []byte(strings.ToLower(hostname))) {
		t.Errorf("export contains this machine's name %q", hostname)
	}
	var reference cmdcatalog.Export
	if err := json.Unmarshal(export, &reference); err != nil {
		t.Fatal(err)
	}
	generic := map[string]bool{"dev": true, "operator": true}
	for _, entry := range reference.Commands {
		for _, match := range exampleActor.FindAllStringSubmatch(entry.ExampleBlock, -1) {
			if actor := match[2]; !generic[actor] && !strings.HasPrefix(actor, "<") && !strings.HasPrefix(actor, "$") {
				t.Errorf("%s: example actor %q is not generic (dev, operator, <placeholder> or $VAR)", entry.Path, actor)
			}
		}
	}
}

func TestExportScanPatternsCatchRealNames(t *testing.T) {
	t.Parallel()
	for _, text := range []string{`--to hetzner-vm1`, `ssh vm1 wb`, `--machine studio-mac`, `"/Users/ada/x"`, `"/home/ada"`, `"C:\\Users\\ada"`} {
		if !exportDenylist.MatchString(text) {
			t.Errorf("denylist misses %s", text)
		}
	}
	for _, text := range []string{`--to build-host`, `vm10`, `/home is a symlink`} {
		if exportDenylist.MatchString(text) {
			t.Errorf("denylist flags %s", text)
		}
	}
	if match := exampleActor.FindStringSubmatch(`--actor "alex" --reason x`); match == nil || match[2] != "alex" {
		t.Errorf("actor match = %q", match)
	}
}

func TestFullExportEntryOfADeepCommandMatchesTheGolden(t *testing.T) {
	t.Parallel()
	var reference struct {
		Commands []json.RawMessage `json:"commands"`
	}
	if err := json.Unmarshal(fullExport(t), &reference); err != nil {
		t.Fatal(err)
	}
	for _, raw := range reference.Commands {
		var entry struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &entry)
		if entry.Path != "wb deps policy check" {
			continue
		}
		// Its page is not part of the golden: documenting the command must
		// not fail this test. Content is covered against the committed pages.
		var full cmdcatalog.ExportEntry
		if err := json.Unmarshal(raw, &full); err != nil {
			t.Fatal(err)
		}
		full.Content = nil
		indented, err := json.MarshalIndent(full, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(depsPolicyCheckExportGolden)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(indented) + "\n"; got != string(want) {
			t.Fatalf("export entry differs from %s:\n--- got\n%s\n--- want\n%s", depsPolicyCheckExportGolden, got, want)
		}
		return
	}
	t.Fatal("wb deps policy check is missing from the export")
}

func TestHelpStylesFollowFangsResolvedScheme(t *testing.T) {
	t.Parallel()
	lightScheme := fang.DefaultColorScheme(lipgloss.LightDark(false))
	darkScheme := fang.DefaultColorScheme(lipgloss.LightDark(true))
	light, dark := fangHelpStyles(lightScheme), fangHelpStyles(darkScheme)
	if light.Command.GetForeground() == dark.Command.GetForeground() {
		t.Fatal("light and dark command colours are the same")
	}
	if light.Command.GetForeground() == light.Description.GetForeground() {
		t.Fatal("command paths and descriptions share a colour")
	}
	// Fang hands its scheme function its own light/dark answer; the sections
	// use the scheme recorded from it rather than asking the terminal again.
	helpRender.Lock()
	t.Cleanup(helpRender.Unlock)
	fangScheme = nil
	if returned := recordFangScheme(lipgloss.LightDark(true)); fangScheme == nil || !reflect.DeepEqual(*fangScheme, returned) || !reflect.DeepEqual(returned, darkScheme) {
		t.Fatalf("recorded scheme = %v, returned %v", fangScheme, returned)
	}
}

// TestHelpSectionsMakeFangsStylingDecision renders real help through Fang's
// renderer and the sections together, in each colour mode, and requires the
// two parts to agree. It sets the environment both read, so it is serial.
func TestHelpSectionsMakeFangsStylingDecision(t *testing.T) {
	for _, mode := range []struct {
		name   string
		env    map[string]string
		styled bool
	}{
		{"pipe", map[string]string{}, false},
		{"forced colour on a pipe", map[string]string{"CLICOLOR_FORCE": "1"}, true},
		{"forced TTY", map[string]string{"TTY_FORCE": "1"}, true},
		{"NO_COLOR on a pipe", map[string]string{"NO_COLOR": "1"}, false},
		{"NO_COLOR on a forced TTY", map[string]string{"NO_COLOR": "1", "TTY_FORCE": "1"}, true},
		{"TERM=dumb", map[string]string{"TERM": "dumb", "TTY_FORCE": "1"}, false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, key := range []string{"CLICOLOR", "CLICOLOR_FORCE", "TTY_FORCE", "NO_COLOR", "COLORTERM"} {
				t.Setenv(key, mode.env[key])
			}
			term := mode.env["TERM"]
			if term == "" {
				term = "xterm-256color"
			}
			t.Setenv("TERM", term)
			root := newRootCmdFor(&invocation{})
			installHelpRenderer(root)
			command, _, _ := root.Find([]string{"worktree", "create"})
			help := helpOutput(t, root, command)
			heading := strings.Index(help, "WORKFLOWS")
			if heading < 0 {
				t.Fatalf("no WORKFLOWS section:\n%s", help)
			}
			split := strings.LastIndex(help[:heading], "\n")
			fangPart, sections := help[:split], help[split:]
			if got := strings.Contains(fangPart, "\x1b"); got != mode.styled {
				t.Fatalf("Fang's part styled = %v, want %v", got, mode.styled)
			}
			if got := strings.Contains(sections, "\x1b"); got != mode.styled {
				t.Fatalf("the sections styled = %v, want %v, as Fang's part:\n%q", got, mode.styled, sections)
			}
			if strings.Contains(sections, "[wb worktree create]") == mode.styled {
				t.Fatalf("current-step marker does not follow the styling:\n%s", sections)
			}
			if colour := regexp.MustCompile(`\x1b\[[0-9;]*3[0-9;]*m`); mode.env["NO_COLOR"] != "" &&
				(colour.MatchString(fangPart) || colour.MatchString(sections)) {
				t.Fatalf("NO_COLOR help carries colour:\n%q", help)
			}
		})
	}
}

// TestWorkflowIDsMatchTheWebsitesPageMap pins the workflow registry to the
// workflow entries of sneat-dev/workbench-web src/data/pages.json, whose
// skeleton check fails when an exported workflow has no entry, an entry has no
// workflow, or the titles or URLs differ. wb owns the titles; change both
// repositories in the same round.
func TestWorkflowIDsMatchTheWebsitesPageMap(t *testing.T) {
	t.Parallel()
	pageMap := map[string]string{
		"batch-through-integration": "Batch agent work to main through integration lanes",
		"clean-up-safely":           "Clean up branches and worktrees safely",
		"delegate-to-cheaper-model": "Hand a bounded task to a cheaper model and accept it safely",
		"dependency-waves":          "Upgrade a dependency across repositories",
		"find-the-right-command":    "Find the right command without reading help trees",
		"land-agent-work":           "Start a task in an isolated worktree and land it",
		"park-and-resume":           "Park a session or move it to another machine",
	}
	got := map[string][2]string{}
	for _, workflow := range commandWorkflows {
		got[workflow.ID] = [2]string{workflow.Title, workflow.URL}
	}
	want := map[string][2]string{}
	for id, title := range pageMap {
		want[id] = [2]string{title, "https://sneat.dev/workbench/workflows/" + id + "/"}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("workflow titles and URLs = %v, want the page map's %v", got, want)
	}
}

var updateFeatureManifest = flag.Bool("update-feature-manifest", false, "rewrite spec/features/manifest.json from the feature READMEs")

// TestFeatureSpecManifestIsFresh keeps the embedded feature manifest equal to
// what spec/features/<id>/README.md declares. It runs in the focused contract
// job, so a status change to a README fails there until the manifest follows.
func TestFeatureSpecManifestIsFresh(t *testing.T) {
	featuresDir := filepath.Join("..", "..", "spec", "features")
	want := cmdcatalog.FeatureManifest(cmdcatalog.LoadFeatureSpecs(os.DirFS(featuresDir)))
	if *updateFeatureManifest {
		if err := os.WriteFile(filepath.Join(featuresDir, "manifest.json"), want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(featurespecs.Manifest, want) {
		t.Fatalf("spec/features/manifest.json is stale; regenerate it with:\n  %s", cmdcatalog.FeatureManifestGenerator)
	}
	specs, err := embeddedFeatureSpecs()
	if err != nil || len(specs) == 0 {
		t.Fatalf("embedded manifest = %d specs, err = %v", len(specs), err)
	}
}

func TestAWrongFullExportCombinationIsAUsageError(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"commands", "--full"},
		{"commands", "--full", "--format", "text"},
		{"commands", "--full", "--format", "json", "--search", "x"},
		{"commands", "--full", "--format", "json", "--search="},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != exitUsage || stdout.Len() != 0 ||
			!strings.Contains(stderr.String(), "--full needs --format json and does not combine with --search") {
			t.Errorf("wb %s: exit %d, stdout %q, stderr %q", strings.Join(args, " "), code, stdout.String(), stderr.String())
		}
	}
}

// TestRootHelpIsTheBaseHelpPlusTheDocsSection pins `wb --help` to the text
// (byte for byte up to trailing spaces) the release before the reference
// sections printed (testdata, captured from
// that build, with the machine's --projects-root default replaced by a
// placeholder), followed by the root's DOCS section and nothing else. Resolving
// related commands once merged persistent flags into every command it walked,
// and the command list grew [--flags] suffixes.
func TestRootHelpIsTheBaseHelpPlusTheDocsSection(t *testing.T) {
	t.Parallel()
	base, err := os.ReadFile(filepath.Join("testdata", "root_help_base.golden"))
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("wb --help exit %d: %s", code, stderr.String())
	}
	// The golden is stored without trailing spaces or a final blank line,
	// which the repository's whitespace check refuses; compare likewise.
	docs := "\n  DOCS\n\n    " + cmdcatalog.DocsBaseURL + "\n\n"
	// The --projects-root default is this machine's; the golden holds a
	// placeholder in its place.
	projectsRoot := newRootCmdFor(&invocation{}).PersistentFlags().Lookup("projects-root").DefValue
	if got := trimTrailingSpaces(strings.Replace(stdout.String(), "("+projectsRoot+")", "(<projects-root default>)", 1)); got != string(base)+docs {
		t.Fatalf("wb --help is not the base help plus DOCS:\n%s", got)
	}
}

// TestCIAnnotatesStaleTranslations keeps the coverage job's step that turns
// each stale translation in the full export into a non-failing ::warning::.
func TestCIAnnotatesStaleTranslations(t *testing.T) {
	t.Parallel()
	workflow, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "go-ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: Annotate stale command-page translations", "commands --format json --full --non-interactive", "select(.value.stale)", "::warning file=\\(.value.file)::", "|| true"} {
		if !bytes.Contains(workflow, []byte(want)) {
			t.Errorf("go-ci.yml lacks %q", want)
		}
	}
}

func TestReadmeLinksTheWorkbenchSiteAndTheCommandReference(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	links := markdownLinkDestinations(readme)
	for _, url := range []string{"https://sneat.dev/workbench/", cmdcatalog.DocsBaseURL} {
		if !links[url] {
			t.Errorf("README.md does not link %s", url)
		}
	}
}

// markdownLinkDestinations returns the destinations of the links Markdown
// renders in source: inline, reference and autolinks. A URL in a comment,
// in code or in plain text is no link.
func markdownLinkDestinations(source []byte) map[string]bool {
	links := map[string]bool{}
	document := goldmark.DefaultParser().Parse(gmtext.NewReader(source))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch link := node.(type) {
		case *ast.Link:
			links[string(link.Destination)] = true
		case *ast.AutoLink:
			links[string(link.URL(source))] = true
		}
		return ast.WalkContinue, nil
	})
	return links
}

func TestMarkdownLinkDestinationsCountOnlyRenderedLinks(t *testing.T) {
	t.Parallel()
	source := []byte("[a](https://a.example/) and <https://b.example/> and [c][ref].\n\n" +
		"[ref]: https://c.example/\n\n" +
		"<!-- [d](https://d.example/) -->\n\n" +
		"`[e](https://e.example/)` and https://f.example/\n\n" +
		"```\n[g](https://g.example/)\n```\n")
	want := map[string]bool{"https://a.example/": true, "https://b.example/": true, "https://c.example/": true}
	if got := markdownLinkDestinations(source); !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
}
