package cmdcatalog

import (
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// ExportSchemaVersion versions the full command export. Bump it when a field
// changes meaning or disappears; adding a field is compatible.
// specscore: feature/modern-cli-help-discovery#req:command-reference-export
const ExportSchemaVersion = 1

// ExportKind names the document `wb commands --format json --full` emits.
const ExportKind = "wb-command-reference"

// Export is the full, machine-independent command reference the website
// generator consumes: one entry per public command, the root included.
type Export struct {
	SchemaVersion   int              `json:"schema_version"`
	Kind            string           `json:"kind"`
	WBVersion       string           `json:"wb_version"`
	DocsBaseURL     string           `json:"docs_base_url"`
	DefaultLanguage string           `json:"default_language"`
	Sections        []ContentSection `json:"sections"`
	Workflows       []Workflow       `json:"workflows"`
	FeatureSpecs    []FeatureSpec    `json:"feature_specs"`
	Commands        []ExportEntry    `json:"commands"`
}

// ExportInputs are the parts of the export that do not come from the command
// tree.
type ExportInputs struct {
	Policy      FlagPolicy
	Content     ContentSet
	Workflows   []Workflow
	Features    []FeatureSpec
	Environment Environment
	// Version is the wb build that produced the export, fixed per build.
	Version string
}

// ExportEntry is one public command.
type ExportEntry struct {
	Path           string                    `json:"path"`
	Name           string                    `json:"name"`
	Parent         string                    `json:"parent"`
	Aliases        []string                  `json:"aliases"`
	Group          string                    `json:"group"`
	Summary        string                    `json:"summary"`
	Long           string                    `json:"long"`
	Usage          string                    `json:"usage"`
	Flags          []ExportFlag              `json:"flags"`
	Examples       []string                  `json:"examples"`
	ExampleBlock   string                    `json:"example_block"`
	Runnable       bool                      `json:"runnable"`
	HasSubcommands bool                      `json:"has_subcommands"`
	Subcommands    []string                  `json:"subcommands"`
	Related        []string                  `json:"related"`
	Workflows      []string                  `json:"workflows"`
	DiscoveryTerms []string                  `json:"discovery_terms"`
	DocsURL        string                    `json:"docs_url"`
	Content        map[string]*ExportContent `json:"content"`
}

// ExportFlag is one flag a command accepts.
type ExportFlag struct {
	Name      string `json:"name"`
	Shorthand string `json:"shorthand"`
	Type      string `json:"type"`
	Default   string `json:"default"`
	Usage     string `json:"usage"`
	Inherited bool   `json:"inherited"`
}

// ExportContent is a command page in one language. English carries its own
// digest; a translation carries the English digest it was made from and is
// stale when that no longer matches.
type ExportContent struct {
	File         string            `json:"file"`
	Stale        bool              `json:"stale"`
	SourceDigest string            `json:"source_digest"`
	Titles       map[string]string `json:"titles"`
	Sections     map[string]string `json:"sections"`
}

// Environment holds the machine-specific value a flag default can expand
// from: the home directory (for example --projects-root defaults to
// <home>/projects). The export writes it as ~, so the document is
// byte-identical on every machine and from every working directory.
type Environment struct {
	Home string
}

// CurrentEnvironment reads this process's home directory.
func CurrentEnvironment() Environment {
	home, _ := os.UserHomeDir()
	return Environment{Home: home}
}

// Normalise rewrites a flag default that is the home directory, or a path
// under it, to start with ~. Windows paths compare with either separator and
// come out with forward slashes. Anything else, including text that merely
// contains the home path, is returned unchanged.
func (environment Environment) Normalise(value string) string {
	home := strings.TrimRight(slashed(environment.Home), "/")
	if home == "" {
		return value
	}
	path := slashed(value)
	if path == home {
		return "~"
	}
	if rest, found := strings.CutPrefix(path, home+"/"); found {
		return "~/" + rest
	}
	return value
}

// slashed writes a path with forward slashes whatever the host: a Windows
// home (C:\Users\ada) must normalise the same on any machine.
func slashed(path string) string { return strings.ReplaceAll(path, `\`, "/") }

// DeclaredDefaultAnnotation is the flag annotation holding the default as
// declared, when the runtime default is resolved from the machine or the
// environment (--projects-root: ~/projects, or WB_PROJECTS_ROOT when set).
const DeclaredDefaultAnnotation = "wb.dev/declared-default"

// DeclareDefault records declared as flag's documented default, so the export
// publishes it in place of the value this process resolved.
func DeclareDefault(flag *pflag.Flag, declared string) {
	if flag.Annotations == nil {
		flag.Annotations = map[string][]string{}
	}
	flag.Annotations[DeclaredDefaultAnnotation] = []string{declared}
}

// exportedDefault is flag's declared default when it has one, else its
// runtime default normalised against the home directory.
// specscore: feature/modern-cli-help-discovery#req:command-reference-export
func exportedDefault(flag *pflag.Flag, environment Environment) string {
	if declared := flag.Annotations[DeclaredDefaultAnnotation]; len(declared) == 1 {
		return declared[0]
	}
	return environment.Normalise(flag.DefValue)
}

// BuildExport assembles the full export of root's public commands, sorted by
// path (the root, then a depth-first walk of cobra's name-sorted children,
// which is path order), and the workflow registry, sorted by id.
func BuildExport(root *cobra.Command, inputs ExportInputs) Export {
	related := relatedIndex(root)
	commands := []*cobra.Command{root}
	VisitPublic(root, func(command *cobra.Command) { commands = append(commands, command) })
	entries := make([]ExportEntry, 0, len(commands))
	for _, command := range commands {
		entry := exportEntry(command, inputs.Policy, inputs.Content, inputs.Environment, related)
		entry.Workflows = workflowIDs(inputs.Workflows, entry.Path)
		entries = append(entries, entry)
	}
	workflows := append([]Workflow{}, inputs.Workflows...)
	sort.SliceStable(workflows, func(i, j int) bool { return workflows[i].ID < workflows[j].ID })
	return Export{
		SchemaVersion:   ExportSchemaVersion,
		Kind:            ExportKind,
		WBVersion:       inputs.Version,
		DocsBaseURL:     DocsBaseURL,
		DefaultLanguage: DefaultContentLanguage,
		Sections:        append([]ContentSection(nil), ContentSections...),
		Workflows:       workflows,
		FeatureSpecs:    nonNilSpecs(inputs.Features),
		Commands:        entries,
	}
}

func exportEntry(command *cobra.Command, policy FlagPolicy, content ContentSet, environment Environment, related map[string][]string) ExportEntry {
	url, _ := DocsURL(command)
	parent := ""
	if command.Parent() != nil {
		parent = command.Parent().CommandPath()
	}
	subcommands := []string{}
	for _, child := range command.Commands() {
		if IsPublic(child) {
			subcommands = append(subcommands, child.CommandPath())
		}
	}
	sort.Strings(subcommands)
	flags := []ExportFlag{}
	for _, documented := range policy.AcceptedFlags(command) {
		flags = append(flags, ExportFlag{
			Name:      documented.Flag.Name,
			Shorthand: documented.Flag.Shorthand,
			Type:      documented.Flag.Value.Type(),
			Default:   exportedDefault(documented.Flag, environment),
			Usage:     documented.Flag.Usage,
			Inherited: documented.Inherited,
		})
	}
	return ExportEntry{
		Path:           command.CommandPath(),
		Name:           command.Name(),
		Parent:         parent,
		Aliases:        nonNil(append([]string(nil), command.Aliases...)),
		Group:          commandGroupTitle(command),
		Summary:        command.Short,
		Long:           command.Long,
		Usage:          command.UseLine(),
		Flags:          flags,
		Examples:       nonNil(catalogExamples(command.Example)),
		ExampleBlock:   command.Example,
		Runnable:       command.Runnable(),
		HasSubcommands: len(subcommands) > 0,
		Subcommands:    subcommands,
		Related:        nonNil(related[command.CommandPath()]),
		DiscoveryTerms: nonNil(strings.Fields(command.Annotations[DiscoveryTermsAnnotation])),
		DocsURL:        url,
		Content:        exportContent(content.Pages[ContentDir(command.CommandPath())]),
	}
}

// exportContent renders a command's pages, or nil (JSON null) when it has no
// English page yet.
// specscore: feature/modern-cli-help-discovery#req:translation-freshness
func exportContent(languages map[string]ContentFile) map[string]*ExportContent {
	english, ok := languages[DefaultContentLanguage]
	if !ok {
		return nil
	}
	digest := ContentDigest(english.Sections)
	out := map[string]*ExportContent{}
	for language, file := range languages {
		if file.Language != language {
			continue
		}
		entry := &ExportContent{File: file.RepoPath(), SourceDigest: digest, Titles: map[string]string{}, Sections: map[string]string{}}
		if language != DefaultContentLanguage {
			entry.SourceDigest = file.SourceDigest
			entry.Stale = file.SourceDigest != digest
		}
		for _, section := range ContentSections {
			entry.Titles[section.ID] = file.Titles[section.ID]
			entry.Sections[section.ID] = file.Sections[section.ID]
		}
		out[language] = entry
	}
	return out
}

func nonNilSpecs(specs []FeatureSpec) []FeatureSpec {
	if specs == nil {
		return []FeatureSpec{}
	}
	return specs
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
