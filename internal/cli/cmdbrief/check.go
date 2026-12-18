package cmdbrief

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// DefaultTimeout bounds one provider call when neither --timeout nor the
// profile's timeout says otherwise.
const DefaultTimeout = 60 * time.Second

// DefaultArbiterTimeout bounds the arbiter call when neither
// --arbiter-timeout nor the arbiter profile's timeout says otherwise.
const DefaultArbiterTimeout = 2 * time.Minute

type checkOptions struct {
	standard       string
	profiles       []string
	consensus      string
	minResponses   int
	arbitrate      string
	timeout        time.Duration
	arbiterTimeout time.Duration
	configPath     string
	originalPrompt string
	worktree       string
	source         string
	tags           []string
	jsonOut        bool
}

func newCheckCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	options := checkOptions{timeout: DefaultTimeout, consensus: briefcheck.RuleUnanimous}
	command := &cobra.Command{
		Use:   "check <file|->",
		Short: "Ask decision models, in parallel, whether a task brief is ready: READY or FIX",
		Long: strings.TrimSpace(`
Ask every voting decision model, in parallel, the typed questions of a
standard about an agent task brief, and report READY or FIX by consensus.

The brief is a file, or - for stdin. The standard is a JSON file of named
questions, from --standard or briefs.standard in wb.yaml. WB ships none:

  {"P_goal": {"type": "noul", "instructions": "Does the brief ...?",
              "criteria": {"true": "...", "false": "..."}},
   "overall": {"type": "score", "instructions": "...", "criteria": ["...", "..."]}}

A noul question is answered with a probability of yes; a model votes yes
above 0.5. A question is agreed when every responding voter votes the same
way (--consensus unanimous, the default) or most do (majority; a tie is
disputed). READY needs every noul question to end yes and at least
min_responses distinct voters (default 2) to answer; profiles naming the
same provider and model are asked once, and the arbiter never counts. Fewer
voters is an error, never READY. Score questions are reported, never
decisive.

When questions are disputed, one arbiter call (briefs.check.arbiter, default
the codex profile named luna when configured; its model must be gpt-6-luna)
sees the brief, the original prompt when known, and only those questions
with each voter's vote and probability, and decides them. --arbitrate
decisive (the default) asks it only when its answers could make the brief
READY: no question is agreed no. always asks it about every dispute, to
collect its reasoning; never does not ask it. In every mode it is asked only
once the voter quorum is met. A lone voter is never arbitrated, and a failed
arbiter leaves FIX. The codex arbiter
runs on the host only as: codex exec -s read-only --skip-git-repo-check -C
<fresh empty private dir>, every feature codex lists disabled, a minimal
environment without the voters' keys, the prompt on stdin, --output-schema
and --arbiter-timeout.

  decisions:
    profiles:
      jev:  {provider: typesafe, model: jev-latest, api_key_env: JEV_API_KEY}
      d2:   {provider: gemini-decisions, model: gemini-decision-2, api_key_env: GEMINI_API_KEY}
      luna: {provider: codex, model: gpt-6-luna, effort: low, timeout: 2m}
  briefs:
    standard: ~/briefs/questions.json
    check: {min_responses: 2, arbiter: luna, arbitrate: decisive}

Keys are read from the named environment variables and never logged. Every
check is appended to a private store (briefs.check.store, default
<WB home>/briefs): the brief and the original prompt in full, the digest of
every request, every answer and the verdict, for wb brief stats.

Before any model is asked, every voter's key variable must be set and the
store must open for appending; otherwise no call is made.

Exit codes: 0 READY, 1 FIX, error (too few voters), a missing key or a store
that cannot be opened, 2 usage.
`),
		Example: "  wb brief check task.md\n  wb brief check - --profile jev,d2 --consensus majority --format json < task.md",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCheck(cmd, runtime, deps, options, args[0])
		},
	}
	flags := command.Flags()
	flags.StringVar(&options.standard, "standard", "", "questions file (default: briefs.standard in wb.yaml)")
	addDecisionFlags(command, &options)
	flags.StringVar(&options.originalPrompt, "original-prompt", "", "file (or -) holding the request the brief was written from (default: the brief's WB worktree's original prompt)")
	flags.StringVar(&options.worktree, "worktree", "", "WB worktree whose original prompt to record (default: the one containing the brief)")
	flags.StringVar(&options.source, "source", "", "where the brief came from, recorded for analysis")
	flags.StringArrayVar(&options.tags, "tag", nil, "label recorded with the check (repeatable)")
	return command
}

