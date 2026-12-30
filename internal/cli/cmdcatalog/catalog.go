package cmdcatalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/spf13/cobra"
)

const DiscoveryTermsAnnotation = "wb.dev/discovery-terms"

type Catalog struct {
	SchemaVersion int     `json:"schema_version"`
	Query         string  `json:"query,omitempty"`
	Commands      []Entry `json:"commands"`
}

type Entry struct {
	Path           string   `json:"path"`
	Summary        string   `json:"summary"`
	Aliases        []string `json:"aliases,omitempty"`
	Examples       []string `json:"examples,omitempty"`
	DiscoveryTerms []string `json:"discovery_terms,omitempty"`
	Group          string   `json:"group,omitempty"`
	Runnable       bool     `json:"runnable"`
	HasSubcommands bool     `json:"has_subcommands"`
	Related        []string `json:"related,omitempty"`
	Workflows      []string `json:"workflows,omitempty"`
	DocsURL        string   `json:"docs_url"`
	score          int
}

// Options wires the catalog to the parts of WB it does not own: the
// persistent-flag policy, the embedded command pages and the environment the
// export normalises away.
type Options struct {
	Policy FlagPolicy
	// Workflows is the workflow registry.
	Workflows []Workflow
	// Content holds the command pages, rooted at ContentRoot. Nil means none.
	Content fs.FS
	// Features returns the feature specifications the export lists, read
	// only for --full (see ParseFeatureManifest). Nil means none.
	Features func() ([]FeatureSpec, error)
	// Environment returns the home directory flag defaults are normalised
	// against. Nil reads the current process.
	Environment func() Environment
	// Version returns the wb build the export names as wb_version. Nil names
	// none.
	Version func() string
}

// NewCommands returns `wb commands` with no flag policy and no pages.
func NewCommands() *cobra.Command { return NewCommandsWith(Options{}) }

