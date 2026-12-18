package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readRepoFile(t *testing.T, elements ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, elements...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestAC_docs_and_website_match_the_release checks the wb side of the AC: the
// docs page, the README, the capability rows and the flag matrix. The website
// side is checked by sneat-dev/workbench-web (scripts/check-agent-containers.mjs
// and its redirect test), because the page lives in that repository.
func TestAC_docs_and_website_match_the_release(t *testing.T) {
	docs := readRepoFile(t, "docs", "agent-container-image.md")
	text := strings.Join(strings.Fields(strings.ToLower(docs)), " ")
	for _, want := range []string{
		"credentials", "host home", "only the worktree", "cgroup limits", // the four differences
		"shared build host", "mounted content is readable", "not network-isolated", // the example and both limits
		"https://sneat.dev/workbench/agent-containers/", // the link to the website page
		"does not prove an image is secret-free", "no registry",
		"the receipt", "docker-buildx", "container.env-unexpected", "`missing`", "`stale`", "`invalid`",
		"agents.providers", "profiles:", "task_types:", "agents.execution",
	} {
		if !strings.Contains(text, strings.ToLower(want)) {
			t.Errorf("docs/agent-container-image.md does not mention %q", want)
		}
	}
	for _, banned := range []string{"only one credential", "the worker sees only"} {
		if strings.Contains(text, banned) {
			t.Errorf("docs/agent-container-image.md claims %q", banned)
		}
	}

	readme := readRepoFile(t, "README.md")
	if strings.Contains(readme, "there are no image-build steps") {
		t.Error("the README still says WB has no image-build steps")
	}
	if !strings.Contains(readme, "docs/agent-container-image.md") || !strings.Contains(readme, "wb agent image build") {
		t.Error("the README's Mandatory Linux-container execution section does not link the docs page")
	}

	for _, id := range []string{"wb.agent.image.build", "wb.agent.image.verify"} {
		if !strings.Contains(readRepoFile(t, "ai", "capabilities.json"), `"id": "`+id+`"`) {
			t.Errorf("ai/capabilities.json has no row %s", id)
		}
	}
	matrix := readRepoFile(t, "docs", "cli-flag-matrix.md")
	if !strings.Contains(matrix, "`agent image build`, `agent image verify`") {
		t.Error("docs/cli-flag-matrix.md has no line for both leaves")
	}

	// Every wb command in the docs parses against this binary's command tree,
	// with only flags the leaf really has.
	root := newRootCmd()
	commandLine := regexp.MustCompile("(?m)^\\s*(wb (?:agent|[a-z]+)[^`#\\n]*?)\\s*(?:#.*)?$")
	checked := 0
	for _, match := range commandLine.FindAllStringSubmatch(docs, -1) {
		line := strings.TrimSpace(match[1])
		if strings.ContainsAny(line, "<") && !strings.Contains(line, "sha256:<64 hex>") && !strings.Contains(line, "<run-id>") && !strings.Contains(line, "<a small real change>") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "wb "))
		var args []string
		for _, field := range fields {
			args = append(args, strings.Trim(field, `"`))
		}
		command, remaining, err := root.Find(args)
		if err != nil || command == root || (command.HasSubCommands() && len(remaining) == 0 && !command.Runnable()) {
			t.Errorf("docs command %q does not resolve to a leaf: %v", line, err)
			continue
		}
		for _, arg := range remaining {
			if flag, ok := strings.CutPrefix(arg, "--"); ok && command.Flags().Lookup(strings.SplitN(flag, "=", 2)[0]) == nil && command.InheritedFlags().Lookup(strings.SplitN(flag, "=", 2)[0]) == nil {
				t.Errorf("docs command %q uses --%s, which %s does not have", line, flag, command.CommandPath())
			}
		}
		checked++
	}
	if checked < 6 {
		t.Fatalf("only %d docs commands were checked", checked)
	}
	for _, leaf := range [][]string{{"agent", "image", "build"}, {"agent", "image", "verify"}} {
		command, _, err := root.Find(leaf)
		if err != nil || command.Name() != leaf[2] {
			t.Fatalf("%v is not a command: %v", leaf, err)
		}
		if command.Flags().Lookup("to") != nil {
			t.Errorf("%s has a --to flag", command.CommandPath())
		}
	}
}

