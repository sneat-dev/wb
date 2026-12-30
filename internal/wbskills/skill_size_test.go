package wbskills

import (
	"io/fs"
	"testing"

	"github.com/sneat-dev/wb/ai"
)

// TestLandingSkillsStayWithinTheirSizeLimit keeps the two largest skills on
// the path of every change from growing: an agent pays for the whole file each
// time it loads one. Put a procedure for another reader in references/ and
// leave one line with its trigger, instead of raising a limit.
func TestLandingSkillsStayWithinTheirSizeLimit(t *testing.T) {
	t.Parallel()
	for skill, limit := range map[string]int{
		"wb-worktrees": 19_000,
		"wb-merge":     31_000,
	} {
		contents, err := fs.ReadFile(ai.SkillsFS, "skills/"+skill+"/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		if len(contents) > limit {
			t.Errorf("%s/SKILL.md is %d bytes, over its limit of %d", skill, len(contents), limit)
		}
	}
}
