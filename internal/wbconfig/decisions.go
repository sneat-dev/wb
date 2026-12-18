package wbconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Decision providers this build can call (spec/features/brief-check). The set
// is closed: a new provider is a new adapter in internal/briefcheck plus its
// validation here, never a free-form configuration value.
const (
	// DecisionProviderGemini calls the Gemini decisions API. It votes.
	DecisionProviderGemini = "gemini-decisions"
	// DecisionProviderTypesafe calls the Typesafe systemone API. It votes.
	DecisionProviderTypesafe = "typesafe"
	// DecisionProviderCodex runs one read-only `codex exec` call on the host.
	// It only arbitrates disputed questions; it never votes.
	DecisionProviderCodex = "codex"
)

// DefaultBriefMinResponses is how many decision providers must answer before
// `wb brief check` may report READY, when briefs.check.min_responses is unset.
const DefaultBriefMinResponses = 2

// DefaultBriefArbiter is the profile name used as arbiter when
// briefs.check.arbiter is absent, provided such a profile is configured.
const DefaultBriefArbiter = "luna"

// Arbitration modes for briefs.check.arbitrate and --arbitrate.
const (
	BriefArbitrateDecisive = "decisive"
	BriefArbitrateAlways   = "always"
	BriefArbitrateNever    = "never"
)

// BriefArbitrateModes lists the arbitration modes in a stable order.
func BriefArbitrateModes() []string {
	return []string{BriefArbitrateDecisive, BriefArbitrateAlways, BriefArbitrateNever}
}

// approvedArbiterModels is the code-level allowlist of models the host codex
// arbiter may run. The founder approved the host exception for Luna only, so
// configuration can never widen it.
var approvedArbiterModels = []string{"gpt-6-luna"}

// IsApprovedArbiterModel reports whether model may run as the host arbiter.
func IsApprovedArbiterModel(model string) bool {
	return slices.Contains(approvedArbiterModels, model)
}

// SupportedDecisionProviders lists the closed provider set in a stable order.
func SupportedDecisionProviders() []string {
	return []string{DecisionProviderGemini, DecisionProviderTypesafe, DecisionProviderCodex}
}

// DecisionProfile is one named decision model: a single read-only judgment,
// not a worker. It is deliberately separate from agents.profiles, which run
// writing agents inside the mandatory execution sandbox.
type DecisionProfile struct {
	Provider string
	Model    string
	// APIKeyEnv is the *name* of the environment variable holding an HTTP
	// provider's key. The value is read at call time, never logged or kept.
	APIKeyEnv string
	// Effort is the codex reasoning effort, passed through verbatim.
	Effort string
	// Timeout bounds one call to this profile; zero means the command's
	// --timeout.
	Timeout time.Duration
	// MaxInputBytes bounds the diff `wb task check` sends this profile; zero
	// means DefaultDecisionMaxInputBytes.
	MaxInputBytes int
}

// DefaultDecisionMaxInputBytes is the diff size a decision profile receives
// whole when max_input_bytes is unset: the size at which Jev answered
// accurately (spec/features/task-check#req:large-diffs).
const DefaultDecisionMaxInputBytes = 32 << 10

// InputLimit is the profile's diff byte limit, the default when unset.
func (profile DecisionProfile) InputLimit() int {
	if profile.MaxInputBytes > 0 {
		return profile.MaxInputBytes
	}
	return DefaultDecisionMaxInputBytes
}

// Votes reports whether the profile is a voter. Codex profiles only arbitrate.
func (profile DecisionProfile) Votes() bool { return profile.Provider != DecisionProviderCodex }

type decisionProfileSection struct {
	Provider  string `yaml:"provider"`
	Model     string `yaml:"model"`
	APIKeyEnv string `yaml:"api_key_env"`
	Effort    string `yaml:"effort"`
	Timeout   string `yaml:"timeout"`
	// MaxInputBytes is a pointer so an explicit 0 is refused, not defaulted.
	MaxInputBytes *int `yaml:"max_input_bytes"`
}

// Decisions is wb.yaml's decisions: section.
type Decisions struct {
	Profiles map[string]DecisionProfile
}

// ProfileNames lists the configured profile names in a stable order.
func (decisions Decisions) ProfileNames() []string {
	names := make([]string, 0, len(decisions.Profiles))
	for name := range decisions.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// DistinctVoters keeps the first profile of each provider and model, so two
// aliases of one model never give two votes. aliases maps each dropped name to
// the kept one; a repeated name is dropped silently.
func (decisions Decisions) DistinctVoters(names []string) (kept []string, aliases map[string]string) {
	aliases = map[string]string{}
	byModel := map[[2]string]string{}
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		profile := decisions.Profiles[name]
		identity := [2]string{profile.Provider, profile.Model}
		if first, ok := byModel[identity]; ok {
			aliases[name] = first
			continue
		}
		byModel[identity] = name
		kept = append(kept, name)
	}
	return kept, aliases
}

// VoterNames lists the configured voting profiles in a stable order.
func (decisions Decisions) VoterNames() []string {
	var names []string
	for _, name := range decisions.ProfileNames() {
		if decisions.Profiles[name].Votes() {
			names = append(names, name)
		}
	}
	return names
}