// addDecisionFlags registers the flags that choose and bound the decision
// models, shared by wb brief check and wb task check.
func addDecisionFlags(command *cobra.Command, options *checkOptions) {
	flags := command.Flags()
	flags.StringSliceVar(&options.profiles, "profile", nil, "voting decision profiles, comma-separated (default: briefs.check.profiles, else every voting profile)")
	flags.StringVar(&options.consensus, "consensus", briefcheck.RuleUnanimous, "consensus rule: unanimous or majority")
	flags.IntVar(&options.minResponses, "min-responses", 0, "distinct voters that must answer before READY; the arbiter never counts (default: briefs.check.min_responses, else 2)")
	flags.StringVar(&options.arbitrate, "arbitrate", "", "when to call the arbiter: decisive, always or never (default: briefs.check.arbitrate, else decisive)")
	flags.DurationVar(&options.timeout, "timeout", DefaultTimeout, "bound on each voter call (default: the profile's timeout, else 1m)")
	flags.DurationVar(&options.arbiterTimeout, "arbiter-timeout", 0, "bound on the arbiter call (default: the arbiter profile's timeout, else 2m)")
	flags.StringVar(&options.configPath, "config", "", "path to wb.yaml (default: ~/.config/wb/wb.yaml)")
	shared.AddJSONFormatFlags(command, &options.jsonOut)
}

func runCheck(cmd *cobra.Command, runtime shared.Runtime, deps Dependencies, options checkOptions, briefArg string) error {
	usage := func(format string, values ...any) error {
		return runtime.ExitError(shared.ExitUsage, fmt.Sprintf(format, values...))
	}
	if err := validateDecisionOptions(cmd, options); err != nil {
		return usage("%v", err)
	}
	if briefArg == "-" && options.originalPrompt == "-" {
		return usage("the brief and --original-prompt cannot both be read from stdin")
	}
	state, err := openSession(runtime, deps, options.configPath)
	if err != nil {
		return err
	}
	plan, standard, err := buildPlan(cmd, deps, state, options)
	if err != nil {
		return usage("%v", err)
	}
	briefRaw, err := readInput(cmd.InOrStdin(), deps.ReadFile, briefArg, "brief")
	if err != nil {
		return usage("%v", err)
	}
	plan.Brief = string(briefRaw)
	originalPrompt, err := resolveOriginalPrompt(cmd, deps, options, briefArg, runtime.Flags().ProjectsRoot)
	if err != nil {
		return usage("%v", err)
	}
	if originalPrompt != nil {
		plan.OriginalPrompt = &originalPrompt.Text
	}
	// Nothing is paid for until every voter has its key and the store can
	// take the record.
	if err := payable(runtime, deps, state, plan); err != nil {
		return err
	}
	outcome := deps.Run(cmd.Context(), plan, deps.Now)
	record := briefcheck.CheckRecord{
		Kind: briefcheck.KindCheck, CheckID: deps.NewID(), Time: deps.Now().UTC(), WBVersion: deps.Version,
		StandardPath: standard.path, StandardSHA256: standard.sha256,
		Brief: briefcheck.NewText(briefArg, plan.Brief), OriginalPrompt: originalPrompt,
		Source: options.source, Tags: options.tags, Outcome: outcome,
	}
	if err := state.store.Append(record); err != nil {
		// The verdict stands; only its record for later analysis is lost.
		_ = shared.WriteLine(cmd.ErrOrStderr(), "wb brief check: warning: "+err.Error())
	}
	if err := writeCheck(cmd.OutOrStdout(), options.jsonOut, record); err != nil {
		return err
	}
	switch outcome.Status {
	case briefcheck.StatusReady:
		return nil
	case briefcheck.StatusFix:
		return runtime.ExitError(shared.ExitFindings, fmt.Sprintf("brief check: FIX (%d agreed no, %d disputed); see the report above", len(outcome.AgreedNo), len(outcome.Disputed)))
	default:
		return runtime.ExitError(shared.ExitFindings, "brief check failed: "+outcome.Error)
	}
}

