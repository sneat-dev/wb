package cmdcatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
)

// ContentRoot is where the hand-written command pages live in the wb
// repository, mirroring the URL path: docs/commands/<word>/…/index.<lang>.md.
// specscore: feature/modern-cli-help-discovery#req:command-content-files
const ContentRoot = "docs/commands"

// DefaultContentLanguage is the required language; every other language is
// an optional translation of it.
const DefaultContentLanguage = "en"

// ContentSection is one fixed section of a command page. Pages key sections
// by ID (an HTML comment anchor after the heading), so headings may be
// translated.
type ContentSection struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// ContentSections are every page's sections, in their required order, with
// the English headings.
var ContentSections = []ContentSection{
	{ID: "what-it-is-for", Title: "What it is for"},
	{ID: "when-to-use-it", Title: "When to use it"},
	{ID: "example", Title: "Example"},
	{ID: "pitfalls", Title: "Pitfalls"},
}

var (
	contentFileName  = regexp.MustCompile(`^index\.([^.]+)\.md$`)
	languageTag      = regexp.MustCompile(`^[a-z]{2,3}$`)
	sectionAnchor    = regexp.MustCompile(`^<!--\s*section:\s*([^\s]+)\s*-->$`)
	frontMatterField = regexp.MustCompile(`^([a-z_]+):\s*(.*)$`)
	digestPattern    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// ContentFile is one parsed command page in one language.
type ContentFile struct {
	// Path is relative to ContentRoot, for example "agent/run/index.en.md".
	Path         string
	Language     string
	Command      string
	SourceDigest string
	// Titles maps each section id to the page's own heading for it: the
	// English title, or its translation.
	Titles   map[string]string
	Sections map[string]string
	Problems []string
}

// Dir is the page's directory relative to ContentRoot ("." for the root).
func (file ContentFile) Dir() string { return path.Dir(file.Path) }

// RepoPath is the page's path relative to the repository root.
func (file ContentFile) RepoPath() string { return ContentRoot + "/" + file.Path }

// ParseContentFile parses one page. Structural problems are collected rather
// than returned as an error, so the lint reports every one at once.
func ParseContentFile(relPath string, data []byte) ContentFile {
	file := ContentFile{Path: relPath, Titles: map[string]string{}, Sections: map[string]string{}}
	if match := contentFileName.FindStringSubmatch(path.Base(relPath)); match == nil {
		file.problem("file name must be index.<lang>.md")
	} else if !languageTag.MatchString(match[1]) {
		file.problem(fmt.Sprintf("malformed language tag %q; use a lower-case BCP 47 primary tag such as en or uk", match[1]))
	} else {
		file.Language = match[1]
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	body, ok := file.parseFrontMatter(lines)
	if !ok {
		return file
	}
	file.parseSections(body)
	return file
}

func (file *ContentFile) problem(message string) {
	file.Problems = append(file.Problems, message)
}

func (file *ContentFile) parseFrontMatter(lines []string) ([]string, bool) {
	if len(lines) == 0 || lines[0] != "---" {
		file.problem("missing front matter; start the file with a --- line")
		return nil, false
	}
	seen := map[string]bool{}
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "---" {
			if file.Command == "" {
				file.problem("front matter has no command field")
			}
			return lines[i+1:], true
		}
		if line == "" {
			continue
		}
		match := frontMatterField.FindStringSubmatch(line)
		if match == nil {
			file.problem(fmt.Sprintf("front matter line %q is not a key: value field", line))
			continue
		}
		value := strings.Trim(strings.TrimSpace(match[2]), `"'`)
		if seen[match[1]] {
			file.problem(fmt.Sprintf("duplicate front matter field %q", match[1]))
			continue
		}
		seen[match[1]] = true
		switch match[1] {
		case "command":
			file.Command = value
		case "source_digest":
			if !digestPattern.MatchString(value) {
				file.problem(fmt.Sprintf("source_digest %q is not sha256: followed by 64 lowercase hex digits", value))
				continue
			}
			file.SourceDigest = value
		default:
			file.problem(fmt.Sprintf("unknown front matter field %q", match[1]))
		}
	}
	file.problem("front matter is not closed with a --- line")
	return nil, false
}

func (file *ContentFile) parseSections(lines []string) {
	var order []string
	current := ""
	var bodyLines []string
	fenced := false
	flush := func() {
		if current != "" {
			file.Sections[current] = NormaliseSectionBody(strings.Join(bodyLines, "\n"))
		}
		bodyLines = nil
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if isFence(line) {
			fenced = !fenced
		}
		if fenced || !strings.HasPrefix(line, "## ") {
			if current == "" && strings.TrimSpace(line) != "" {
				file.problem(fmt.Sprintf("text before the first section: %q", strings.TrimSpace(line)))
			}
			bodyLines = append(bodyLines, line)
			continue
		}
		flush()
		heading := strings.TrimSpace(strings.TrimPrefix(line, "## "))
		anchor := ""
		if i+1 < len(lines) {
			if match := sectionAnchor.FindStringSubmatch(strings.TrimSpace(lines[i+1])); match != nil {
				anchor = match[1]
				i++
			}
		}
		current = file.acceptSection(heading, anchor, order)
		if current != "" {
			order = append(order, current)
			file.Titles[current] = heading
		}
	}
	flush()
	file.checkSectionSet()
}

func isFence(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

// acceptSection validates one heading and its anchor, returning the section
// id that collects the following body, or "" when the body is discarded.
func (file *ContentFile) acceptSection(heading, anchor string, seen []string) string {
	if anchor == "" {
		file.problem(fmt.Sprintf("section %q has no <!-- section: <id> --> anchor on the next line", heading))
		return ""
	}
	index := sectionIndex(anchor)
	if index < 0 {
		file.problem(fmt.Sprintf("unknown section id %q", anchor))
		return ""
	}
	for _, id := range seen {
		if id == anchor {
			file.problem(fmt.Sprintf("section %q appears twice", anchor))
			return ""
		}
	}
	if len(seen) != index {
		file.problem(fmt.Sprintf("section %q is out of order; sections are %s", anchor, sectionIDList()))
	}
	if file.Language == DefaultContentLanguage && heading != ContentSections[index].Title {
		file.problem(fmt.Sprintf("section %q heading is %q; English pages use %q", anchor, heading, ContentSections[index].Title))
	}
	return anchor
}

func (file *ContentFile) checkSectionSet() {
	for _, section := range ContentSections {
		body, present := file.Sections[section.ID]
		switch {
		case !present:
			file.problem(fmt.Sprintf("missing section %q", section.ID))
		case body == "":
			file.problem(fmt.Sprintf("section %q is empty", section.ID))
		}
	}
}

func sectionIndex(id string) int {
	for i, section := range ContentSections {
		if section.ID == id {
			return i
		}
	}
	return -1
}

func sectionIDList() string {
	ids := make([]string, 0, len(ContentSections))
	for _, section := range ContentSections {
		ids = append(ids, section.ID)
	}
	return strings.Join(ids, ", ")
}

// NormaliseSectionBody is the canonical form of a section body: LF line
// endings, no trailing whitespace on any line, and no leading or trailing
// blank lines. The export carries bodies in this form and the digest hashes
// it, so whitespace-only edits never mark a translation stale.
func NormaliseSectionBody(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

// ContentDigest is the sha256 over a page's normalised section bodies in the
// fixed section order. A translation records the English digest it was made
// from as source_digest.
// specscore: feature/modern-cli-help-discovery#req:translation-freshness
func ContentDigest(sections map[string]string) string {
	hash := sha256.New()
	for _, section := range ContentSections {
		_, _ = fmt.Fprintf(hash, "%s\n%s\n", section.ID, NormaliseSectionBody(sections[section.ID]))
	}
	return "sha256:" + hex.EncodeToString(hash.Sum(nil))
}

// ContentSet is every page under ContentRoot, keyed by directory, then
// language.
type ContentSet struct {
	Pages    map[string]map[string]ContentFile
	Problems []string
}

// LoadContent reads every page from fsys, which is rooted at ContentRoot. A
// nil fsys has no pages. Files other than pages are problems, except the
// root-level embed.go that compiles the pages into the binary.
func LoadContent(fsys fs.FS) ContentSet {
	set := ContentSet{Pages: map[string]map[string]ContentFile{}}
	if fsys == nil {
		return set
	}
	err := fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || name == "embed.go" {
			return nil
		}
		if path.Ext(name) != ".md" {
			set.Problems = append(set.Problems, fmt.Sprintf("%s/%s: only index.<lang>.md pages belong under %s", ContentRoot, name, ContentRoot))
			return nil
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		file := ParseContentFile(name, data)
		key := file.Language
		if key == "" {
			key = path.Base(name)
		}
		if set.Pages[file.Dir()] == nil {
			set.Pages[file.Dir()] = map[string]ContentFile{}
		}
		set.Pages[file.Dir()][key] = file
		return nil
	})
	if err != nil {
		set.Problems = append(set.Problems, fmt.Sprintf("read %s: %v", ContentRoot, err))
	}
	sort.Strings(set.Problems)
	return set
}

// ContentDir is the page directory of a command path ("wb agent run" →
// "agent/run"; the root → ".").
func ContentDir(commandPath string) string {
	words := strings.Fields(commandPath)
	if len(words) <= 1 {
		return "."
	}
	return strings.Join(words[1:], "/")
}

// commandPathForDir is ContentDir's inverse for the root named rootName.
func commandPathForDir(rootName, dir string) string {
	if dir == "." {
		return rootName
	}
	return rootName + " " + strings.ReplaceAll(dir, "/", " ")
}
