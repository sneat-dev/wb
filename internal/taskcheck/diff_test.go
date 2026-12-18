package taskcheck

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// rawDiff is `git diff` output (DiffArgs) for three files, in git's order:
// a source file with two hunks and a function name after the first, a
// lockfile, and a binary file shown as text by --text.
const rawDiff = "diff --git a/b/main.go b/b/main.go\n" +
	"index 1111111111111111111111111111111111111111..2222222222222222222222222222222222222222 100644\n" +
	"--- a/b/main.go\n" +
	"+++ b/b/main.go\n" +
	"@@ -1,3 +1,3 @@ func main() {\n" +
	" a\n" +
	"-b\n" +
	"+B\n" +
	"@@ -10,2 +10,3 @@\n" +
	" x\n" +
	"+y\n" +
	"diff --git a/a/go.sum b/a/go.sum\n" +
	"--- a/a/go.sum\n" +
	"+++ b/a/go.sum\n" +
	"@@ -1 +1,2 @@\n" +
	" sum\n" +
	"+sum2\n" +
	"diff --git a/a/zz.bin b/a/zz.bin\n" +
	"new file mode 100644\n" +
	"--- /dev/null\n" +
	"+++ b/a/zz.bin\n" +
	"@@ -0,0 +1 @@\n" +
	"+PK\x00\x01\n"

func parsedDiff(t *testing.T) Diff {
	t.Helper()
	diff, err := ParseDiff(rawDiff, []string{"b/main.go", "a/go.sum", "a/zz.bin"})
	if err != nil {
		t.Fatal(err)
	}
	return diff
}

func TestParseDiffSortsFilesAndSummarisesLockfilesAndBinaryFilesByName(t *testing.T) {
	t.Parallel()
	diff := parsedDiff(t)
	if want := []string{"a/go.sum", "a/zz.bin", "b/main.go"}; !reflect.DeepEqual(diff.Paths(), want) {
		t.Fatalf("paths = %q", diff.Paths())
	}
	text := diff.Text()
	if !strings.HasPrefix(text, "diff --git a/a/go.sum b/a/go.sum\n[lockfile file a/go.sum: +1 -0 lines, content omitted]\n"+
		"diff --git a/a/zz.bin b/a/zz.bin\n[binary file a/zz.bin: +1 -0 lines, content omitted]\n") {
		t.Fatalf("summaries:\n%s", text)
	}
	if strings.Contains(text, "sum2") || strings.Contains(text, "PK") {
		t.Fatalf("omitted content shown:\n%s", text)
	}
	if !strings.Contains(text, "\n@@ -1,3 +1,3 @@\n a\n-b\n+B\n@@ -10,2 +10,3 @@\n x\n+y\n") || strings.Contains(text, "func main") {
		t.Fatalf("hunks are not canonical:\n%s", text)
	}
	if stat := diff.Stat(); stat != "diffstat: 3 files, +4 -1\n a/go.sum | +1 -0\n a/zz.bin | +1 -0\n b/main.go | +2 -1\n" {
		t.Fatalf("stat =\n%s", stat)
	}
}

func TestParseDiffRefusesPatchesThatDisagreeWithGitsFileList(t *testing.T) {
	t.Parallel()
	if _, err := ParseDiff(rawDiff, []string{"b/main.go"}); err == nil || !strings.Contains(err.Error(), `patch "diff --git a/a/go.sum b/a/go.sum" is not a file git listed`) {
		t.Fatalf("err = %v", err)
	}
	if _, err := ParseDiff(rawDiff, []string{"b/main.go", "a/go.sum", "a/zz.bin", "c"}); err == nil || !strings.Contains(err.Error(), "git listed 4 files but the diff has patches for 3") {
		t.Fatalf("err = %v", err)
	}
	diff, err := ParseDiff("", nil)
	if err != nil || len(diff.Files) != 0 || diff.Text() != "" {
		t.Fatalf("empty diff = %+v, %v", diff, err)
	}
}

func TestRenderSendsAWholeDiffThatFits(t *testing.T) {
	t.Parallel()
	diff := parsedDiff(t)
	if bounded := diff.Render(len(diff.Text())); bounded.Truncated || bounded.Text != diff.Text() || bounded.Shown != 3 || bounded.Changed != 3 {
		t.Fatalf("bounded = %+v", bounded)
	}
}

// skipDiff has a large hunk before a small one.
var skipDiff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n" +
	"@@ -1 +1 @@\n-" + strings.Repeat("old ", 100) + "\n+" + strings.Repeat("new ", 100) + "\n" +
	"@@ -9 +9,2 @@\n x\n+y\n"