// payable refuses, with exit 1, a check that would pay for nothing: a voter
// without its key, or a store that cannot take the record.
func payable(runtime shared.Runtime, deps Dependencies, state session, plan briefcheck.Plan) error {
	for _, voter := range plan.Voters {
		if strings.TrimSpace(deps.Getenv(voter.Profile.APIKeyEnv)) == "" {
			return runtime.ExitError(shared.ExitFindings, fmt.Sprintf("decision profile %q: %s is not set; no model was asked", voter.Name, voter.Profile.APIKeyEnv))
		}
	}
	if err := state.store.Preflight(); err != nil {
		return runtime.ExitError(shared.ExitFindings, err.Error()+"; no model was asked")
	}
	return nil
}

// validateDecisionOptions checks the decision flags before anything is read.
func validateDecisionOptions(cmd *cobra.Command, options checkOptions) error {
	if options.timeout <= 0 {
		return fmt.Errorf("--timeout must be positive, got %s", options.timeout)
	}
	if cmd.Flags().Changed("arbiter-timeout") && options.arbiterTimeout <= 0 {
		return fmt.Errorf("--arbiter-timeout must be positive, got %s", options.arbiterTimeout)
	}
	if (cmd.Flags().Changed("arbitrate") || options.arbitrate != "") && !slices.Contains(wbconfig.BriefArbitrateModes(), options.arbitrate) {
		return fmt.Errorf("--arbitrate must be one of %s, got %q", strings.Join(wbconfig.BriefArbitrateModes(), ", "), options.arbitrate)
	}
	if options.consensus != briefcheck.RuleUnanimous && options.consensus != briefcheck.RuleMajority {
		return fmt.Errorf("--consensus must be unanimous or majority, got %q", options.consensus)
	}
	if cmd.Flags().Changed("min-responses") && options.minResponses < 1 {
		return fmt.Errorf("--min-responses must be at least 1, got %d", options.minResponses)
	}
	return nil
}

type standardFile struct {
	path   string
	sha256 string
}

// buildPlan resolves the standard, the voters, the arbiter and the
// thresholds. Every error is a usage error.
func buildPlan(cmd *cobra.Command, deps Dependencies, state session, options checkOptions) (briefcheck.Plan, standardFile, error) {
	standardPath := options.standard
	if standardPath == "" {
		standardPath = state.briefs.Standard
	}
	if standardPath == "" {
		return briefcheck.Plan{}, standardFile{}, fmt.Errorf("no standard: pass --standard <questions.json> or set briefs.standard in %s", state.configPath)
	}
	if standardPath == "-" {
		return briefcheck.Plan{}, standardFile{}, fmt.Errorf("the standard must be a file, not stdin")
	}
	raw, err := readInput(nil, deps.ReadFile, standardPath, "standard")
	if err != nil {
		return briefcheck.Plan{}, standardFile{}, err
	}
	questions, err := briefcheck.ParseQuestions(raw)
	if err != nil {
		return briefcheck.Plan{}, standardFile{}, fmt.Errorf("standard %s: %w", standardPath, err)
	}
	sum := sha256.Sum256(raw)
	standard := standardFile{path: standardPath, sha256: hex.EncodeToString(sum[:])}
	plan, err := buildDecisions(cmd, deps, state, options)
	if err != nil {
		return briefcheck.Plan{}, standardFile{}, err
	}
	plan.Questions = questions
	return plan, standard, nil
}

