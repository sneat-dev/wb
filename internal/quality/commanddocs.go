package quality

import (
	"fmt"
	"os"
	"strings"
)

// CommandDocsPendingPath is the ratchet list of public commands that do not
// have an English command page (docs/commands/<word>/…/index.en.md) yet,
// relative to the module root. It may only shrink: the cmd/wb guard requires
// an exact match with the command tree, and `wb ci audit --target`
// (ciaudit.CompareCommandDocsPending) refuses any path the base branch's
// list does not have.
// specscore: feature/modern-cli-help-discovery#req:command-content-lint
const CommandDocsPendingPath = "internal/quality/testdata/command_docs.pending"

// ParseCommandDocsPending reads the pending list at path.
func ParseCommandDocsPending(path string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read command docs pending list: %w", err)
	}
	return ParseCommandDocsPendingBytes(data, path)
}

// ParseCommandDocsPendingBytes parses the pending list: one full command path
// per line ("wb agent await"), "#" comments and blank lines ignored, no
// duplicates.
func ParseCommandDocsPendingBytes(data []byte, sourceName string) (map[string]bool, error) {
	pending := map[string]bool{}
	var problems []string
	for i, line := range strings.Split(string(data), "\n") {
		path := strings.Join(strings.Fields(line), " ")
		if path == "" || strings.HasPrefix(path, "#") {
			continue
		}
		switch {
		case path != "wb" && !strings.HasPrefix(path, "wb "):
			problems = append(problems, fmt.Sprintf("%s:%d: %q is not a wb command path", sourceName, i+1, path))
		case pending[path]:
			problems = append(problems, fmt.Sprintf("%s:%d: duplicate entry for %s", sourceName, i+1, path))
		default:
			pending[path] = true
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%d command docs pending-list problem(s):\n%s", len(problems), strings.Join(problems, "\n"))
	}
	return pending, nil
}