// Briefs is wb.yaml's briefs: section.
type Briefs struct {
	// Standard is the absolute path of the questions file `wb brief check`
	// asks when no --standard is given.
	Standard string
	// CheckProfiles are the voting profiles asked in parallel; empty means
	// every configured voting profile.
	CheckProfiles []string
	// MinResponses is how many distinct voters must answer before READY is
	// allowed; the arbiter never counts.
	MinResponses int
	// MinResponsesSet records an explicit min_responses, the only way to get
	// 1 (which the command warns about).
	MinResponsesSet bool
	// Arbiter is the codex profile asked to settle disputed questions; empty
	// means no arbiter.
	Arbiter string
	// Arbitrate is the arbitration mode: decisive (the default), always or
	// never.
	Arbitrate string
	// Store is the directory holding the check records; empty means
	// <WB home>/briefs.
	Store string
}

type briefsSection struct {
	Standard string `yaml:"standard"`
	Check    struct {
		Profiles     []string `yaml:"profiles"`
		MinResponses *int     `yaml:"min_responses"`
		Arbiter      *string  `yaml:"arbiter"`
		Arbitrate    string   `yaml:"arbitrate"`
		Store        string   `yaml:"store"`
	} `yaml:"check"`
}

// LoadDecisions reads the decisions: and briefs: sections from path. An absent
// file or section is not an error: it yields no profiles and no standard, so
// the command can name exactly what is missing.
func LoadDecisions(path string) (Decisions, Briefs, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		raw, err = nil, nil
	}
	if err != nil {
		return Decisions{}, Briefs{}, fmt.Errorf("read config %s: %w", path, err)
	}
	home, _ := os.UserHomeDir()
	decisions, briefs, err := parseDecisions(raw, home)
	if err != nil {
		return Decisions{}, Briefs{}, fmt.Errorf("config %s: %w", path, err)
	}
	return decisions, briefs, nil
}

