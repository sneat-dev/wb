package wbconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fullDecisionsConfig = `
decisions:
  profiles:
    jev: {provider: typesafe, model: jev-latest, api_key_env: JEV_API_KEY, timeout: 30s, max_input_bytes: 32768}
    d2: {provider: gemini-decisions, model: gemini-decision-2, api_key_env: GEMINI_API_KEY}
    luna: {provider: codex, model: gpt-6-luna, effort: low, timeout: 2m}
briefs:
  standard: ~/briefs/questions.json
  check:
    profiles: [jev, d2]
    min_responses: 2
    arbitrate: always
    store: /var/wb/briefs
`

func TestLoadDecisionsReadsProfilesAndBriefSettings(t *testing.T) {
	t.Parallel()
	decisions, briefs, err := parseDecisions([]byte(fullDecisionsConfig), "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]DecisionProfile{
		"jev":  {Provider: DecisionProviderTypesafe, Model: "jev-latest", APIKeyEnv: "JEV_API_KEY", Timeout: 30 * time.Second, MaxInputBytes: 32768},
		"d2":   {Provider: DecisionProviderGemini, Model: "gemini-decision-2", APIKeyEnv: "GEMINI_API_KEY"},
		"luna": {Provider: DecisionProviderCodex, Model: "gpt-6-luna", Effort: "low", Timeout: 2 * time.Minute},
	}
	if !reflect.DeepEqual(decisions.Profiles, want) {
		t.Fatalf("profiles = %#v", decisions.Profiles)
	}
	wantBriefs := Briefs{Standard: "/home/me/briefs/questions.json", CheckProfiles: []string{"jev", "d2"}, MinResponses: 2, MinResponsesSet: true, Arbiter: "luna", Arbitrate: BriefArbitrateAlways, Store: "/var/wb/briefs"}
	if !reflect.DeepEqual(briefs, wantBriefs) {
		t.Fatalf("briefs = %#v", briefs)
	}
	if got := decisions.ProfileNames(); !reflect.DeepEqual(got, []string{"d2", "jev", "luna"}) {
		t.Fatalf("profile names = %v", got)
	}
	if got := decisions.VoterNames(); !reflect.DeepEqual(got, []string{"d2", "jev"}) {
		t.Fatalf("voter names = %v", got)
	}
}