// buildDecisions resolves the voters, the arbiter and the thresholds a check
// asks; the questions and what is asked about are the caller's. Every error
// is a usage error.
func buildDecisions(cmd *cobra.Command, deps Dependencies, state session, options checkOptions) (briefcheck.Plan, error) {
	names := options.profiles
	if len(names) == 0 {
		names = state.briefs.CheckProfiles
	}
	if len(names) == 0 {
		names = state.decisions.VoterNames()
	}
	if len(names) == 0 {
		return briefcheck.Plan{}, fmt.Errorf("no voting decision profile is configured in %s; configured profiles: %s", state.configPath, describe(state.decisions.ProfileNames()))
	}
	voterTimeout := func(profile wbconfig.DecisionProfile) time.Duration {
		if profile.Timeout > 0 && !cmd.Flags().Changed("timeout") {
			return profile.Timeout
		}
		return options.timeout
	}
	plan := briefcheck.Plan{Rule: options.consensus, MinResponses: state.briefs.MinResponses, Arbitrate: state.briefs.Arbitrate}
	switch {
	case options.arbitrate != "":
		plan.Arbitrate = options.arbitrate
	case plan.Arbitrate == "":
		plan.Arbitrate = briefcheck.ArbitrateDecisive
	}
	trimmed := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if err := wbconfig.RequireVoter(state.decisions, name); err != nil {
			return briefcheck.Plan{}, fmt.Errorf("--profile: %w", err)
		}
		trimmed = append(trimmed, name)
	}
	distinct, aliases := state.decisions.DistinctVoters(trimmed)
	for _, name := range trimmed {
		if first, ok := aliases[name]; ok {
			_ = shared.WriteLine(cmd.ErrOrStderr(), fmt.Sprintf("%s: note: profile %q is the same model as %q; asked once", cmd.CommandPath(), name, first))
		}
	}
	for _, name := range distinct {
		profile := state.decisions.Profiles[name]
		provider, err := deps.NewProvider(profile)
		if err != nil {
			return briefcheck.Plan{}, fmt.Errorf("decision profile %q: %w", name, err)
		}
		plan.Voters = append(plan.Voters, briefcheck.Voter{Name: name, Profile: profile, Provider: provider, Timeout: voterTimeout(profile)})
	}
	if name := state.briefs.Arbiter; name != "" && plan.Arbitrate != briefcheck.ArbitrateNever {
		profile := state.decisions.Profiles[name]
		arbiter, err := deps.NewArbiter(profile, voterKeyNames(state.decisions))
		if err != nil {
			return briefcheck.Plan{}, fmt.Errorf("arbiter %q: %w", name, err)
		}
		timeout := DefaultArbiterTimeout
		switch {
		case cmd.Flags().Changed("arbiter-timeout"):
			timeout = options.arbiterTimeout
		case profile.Timeout > 0:
			timeout = profile.Timeout
		}
		plan.Arbiter = &briefcheck.ArbiterSpec{Name: name, Profile: profile, Arbiter: arbiter, Timeout: timeout}
	}
	explicitMin := state.briefs.MinResponsesSet
	if cmd.Flags().Changed("min-responses") {
		plan.MinResponses, explicitMin = options.minResponses, true
	}
	if plan.MinResponses > len(plan.Voters) {
		return briefcheck.Plan{}, fmt.Errorf("min_responses %d can never be met by %d distinct voter(s); the arbiter never counts. Lower --min-responses or add a profile", plan.MinResponses, len(plan.Voters))
	}
	if plan.MinResponses == 1 && explicitMin {
		_ = shared.WriteLine(cmd.ErrOrStderr(), cmd.CommandPath()+": warning: min_responses 1 lets one voter decide; its answer is never arbitrated")
	}
	return plan, nil
}

// voterKeyNames lists every configured profile's key variable, sorted.
func voterKeyNames(decisions wbconfig.Decisions) []string {
	var names []string
	for _, name := range decisions.ProfileNames() {
		if key := decisions.Profiles[name].APIKeyEnv; key != "" {
			names = append(names, key)
		}
	}
	return names
}

// resolveOriginalPrompt is the explicit --original-prompt, else the original
// prompt WB recorded for the worktree (--worktree, else the one containing
// the brief), else nil. It is never required.
func resolveOriginalPrompt(cmd *cobra.Command, deps Dependencies, options checkOptions, briefArg, projectsRoot string) (*briefcheck.Text, error) {
	if options.originalPrompt != "" {
		raw, err := readInput(cmd.InOrStdin(), deps.ReadFile, options.originalPrompt, "original prompt")
		if err != nil {
			return nil, err
		}
		text := briefcheck.NewText(options.originalPrompt, string(raw))
		return &text, nil
	}
	dir := options.worktree
	if dir == "" && briefArg != "-" {
		dir = filepath.Dir(briefArg)
	}
	if dir == "" {
		return nil, nil
	}
	body, ok := deps.OriginalPrompt(cmd.Context(), projectsRoot, dir)
	if !ok {
		return nil, nil
	}
	if len(body) > maxInputBytes {
		return nil, fmt.Errorf("the original prompt recorded for %s is larger than %d bytes; pass a shorter one with --original-prompt", dir, maxInputBytes)
	}
	text := briefcheck.NewText("worktree:"+dir, body)
	return &text, nil
}

func describe(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}