// privateHostDigests are SHA-256 digests of lowercase tokens that name a real
// operator host or one of its paths. Only the digests live here, so this file
// never names what it guards against.
var privateHostDigests = map[string]bool{
	"d51d4fda266fbd2350003b303154a1fd9e68526f38605df04b3c27894611987e": true,
	"2fc32ff750cfa201f4076fda2d0bf0d489508d13fc551ab43389546737c709b1": true,
}

var (
	publishedUserHome  = regexp.MustCompile(`/(?:home|Users)/([A-Za-z0-9._-]+)`)
	publishedIPv4      = regexp.MustCompile(`(?:^|[^0-9.])((?:[0-9]{1,3}\.){3}[0-9]{1,3})(?:[^0-9.]|$)`)
	publishedPathToken = regexp.MustCompile(`[a-z0-9][a-z0-9._-]*(?:/[a-z0-9][a-z0-9._-]*)*`)
	// placeholderUsers are the user names published text may use in a home path.
	placeholderUsers = map[string]bool{"user": true, "you": true, "me": true, "alice": true}
	// documentationNetworks are reserved for examples (RFC 5737).
	documentationNetworks = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24")}
)

// privateHostDetails lists what in text names a real machine: a user home
// other than a placeholder, an IPv4 address outside the loopback and
// documentation ranges, or a token (a path segment, or two adjacent ones)
// whose SHA-256 is in digests.
func privateHostDetails(text string, digests map[string]bool) []string {
	var found []string
	for _, match := range publishedUserHome.FindAllStringSubmatch(text, -1) {
		if !placeholderUsers[strings.ToLower(match[1])] {
			found = append(found, "the user home "+match[0])
		}
	}
	for _, match := range publishedIPv4.FindAllStringSubmatch(text, -1) {
		address, err := netip.ParseAddr(match[1])
		if err != nil || address.IsLoopback() || address.IsUnspecified() {
			continue
		}
		documented := false
		for _, network := range documentationNetworks {
			documented = documented || network.Contains(address)
		}
		if !documented {
			found = append(found, "the address "+match[1])
		}
	}
	for _, token := range publishedPathToken.FindAllString(strings.ToLower(text), -1) {
		segments := strings.Split(token, "/")
		for index, segment := range segments {
			candidates := []string{segment}
			if index+1 < len(segments) {
				candidates = append(candidates, segment+"/"+segments[index+1])
			}
			for _, candidate := range candidates {
				digest := sha256.Sum256([]byte(candidate))
				if hexDigest := hex.EncodeToString(digest[:]); digests[hexDigest] {
					found = append(found, "a private host token (sha256 "+hexDigest[:12]+"…)")
				}
			}
		}
	}
	return found
}

// The published text (the README, docs/, spec/ and the AI skills) uses
// placeholders for hosts: no real user home, address or operator host name.
// The matcher is proved on a planted sample first, so a silent matcher cannot
// pass the scan.
func TestPublishedTextNamesNoPrivateHostDetail(t *testing.T) {
	t.Parallel()
	planted := sha256.Sum256([]byte("planted-host"))
	sample := "ssh ops@100.64.1.2 on planted-host, under /home/operator/secrets; see /Users/me and 203.0.113.7"
	if got := privateHostDetails(sample, map[string]bool{hex.EncodeToString(planted[:]): true}); len(got) != 3 {
		t.Fatalf("the planted sample yields %q; want its address, its host token and its user home", got)
	}
	if got := privateHostDetails("/home/user and /Users/YOU at 127.0.0.1, 192.0.2.10 and 999.1.1.1", privateHostDigests); len(got) != 0 {
		t.Fatalf("placeholders were flagged: %q", got)
	}
	root := filepath.Join("..", "..")
	var scanned int
	for _, scope := range []string{"README.md", "docs", "spec", filepath.Join("ai", "skills")} {
		err := filepath.WalkDir(filepath.Join(root, scope), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			switch filepath.Ext(path) {
			case ".md", ".yaml", ".yml", ".json", ".txt", ".sh":
			default:
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scanned++
			for _, detail := range privateHostDetails(string(raw), privateHostDigests) {
				t.Errorf("%s names %s", path, detail)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scanned < 50 {
		t.Fatalf("scanned %d files; the scope was not found", scanned)
	}
}