func TestRenderSkipsAHunkThatDoesNotFitAndShowsTheNextThatDoes(t *testing.T) {
	t.Parallel()
	diff, err := ParseDiff(skipDiff, []string{"a.go"})
	if err != nil {
		t.Fatal(err)
	}
	small := diff.Files[0].Header + diff.Files[0].Hunks[1]
	note := "[a.go: hunk of 2 lines omitted]\n"
	footer := "[diff over 999 bytes: diffstat and 1 of 2 hunks shown]\n"
	limit := len(diff.Stat()) + len(note) + len(small) + len(footer)
	bounded := diff.Render(limit)
	want := diff.Stat() + note + small + strings.Replace(footer, "999", strconv.Itoa(limit), 1)
	if !bounded.Truncated || bounded.Text != want || bounded.Shown != 1 || bounded.Changed != 3 {
		t.Fatalf("bounded = %+v\nwant text =\n%s", bounded, want)
	}
}

func TestRenderNeverPassesItsLimit(t *testing.T) {
	t.Parallel()
	for _, raw := range []struct {
		text  string
		paths []string
	}{{rawDiff, []string{"b/main.go", "a/go.sum", "a/zz.bin"}}, {skipDiff, []string{"a.go"}}} {
		diff, err := ParseDiff(raw.text, raw.paths)
		if err != nil {
			t.Fatal(err)
		}
		for limit := 0; limit <= len(diff.Text())+1; limit++ {
			if bounded := diff.Render(limit); len(bounded.Text) > limit || bounded.Shown > bounded.Changed {
				t.Fatalf("limit %d: %d bytes, %+v", limit, len(bounded.Text), bounded)
			}
		}
	}
}

func TestRenderKeepsOnlyWholeDiffstatLinesUnderATinyLimit(t *testing.T) {
	t.Parallel()
	diff := parsedDiff(t)
	footer := "[diff over 80 bytes: diffstat and 0 of 2 hunks shown]\n"
	if bounded := diff.Render(80); !bounded.Truncated || bounded.Text != "diffstat: 3 files, +4 -1\n"+footer || bounded.Shown != 0 {
		t.Fatalf("bounded = %+v", bounded)
	}
	// Under a limit the footer alone passes, nothing is sent.
	if bounded := diff.Render(10); bounded.Text != "" || !bounded.Truncated {
		t.Fatalf("bounded = %+v", bounded)
	}
}

func TestParseDiffKeepsBothPatchesOfAPathWhoseTypeChanged(t *testing.T) {
	t.Parallel()
	raw := "diff --git a/link b/link\ndeleted file mode 100644\n--- a/link\n+++ /dev/null\n@@ -1 +0,0 @@\n-file\n" +
		"diff --git a/link b/link\nnew file mode 120000\n--- /dev/null\n+++ b/link\n@@ -0,0 +1 @@\n+target\n\\ No newline at end of file\n"
	diff, err := ParseDiff(raw, []string{"link"})
	if err != nil || len(diff.Files) != 2 || !reflect.DeepEqual(diff.Paths(), []string{"link"}) || diff.Text() != raw {
		t.Fatalf("diff = %+v, err %v", diff, err)
	}
	if diff.Files[0].Deleted != 1 || diff.Files[1].Added != 1 {
		t.Fatalf("counts = %+v", diff.Files)
	}
}

func TestParseDiffMatchesQuotedPaths(t *testing.T) {
	t.Parallel()
	name := "odd \"name\"\t\\\x01.txt"
	if quoted := gitQuote(name); quoted != `"odd \"name\"\t\\\001.txt"` {
		t.Fatalf("quoted = %s", quoted)
	}
	raw := `diff --git "a/odd \"name\"\t\\\001.txt" "b/odd \"name\"\t\\\001.txt"` + "\nnew file mode 100644\n"
	if diff, err := ParseDiff(raw, []string{name}); err != nil || diff.Files[0].Path != name || diff.Files[0].Header != raw {
		t.Fatalf("diff = %+v, err %v", diff, err)
	}
	if gitQuote("plain/ünï.go") != "plain/ünï.go" {
		t.Fatal("a plain path was quoted")
	}
}

// A hunk of many lines is joined once, not grown line by line.
//
//nolint:paralleltest // testing.AllocsPerRun panics when called from a parallel test.
func TestParseFileBuildsALargeHunkInLinearTime(t *testing.T) {
	chunk := "diff --git a/big b/big\n@@ -1,10000 +1,10000 @@\n" + strings.Repeat("+line\n", 10000)
	allocations := testing.AllocsPerRun(5, func() { parseFile("big", chunk) })
	if allocations > 20 {
		t.Fatalf("%v allocations for one hunk", allocations)
	}
	if file := parseFile("big", chunk); file.Added != 10000 || len(file.Hunks) != 1 {
		t.Fatalf("file = %d hunks, +%d", len(file.Hunks), file.Added)
	}
}
