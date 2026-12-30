package shared

import (
	"errors"
	"testing"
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
