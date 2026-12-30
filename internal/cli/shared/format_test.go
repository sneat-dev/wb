package shared

import (
	"errors"
	"testing"

	"github.com/spf13/cobra"
)

func TestRequireOutputFormatAcceptsOnlyExactAllowedValues(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"markdown", "yaml", "json"} {
		if err := RequireOutputFormat(value, "markdown", "yaml", "json"); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"", "JSON", " json", "toml"} {
		err := RequireOutputFormat(value, "markdown", "yaml", "json")
		want := "unsupported format " + `"` + value + `"` + "; use markdown or yaml or json"
		if err == nil || err.Error() != want {
			t.Fatalf("format %q: error=%v want %q", value, err, want)
		}
	}
	if err := RequireOutputFormat("json"); err == nil || err.Error() != `unsupported format "json"; use ` {
		t.Fatalf("empty allowed list: %v", err)
	}
}

func TestTheFormatCheckRunsWithTheArgumentCheck(t *testing.T) {
	t.Parallel()
	format := "markdown"
	check := ArgsAndFormat(cobra.ExactArgs(1), &format, "markdown", "yaml", "json")
	command := &cobra.Command{Use: "report"}
	if err := check(command, []string{"path"}); err != nil {
		t.Fatalf("accepted value: %v", err)
	}
	format = "toml"
	var usage *UsageError
	if err := check(command, []string{"path"}); !errors.As(err, &usage) || err.Error() != `unknown --format "toml" (want markdown, yaml, or json)` {
		t.Errorf("rejected value: %v", err)
	}
	if err := check(command, nil); err == nil || errors.As(err, &usage) {
		t.Errorf("a wrong argument count must be reported first: %v", err)
	}
	if err := ArgsAndFormat(cobra.NoArgs, &format, "markdown", "json")(command, nil); err == nil || err.Error() != `unknown --format "toml" (want markdown or json)` {
		t.Errorf("two allowed values: %v", err)
	}
}

func TestARejectedValueIsAUsageError(t *testing.T) {
	t.Parallel()
	_, combined := SelectJSONFormat("yaml", true)
	_, unsupported := SelectJSONFormat("yaml", false)
	for name, err := range map[string]error{
		"unsupported format":      RequireOutputFormat("xml", "text", "json"),
		"unsupported json format": unsupported,
		"--json with another":     combined,
	} {
		var usage *UsageError
		if !errors.As(err, &usage) || usage.Error() == "" {
			t.Errorf("%s: %#v is not a usage error", name, err)
		}
	}
}
