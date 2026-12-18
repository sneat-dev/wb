package agentimage

import (
	"strings"
	"testing"
)

// TestRecipeDigestConstantMatchesTheEmbeddedFiles fails when a recipe file
// changes without RecipeDigest changing: the constant is what a built image
// records and what admission compares, so it must move with the recipe.
func TestRecipeDigestConstantMatchesTheEmbeddedFiles(t *testing.T) {
	t.Parallel()
	if got := Digest(); got != RecipeDigest {
		t.Fatalf("the recipe changed: set RecipeDigest = %q in images/agent/embed.go", got)
	}
}

func TestDigestCoversPathsAndContent(t *testing.T) {
	t.Parallel()
	files := Files()
	if len(files) < 6 {
		t.Fatalf("recipe files = %d", len(files))
	}
	base := DigestOf(files)
	reordered := append([]File(nil), files...)
	reordered[0], reordered[len(reordered)-1] = reordered[len(reordered)-1], reordered[0]
	if DigestOf(reordered) != base {
		t.Fatal("the digest depends on the order the files are listed in")
	}
	renamed := append([]File(nil), files...)
	renamed[0].Path += "x"
	edited := append([]File(nil), files...)
	edited[0].Content = append([]byte("x"), edited[0].Content...)
	moved := []File{{Path: "ab", Content: []byte("c")}, {Path: "a", Content: []byte("bc")}}
	joined := []File{{Path: "abc", Content: nil}}
	for name, other := range map[string]string{"rename": DigestOf(renamed), "edit": DigestOf(edited), "boundary": DigestOf(moved)} {
		if other == base {
			t.Fatalf("a %s did not change the digest", name)
		}
	}
	if DigestOf(moved) == DigestOf(joined) {
		t.Fatal("the digest does not frame paths and contents")
	}
}

func TestDockerfileCarriesThePinsTheBinaryExpects(t *testing.T) {
	t.Parallel()
	var dockerfile strings.Builder
	for _, file := range Files() {
		dockerfile.Write(file.Content)
	}
	for _, pin := range []string{BaseImageDigest, DebianSnapshot, NodeVersion, PnpmVersion, DshVersion, GitVersion, GoVersion} {
		if !strings.Contains(dockerfile.String(), pin) {
			t.Fatalf("no recipe file contains the pin %q", pin)
		}
	}
	steps := Steps()
	if len(steps) == 0 {
		t.Fatal("the recipe has no named steps")
	}
	for _, step := range steps {
		if step == "" {
			t.Fatal("an unnamed step")
		}
	}
}
