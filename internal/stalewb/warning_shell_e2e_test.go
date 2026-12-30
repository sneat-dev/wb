//go:build e2e && !windows

package stalewb

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestE2ETheRemovalHintNamesExactlyOnePathInShAndZsh gives the path of the
// printed `rm` command to printf in real shells. zsh runs with EXTENDED_GLOB,
// where an unquoted ^archive matches every other directory.
func TestE2ETheRemovalHintNamesExactlyOnePathInShAndZsh(t *testing.T) {
	t.Parallel()
	shells := map[string][]string{"sh": {"-c"}, "zsh": {"-f", "-o", "extendedglob", "-c"}}
	root := t.TempDir()
	for _, name := range []string{"^archive", "other", "a b", "a;b", "a&b", "a|b", "a*", "a?", "[ab]", "{a,b}", "(a)", "<a>", "#a", "~a", "=a", "!a", "$a", "`a`", `"a"`, "it's", `a\b`, "a\nb"} {
		directory := filepath.Join(root, name)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "wb"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	directories, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for shell, arguments := range shells {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("%s is not installed", shell)
			continue
		}
		for _, directory := range directories {
			path := filepath.Join(root, directory.Name(), "wb")
			text := Warning("0.2.0", []Binary{{Path: path, Version: "0.1.0"}})
			_, printed, _ := strings.Cut(text, "fix: rm ")
			printed = printed[:strings.LastIndex(printed, "   (or re-run")]
			output, err := exec.Command(shell, append(append([]string(nil), arguments...), "printf '<%s>' "+printed)...).CombinedOutput()
			if err != nil || string(output) != "<"+path+">" {
				t.Errorf("%s reads %s as %q, %v; want only %q", shell, printed, output, err, path)
			}
		}
	}
}