// parseDecisions decodes both sections strictly: an unknown key or an invalid
// value is an error, never a silent default.
func parseDecisions(raw []byte, home string) (Decisions, Briefs, error) {
	var file struct {
		Decisions yaml.Node `yaml:"decisions"`
		Briefs    yaml.Node `yaml:"briefs"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return Decisions{}, Briefs{}, fmt.Errorf("parse config: %w", err)
	}
	var decisionsRaw struct {
		Profiles map[string]decisionProfileSection `yaml:"profiles"`
	}
	if err := decodeStrict(&file.Decisions, &decisionsRaw); err != nil {
		return Decisions{}, Briefs{}, fmt.Errorf("parse decisions section: %w", err)
	}
	var briefsRaw briefsSection
	if err := decodeStrict(&file.Briefs, &briefsRaw); err != nil {
		return Decisions{}, Briefs{}, fmt.Errorf("parse briefs section: %w", err)
	}
	decisions := Decisions{Profiles: map[string]DecisionProfile{}}
	for name, section := range decisionsRaw.Profiles {
		profile, err := decisionProfile(name, section)
		if err != nil {
			return Decisions{}, Briefs{}, err
		}
		decisions.Profiles[name] = profile
	}
	briefs, err := parseBriefs(briefsRaw, decisions, home)
	if err != nil {
		return Decisions{}, Briefs{}, err
	}
	return decisions, briefs, nil
}

func parseBriefs(raw briefsSection, decisions Decisions, home string) (Briefs, error) {
	standard, err := resolveAbsolutePath("briefs.standard", strings.TrimSpace(raw.Standard), home)
	if err != nil {
		return Briefs{}, err
	}
	store, err := resolveAbsolutePath("briefs.check.store", strings.TrimSpace(raw.Check.Store), home)
	if err != nil {
		return Briefs{}, err
	}
	briefs := Briefs{Standard: standard, MinResponses: DefaultBriefMinResponses, Arbitrate: BriefArbitrateDecisive, Store: store}
	for _, name := range raw.Check.Profiles {
		if err := RequireVoter(decisions, name); err != nil {
			return Briefs{}, fmt.Errorf("briefs.check.profiles: %w", err)
		}
		briefs.CheckProfiles = append(briefs.CheckProfiles, name)
	}
	if raw.Check.MinResponses != nil {
		if *raw.Check.MinResponses < 1 {
			return Briefs{}, fmt.Errorf("briefs.check.min_responses must be at least 1, got %d", *raw.Check.MinResponses)
		}
		briefs.MinResponses = *raw.Check.MinResponses
		briefs.MinResponsesSet = true
	}
	if mode := strings.TrimSpace(raw.Check.Arbitrate); mode != "" {
		if !slices.Contains(BriefArbitrateModes(), mode) {
			return Briefs{}, fmt.Errorf("briefs.check.arbitrate %q must be one of %s", mode, strings.Join(BriefArbitrateModes(), ", "))
		}
		briefs.Arbitrate = mode
	}
	switch {
	case raw.Check.Arbiter == nil:
		// Absent: the conventional profile arbitrates if it is configured.
		if profile, ok := decisions.Profiles[DefaultBriefArbiter]; ok && !profile.Votes() {
			briefs.Arbiter = DefaultBriefArbiter
		}
	case strings.TrimSpace(*raw.Check.Arbiter) != "":
		name := strings.TrimSpace(*raw.Check.Arbiter)
		profile, ok := decisions.Profiles[name]
		if !ok || profile.Votes() {
			return Briefs{}, fmt.Errorf("briefs.check.arbiter %q must name a configured codex decision profile", name)
		}
		briefs.Arbiter = name
	}
	return briefs, nil
}

// RequireVoter reports whether name is a configured voting profile.
func RequireVoter(decisions Decisions, name string) error {
	profile, ok := decisions.Profiles[name]
	if !ok {
		return fmt.Errorf("%q is not a configured decision profile; configured profiles: %s", name, describeNames(decisions.ProfileNames()))
	}
	if !profile.Votes() {
		return fmt.Errorf("%q is a codex profile, which only arbitrates and cannot vote", name)
	}
	return nil
}

// decodeStrict decodes one section node with unknown keys rejected. An absent
// section leaves target at its zero value.
func decodeStrict(node *yaml.Node, target any) error {
	if node.Kind == 0 {
		return nil
	}
	// The node came from a successful parse, so re-emitting it cannot fail.
	subtree, _ := yaml.Marshal(node)
	decoder := yaml.NewDecoder(bytes.NewReader(subtree))
	decoder.KnownFields(true)
	if err := decoder.Decode(target); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// MaxProfileText is the most bytes a decision profile's name or model may
// hold.
const MaxProfileText = 128

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// decisionProfile validates one profile against its provider's needs: an HTTP
// provider takes the name of its key's environment variable and no effort;
// codex authenticates itself and takes no key name.
func decisionProfile(name string, section decisionProfileSection) (DecisionProfile, error) {
	field := "decisions.profiles." + name
	if strings.TrimSpace(name) == "" || strings.Contains(name, ",") {
		return DecisionProfile{}, fmt.Errorf("decisions.profiles: profile name %q must be non-empty and contain no comma", name)
	}
	profile := DecisionProfile{
		Provider:  strings.TrimSpace(section.Provider),
		Model:     strings.TrimSpace(section.Model),
		APIKeyEnv: strings.TrimSpace(section.APIKeyEnv),
		Effort:    strings.TrimSpace(section.Effort),
	}
	switch profile.Provider {
	case DecisionProviderGemini, DecisionProviderTypesafe:
		if !envNamePattern.MatchString(profile.APIKeyEnv) {
			return DecisionProfile{}, fmt.Errorf("%s.api_key_env must name the environment variable holding the key (for example GEMINI_API_KEY)", field)
		}
		if profile.Effort != "" {
			return DecisionProfile{}, fmt.Errorf("%s.effort applies only to the codex provider", field)
		}
	case DecisionProviderCodex:
		if profile.APIKeyEnv != "" {
			return DecisionProfile{}, fmt.Errorf("%s.api_key_env does not apply to the codex provider, which authenticates through codex itself", field)
		}
	default:
		return DecisionProfile{}, fmt.Errorf("%s.provider %q is not supported; supported providers: %s", field, profile.Provider, strings.Join(SupportedDecisionProviders(), ", "))
	}
	if profile.Model == "" {
		return DecisionProfile{}, fmt.Errorf("%s.model is required", field)
	}
	// Both are repeated on every vote a check records: bounded, so a record's
	// size can be estimated before any model is asked.
	if len(name) > MaxProfileText {
		return DecisionProfile{}, fmt.Errorf("decisions.profiles: profile name %.40q... is %d bytes; at most %d", name, len(name), MaxProfileText)
	}
	if len(profile.Model) > MaxProfileText {
		return DecisionProfile{}, fmt.Errorf("%s.model is %d bytes; at most %d", field, len(profile.Model), MaxProfileText)
	}
	if timeout := strings.TrimSpace(section.Timeout); timeout != "" {
		parsed, err := time.ParseDuration(timeout)
		if err != nil || parsed <= 0 {
			return DecisionProfile{}, fmt.Errorf("%s.timeout must be a positive Go duration such as 30s, got %q", field, timeout)
		}
		profile.Timeout = parsed
	}
	if section.MaxInputBytes != nil {
		if *section.MaxInputBytes < 1 {
			return DecisionProfile{}, fmt.Errorf("%s.max_input_bytes must be at least 1, got %d", field, *section.MaxInputBytes)
		}
		profile.MaxInputBytes = *section.MaxInputBytes
	}
	return profile, nil
}

// resolveAbsolutePath expands a leading "~/" and requires an absolute path:
// a relative one would depend on whichever directory the command runs from.
func resolveAbsolutePath(field, value, home string) (string, error) {
	if value == "" {
		return "", nil
	}
	if strings.HasPrefix(value, "~/") && home != "" {
		value = filepath.Join(home, value[2:])
	}
	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("%s %q must be an absolute path or start with ~/", field, value)
	}
	return filepath.Clean(value), nil
}

func describeNames(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}