// NewCommandsWith returns `wb commands` wired to options.
func NewCommandsWith(options Options) *cobra.Command {
	if options.Environment == nil {
		options.Environment = CurrentEnvironment
	}
	if options.Version == nil {
		options.Version = func() string { return "" }
	}
	var search, format string
	var full bool
	var limit int
	command := &cobra.Command{
		Use:   "commands",
		Short: "Search WB commands by intent or emit the machine-readable catalog",
		Long: `Search every public WB command without recursively opening help pages.

The JSON catalog is designed for cold AI agents and adapters. It includes exact
paths, aliases, examples, discovery terms, grouping, and whether a command is
runnable even when it also owns subcommands. Search requires every query word
to match and ranks the most specific intent first. Every entry carries its
docs_url, the command's reference page. --limit keeps only the best matches of
a search. A text search that matches nothing says so on stderr and exits 0.

--full emits the complete command reference instead: every public command,
the root included, with usage, long description, accepted flags (type,
default, inherited), examples, subcommands, related commands, docs_url and
the hand-written page content per language from docs/commands. It is sorted,
versioned by schema_version and byte-identical on every machine.`,
		Example: `# Find how to finish and land agent work
wb commands --search "finish work" --format json

# Inventory all public commands as stable machine-readable data
wb commands --format json

# Export the full command reference for the documentation site
wb commands --format json --full`,
		// The flag combination is checked here, before the command starts, so
		// a wrong one is a usage error like any other bad invocation.
		Args: func(command *cobra.Command, args []string) error {
			if err := cobra.NoArgs(command, args); err != nil {
				return err
			}
			if full && (format != "json" || command.Flags().Changed("search")) {
				return errFullExportShape
			}
			if command.Flags().Changed("limit") && (limit < 1 || search == "") {
				return errSearchLimit
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			if full {
				features := []FeatureSpec{}
				if options.Features != nil {
					var err error
					if features, err = options.Features(); err != nil {
						return err
					}
				}
				reference := BuildExport(command.Root(), ExportInputs{
					Policy:      options.Policy,
					Content:     LoadContent(options.Content),
					Workflows:   options.Workflows,
					Features:    features,
					Environment: options.Environment(),
					Version:     options.Version(),
				})
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(reference)
			}
			catalog := buildCommandCatalog(command.Root(), search)
			if limit > 0 && len(catalog.Commands) > limit {
				catalog.Commands = catalog.Commands[:limit]
			}
			for i := range catalog.Commands {
				if ids := workflowIDs(options.Workflows, catalog.Commands[i].Path); len(ids) > 0 {
					catalog.Commands[i].Workflows = ids
				}
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(catalog)
			}
			if len(catalog.Commands) == 0 {
				_, err := fmt.Fprintf(command.ErrOrStderr(), "no command matches %q: every word must match, so search again with fewer or other words\n", search)
				return err
			}
			for _, entry := range catalog.Commands {
				if _, err := fmt.Fprintf(command.OutOrStdout(), "%s\t%s\n", entry.Path, entry.Summary); err != nil {
					return err
				}
			}
			return nil
		},
	}
	command.Flags().StringVar(&search, "search", "", "intent or keywords; every word must match")
	command.Flags().IntVar(&limit, "limit", 0, "with --search: print at most this many of the best matches (default all)")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	command.Flags().BoolVar(&full, "full", false, "with --format json: emit the full command reference (flags, content, related commands) instead of the catalog")
	SetDiscoveryTerms(command, "find discover search list command help capability agent json")
	return command
}

var (
	errFullExportShape = errors.New("--full needs --format json and does not combine with --search")
	errSearchLimit     = errors.New("--limit needs --search and a number of at least 1")
)

func SetDiscoveryTerms(command *cobra.Command, terms string) {
	if command.Annotations == nil {
		command.Annotations = map[string]string{}
	}
	command.Annotations[DiscoveryTermsAnnotation] = terms
}

func buildCommandCatalog(root *cobra.Command, query string) Catalog {
	terms := strings.Fields(strings.ToLower(query))
	entries := make([]Entry, 0)
	related := relatedIndex(root)
	VisitPublic(root, func(command *cobra.Command) {
		entry := commandCatalogEntry(command)
		entry.Related = related[entry.Path]
		discovery := strings.ToLower(strings.Join(entry.DiscoveryTerms, " "))
		haystack := strings.ToLower(strings.Join([]string{
			entry.Path,
			entry.Summary,
			command.Long,
			strings.Join(entry.Aliases, " "),
			strings.Join(entry.Examples, " "),
			discovery,
		}, " "))
		for _, term := range terms {
			if !strings.Contains(haystack, term) {
				return
			}
			entry.score += 5
			if strings.Contains(discovery, term) {
				entry.score += 8
			}
			if strings.Contains(strings.ToLower(entry.Path), term) {
				entry.score += 4
			}
		}
		if query != "" && strings.Contains(haystack, strings.ToLower(query)) {
			entry.score += 20
		}
		entries = append(entries, entry)
	})
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].score != entries[j].score {
			return entries[i].score > entries[j].score
		}
		return entries[i].Path < entries[j].Path
	})
	return Catalog{SchemaVersion: 1, Query: query, Commands: entries}
}

func commandCatalogEntry(command *cobra.Command) Entry {
	terms := strings.Fields(command.Annotations[DiscoveryTermsAnnotation])
	url, _ := DocsURL(command)
	return Entry{
		DocsURL:        url,
		Path:           command.CommandPath(),
		Summary:        command.Short,
		Aliases:        append([]string(nil), command.Aliases...),
		Examples:       catalogExamples(command.Example),
		DiscoveryTerms: terms,
		Group:          commandGroupTitle(command),
		Runnable:       command.Runnable(),
		HasSubcommands: command.HasAvailableSubCommands(),
	}
}

func catalogExamples(raw string) []string {
	var examples []string
	var parts []string
	flush := func() {
		if len(parts) > 0 {
			examples = append(examples, strings.Join(parts, " "))
			parts = nil
		}
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			flush()
			continue
		}
		continued := strings.HasSuffix(line, "\\")
		line = strings.TrimSpace(strings.TrimSuffix(line, "\\"))
		parts = append(parts, line)
		if !continued {
			flush()
		}
	}
	flush()
	return examples
}

func commandGroupTitle(command *cobra.Command) string {
	parent := command.Parent()
	if parent == nil || command.GroupID == "" {
		return "Commands"
	}
	for _, group := range parent.Groups() {
		if group.ID == command.GroupID {
			return group.Title
		}
	}
	return command.GroupID
}
