package worktrees

import (
	"reflect"
	"strings"
	"testing"
)

func TestMissingRegistrationHistoryAcceptsOnlyKnownCommitRootSchema(t *testing.T) {
	t.Parallel()
	head, other, zero := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("0", 40)
	line := func(old, newID string) string {
		return old + " " + newID + " WB Test <wb@example.test> 1796143550 +0000\thistory\n"
	}
	for _, scenario := range []struct {
		name  string
		files map[string][]byte
		want  []string
	}{
		{"head only", nil, []string{head}},
		{"ORIG_HEAD", map[string][]byte{"ORIG_HEAD": []byte(other + "\n")}, []string{head, other}},
		{"creation without message", map[string][]byte{"logs/HEAD": []byte(zero + " " + head + " WB Test <wb@example.test> 1796143550 +0000\n")}, []string{head}},
		{"reflog old and new", map[string][]byte{"logs/HEAD": []byte(line(head, other) + line(other, zero))}, []string{head, other}},
		{"deduplicated roots", map[string][]byte{"ORIG_HEAD": []byte(head), "logs/HEAD": []byte(line(head, head))}, []string{head}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			got, err := missingRegistrationHistoryHeads(missingRegistrationSnapshot{files: scenario.files}, head)
			if err != nil || !reflect.DeepEqual(got, scenario.want) {
				t.Fatalf("roots %v want %v err %v", got, scenario.want, err)
			}
		})
	}
	for _, scenario := range []struct{ name, key, value string }{
		{"zero ORIG_HEAD", "ORIG_HEAD", zero + "\n"},
		{"malformed ORIG_HEAD", "ORIG_HEAD", "not-a-commit\n"},
		{"multiple ORIG_HEAD lines", "ORIG_HEAD", head + "\n" + other + "\n"},
		{"wrong hash width", "ORIG_HEAD", strings.Repeat("a", 64) + "\n"},
		{"empty reflog", "logs/HEAD", ""},
		{"unterminated reflog", "logs/HEAD", strings.TrimSuffix(line(head, other), "\n")},
		{"unfamiliar record", "logs/HEAD", "unknown\n"},
		{"bad object width", "logs/HEAD", line(strings.Repeat("a", 39), head)},
		{"bad object bytes", "logs/HEAD", line(strings.Repeat("g", 40), head)},
		{"nul message", "logs/HEAD", strings.ReplaceAll(line(head, other), "history", "history\x00")},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			if roots, err := missingRegistrationHistoryHeads(missingRegistrationSnapshot{files: map[string][]byte{scenario.key: []byte(scenario.value)}}, head); err == nil || roots != nil {
				t.Fatalf("unknown history accepted: %v %v", roots, err)
			}
		})
	}
}