func TestLoadDecisionsDefaultsWhenTheFileOrSectionsAreAbsent(t *testing.T) {
	t.Parallel()
	decisions, briefs, err := LoadDecisions(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil || len(decisions.Profiles) != 0 || !reflect.DeepEqual(briefs, Briefs{MinResponses: DefaultBriefMinResponses, Arbitrate: BriefArbitrateDecisive}) {
		t.Fatalf("missing file = %#v %#v %v", decisions, briefs, err)
	}
	path := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(path, []byte("disk: {minimum_available: 0.2}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	decisions, briefs, err = LoadDecisions(path)
	if err != nil || len(decisions.Profiles) != 0 || briefs.MinResponses != DefaultBriefMinResponses || briefs.Arbiter != "" {
		t.Fatalf("no sections = %#v %#v %v", decisions, briefs, err)
	}
}

func TestLoadDecisionsNamesTheFileInEveryError(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	if _, _, err := LoadDecisions(directory); err == nil || !strings.Contains(err.Error(), "read config "+directory) {
		t.Fatalf("directory error = %v", err)
	}
	path := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(path, []byte("decisions: {profiles: {x: {provider: nope}}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadDecisions(path); err == nil || !strings.Contains(err.Error(), "config "+path+": decisions.profiles.x.provider") {
		t.Fatalf("invalid error = %v", err)
	}
}

func TestDecisionConfigTakesAProfileNameAndModelOfTheMostBytes(t *testing.T) {
	t.Parallel()
	name, model := strings.Repeat("n", MaxProfileText), strings.Repeat("m", MaxProfileText)
	profiles, _, err := parseDecisions([]byte("decisions: {profiles: {"+name+": {provider: codex, model: "+model+"}}}"), "/home/me")
	if err != nil || profiles.Profiles[name].Model != model {
		t.Fatalf("profiles = %v, err = %v", profiles, err)
	}
}

func TestDecisionConfigRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ yaml, want string }{
		"yaml syntax":         {"decisions: [", "parse config"},
		"unknown profile key": {"decisions: {profiles: {jev: {provider: typesafe, model: m, api_key_env: K, colour: red}}}", "parse decisions section"},
		"unknown briefs key":  {"briefs: {standrd: /x}", "parse briefs section"},
		"comma name":          {"decisions: {profiles: {'a,b': {provider: typesafe, model: m, api_key_env: K}}}", "contain no comma"},
		"empty name":          {"decisions: {profiles: {' ': {provider: typesafe, model: m, api_key_env: K}}}", "must be non-empty"},
		"provider":            {"decisions: {profiles: {x: {provider: openai, model: m}}}", `provider "openai" is not supported`},
		"http key name":       {"decisions: {profiles: {x: {provider: gemini-decisions, model: m, api_key_env: 'bad name'}}}", "api_key_env must name"},
		"http effort":         {"decisions: {profiles: {x: {provider: typesafe, model: m, api_key_env: K, effort: low}}}", "effort applies only"},
		"codex key name":      {"decisions: {profiles: {x: {provider: codex, model: m, api_key_env: K}}}", "does not apply to the codex provider"},
		"model":               {"decisions: {profiles: {x: {provider: codex}}}", "model is required"},
		"timeout syntax":      {"decisions: {profiles: {x: {provider: codex, model: m, timeout: soon}}}", "timeout must be a positive"},
		"timeout negative":    {"decisions: {profiles: {x: {provider: codex, model: m, timeout: -1s}}}", "timeout must be a positive"},
		"max input zero":      {"decisions: {profiles: {x: {provider: codex, model: m, max_input_bytes: 0}}}", "max_input_bytes must be at least 1, got 0"},
		"long name":           {"decisions: {profiles: {" + strings.Repeat("n", 129) + ": {provider: codex, model: m}}}", "is 129 bytes; at most 128"},
		"long model":          {"decisions: {profiles: {x: {provider: codex, model: " + strings.Repeat("m", 129) + "}}}", "model is 129 bytes; at most 128"},
		"relative standard":   {"briefs: {standard: questions.json}", `briefs.standard "questions.json" must be an absolute path`},
		"relative store":      {"briefs: {check: {store: store}}", `briefs.check.store "store" must be an absolute path`},
		"unknown voter":       {"briefs: {check: {profiles: [ghost]}}", `briefs.check.profiles: "ghost" is not a configured decision profile; configured profiles: (none)`},
		"unknown voter named": {"decisions: {profiles: {jev: {provider: typesafe, model: m, api_key_env: K}}}\nbriefs: {check: {profiles: [ghost]}}", "configured profiles: jev"},
		"codex voter":         {"decisions: {profiles: {luna: {provider: codex, model: m}}}\nbriefs: {check: {profiles: [luna]}}", "only arbitrates and cannot vote"},
		"min responses":       {"briefs: {check: {min_responses: 0}}", "min_responses must be at least 1, got 0"},
		"unknown arbiter":     {"briefs: {check: {arbiter: ghost}}", `briefs.check.arbiter "ghost" must name a configured codex decision profile`},
		"voting arbiter":      {"decisions: {profiles: {jev: {provider: typesafe, model: m, api_key_env: K}}}\nbriefs: {check: {arbiter: jev}}", "must name a configured codex"},
		"arbitrate mode":      {"briefs: {check: {arbitrate: sometimes}}", `briefs.check.arbitrate "sometimes" must be one of decisive, always, never`},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := parseDecisions([]byte(test.yaml), "/home/me"); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

// Round 2 ruling 5: the quorum and the arbiter model are checked by `wb
// brief check` after its flags, not here, so stats, show, label and checks
// work with any parseable configuration.
func TestDecisionConfigLeavesTheQuorumAndArbiterModelToTheCheck(t *testing.T) {
	t.Parallel()
	for name, yaml := range map[string]string{
		"lone profile":     "decisions: {profiles: {jev: {provider: typesafe, model: m, api_key_env: K}}}\nbriefs: {check: {profiles: [jev]}}",
		"aliased profiles": "decisions: {profiles: {jev: {provider: typesafe, model: m, api_key_env: K}, jev2: {provider: typesafe, model: m, api_key_env: K2}}}\nbriefs: {check: {profiles: [jev, jev2]}}",
		"arbiter model":    "decisions: {profiles: {luna: {provider: codex, model: gpt-5}}}",
		"explicit arbiter": "decisions: {profiles: {sol: {provider: codex, model: gpt-5}}}\nbriefs: {check: {arbiter: sol}}",
	} {
		if _, _, err := parseDecisions([]byte(yaml), "/home/me"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestBriefArbiterDefaultsToAConfiguredLunaAndCanBeDisabled(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ yaml, want string }{
		"absent with luna":       {"decisions: {profiles: {luna: {provider: codex, model: gpt-6-luna}}}", "luna"},
		"absent without luna":    {"decisions: {profiles: {other: {provider: codex, model: gpt-6-luna}}}", ""},
		"absent, luna votes":     {"decisions: {profiles: {luna: {provider: typesafe, model: m, api_key_env: K}}}", ""},
		"explicitly disabled":    {"decisions: {profiles: {luna: {provider: codex, model: gpt-5}}}\nbriefs: {check: {arbiter: ''}}", ""},
		"explicit other arbiter": {"decisions: {profiles: {sol: {provider: codex, model: gpt-6-luna}}}\nbriefs: {check: {arbiter: sol}}", "sol"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, briefs, err := parseDecisions([]byte(test.yaml), "/home/me")
			if err != nil || briefs.Arbiter != test.want {
				t.Fatalf("arbiter = %q, %v; want %q", briefs.Arbiter, err, test.want)
			}
		})
	}
}

func TestBriefStandardTildeNeedsAHomeDirectory(t *testing.T) {
	t.Parallel()
	if _, _, err := parseDecisions([]byte("briefs: {standard: ~/q.json}"), ""); err == nil || !strings.Contains(err.Error(), "must be an absolute path") {
		t.Fatalf("error = %v", err)
	}
}

// Ruling 2: two aliases of one provider and model are one voter.
func TestDistinctVotersCollapseAliasesOfOneModel(t *testing.T) {
	t.Parallel()
	decisions := Decisions{Profiles: map[string]DecisionProfile{
		"jev":  {Provider: DecisionProviderTypesafe, Model: "jev-latest", APIKeyEnv: "A"},
		"jev2": {Provider: DecisionProviderTypesafe, Model: "jev-latest", APIKeyEnv: "B", Timeout: time.Second},
		"d2":   {Provider: DecisionProviderGemini, Model: "jev-latest", APIKeyEnv: "C"},
	}}
	kept, aliases := decisions.DistinctVoters([]string{"jev", "jev2", "d2", "jev"})
	if !reflect.DeepEqual(kept, []string{"jev", "d2"}) || !reflect.DeepEqual(aliases, map[string]string{"jev2": "jev"}) {
		t.Fatalf("kept = %v, aliases = %v", kept, aliases)
	}
}

// Ruling 1: an explicit min_responses of 1 is allowed and remembered, so the
// command can warn; the default never is 1.
func TestMinResponsesOneMustBeExplicit(t *testing.T) {
	t.Parallel()
	_, briefs, err := parseDecisions([]byte("briefs: {check: {min_responses: 1}}"), "/home/me")
	if err != nil || briefs.MinResponses != 1 || !briefs.MinResponsesSet {
		t.Fatalf("briefs = %+v, %v", briefs, err)
	}
	if !IsApprovedArbiterModel("gpt-6-luna") || IsApprovedArbiterModel("gpt-5") {
		t.Fatal("arbiter model allowlist")
	}
}

func TestDecisionProfileInputLimitDefaultsWhenUnset(t *testing.T) {
	t.Parallel()
	if got := (DecisionProfile{}).InputLimit(); got != DefaultDecisionMaxInputBytes {
		t.Fatalf("unset limit = %d", got)
	}
	if got := (DecisionProfile{MaxInputBytes: 262144}).InputLimit(); got != 262144 {
		t.Fatalf("configured limit = %d", got)
	}
}
