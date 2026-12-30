package checkoutmarker

import (
	"strings"
	"testing"
	"time"
)

// TestStartCommandNamesBothMandatoryInputs pins the one form WB prints: an
// agent reads it while it is blocked, so a form that is itself refused costs
// it another round trip.
func TestStartCommandNamesBothMandatoryInputs(t *testing.T) {
	t.Parallel()
	const want = "wb create <task> <owner/repo> --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>"
	if StartCommand != want {
		t.Fatalf("StartCommand = %q, want %q", StartCommand, want)
	}
	if got := StartCommandFor(""); got != want {
		t.Errorf("StartCommandFor without a repository = %q, want the placeholder form", got)
	}
	filled := strings.Replace(want, "<owner/repo>", "acme/app", 1)
	if got := StartCommandFor("acme/app"); got != filled {
		t.Errorf("StartCommandFor(acme/app) = %q, want %q", got, filled)
	}
	marker := Render(Descriptor{Kind: KindCanonical, Repository: "acme/app", GeneratedAt: time.Unix(0, 0)})
	if !strings.Contains(marker, "\n    "+filled+"\n") {
		t.Errorf("the canonical marker does not carry the complete start command:\n%s", marker)
	}
}
