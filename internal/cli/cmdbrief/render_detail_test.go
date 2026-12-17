package cmdbrief

import (
	"context"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// detailedFailure is a voter whose failure carries provider-supplied detail.
type detailedFailure struct{}

func (detailedFailure) Ask(context.Context, string, briefcheck.Questions) (briefcheck.Response, error) {
	return briefcheck.Response{Attempts: []briefcheck.Attempt{{HTTPStatus: 401}}}, &briefcheck.ProviderError{Class: briefcheck.ClassHTTPStatus, Message: "HTTP 401", Detail: "PROVIDER SAID THIS"}
}

// Round 2 ruling 9: a check's text and JSON output carry only the fixed
// error message; the provider's own words stay in the private record, which
// `wb brief show` reads.
func TestCheckOutputCarriesOnlyFixedErrorMessages(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"text", "json"} {
		h := newHarness(t)
		next := h.deps.NewProvider
		h.deps.NewProvider = func(profile wbconfig.DecisionProfile) (briefcheck.Provider, error) {
			if profile.Model == "jev-latest" {
				return detailedFailure{}, nil
			}
			return next(profile)
		}
		stdout, _, err := h.run("", "check", "/work/brief.md", "--format", format)
		if exitCode(err) != 1 || strings.Contains(stdout, "PROVIDER SAID THIS") || !strings.Contains(stdout, "HTTP 401") {
			t.Fatalf("%s: err = %v, stdout:\n%s", format, err, stdout)
		}
		details := ""
		for _, voter := range h.records().Checks[0].Outcome.Voters {
			details += voter.ErrorDetail
		}
		if details != "PROVIDER SAID THIS" {
			t.Fatalf("record details = %q", details)
		}
	}
	arbiter := withoutReasoning(briefcheck.Outcome{Arbiter: &briefcheck.ArbiterResult{Error: "codex wrote no answer", ErrorDetail: "detail"}})
	if arbiter.Arbiter.ErrorDetail != "" || arbiter.Arbiter.Error == "" {
		t.Fatalf("arbiter = %+v", arbiter.Arbiter)
	}
}
