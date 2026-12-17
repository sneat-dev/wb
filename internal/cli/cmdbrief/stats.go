package cmdbrief

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
)

type statsOptions struct {
	since      time.Duration
	disputes   bool
	question   string
	configPath string
	jsonOut    bool
}

func newStatsCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var options statsOptions
	command := &cobra.Command{
		Use:   "stats",
		Short: "Report how past brief checks went: verdicts, questions, models, disputes",
		Long: strings.TrimSpace(`
Report over the private brief-check store: the number of checks and the
READY/FIX/error split; how many checks called the arbiter and how many
disputes decisive mode skipped; per question, the yes rate over decided
outcomes and how often voters disputed it and the arbiter decided it (among
outcomes at least two voters answered; error checks never count); per voting
model (provider and the snapshot it reported), agreement with a shared
consensus, p50/p95 latency, failure share, accuracy against human labels
(wb brief label) and the input, cached, output and reasoning tokens of every
attempt, retries and failures included (unknown counts are reported as
such); the same tokens for the arbiter, and how often it sided with each
model.

Task checks (wb task check) are reported after the brief checks, in their
own section with the same measures; their two requests count as one check.

--disputes lists every arbitrated question newest first with its version,
each voter's probability and the arbiter's answer and reasoning, and reports
per question version the dispute rate and the arbiter's agreement with each
voter: the evidence for which question to rewrite next.

Exit codes: 0 success, 1 the store cannot be read, 2 usage.
`),
		Example: "  wb brief stats --since 168h\n  wb brief stats --disputes --question P_verify --format json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if options.since < 0 {
				return runtime.ExitError(shared.ExitUsage, "--since must not be negative")
			}
			if options.question != "" && !options.disputes {
				return runtime.ExitError(shared.ExitUsage, "--question applies only with --disputes")
			}
			state, err := openSession(runtime, deps, options.configPath)
			if err != nil {
				return err
			}
			records, err := state.store.Read()
			if err != nil {
				return runtime.ExitError(shared.ExitFindings, err.Error())
			}
			var since time.Time
			if options.since > 0 {
				since = deps.Now().Add(-options.since)
			}
			if options.disputes {
				report := briefcheck.Disputes(records, since, options.question)
				if options.jsonOut {
					return writeJSON(cmd.OutOrStdout(), report)
				}
				_, err := io.WriteString(cmd.OutOrStdout(), renderDisputes(report))
				return err
			}
			stats := briefcheck.Aggregate(records, since)
			if options.jsonOut {
				return writeJSON(cmd.OutOrStdout(), stats)
			}
			_, err = io.WriteString(cmd.OutOrStdout(), renderStats(stats))
			return err
		},
	}
	command.Flags().DurationVar(&options.since, "since", 0, "only checks recorded within this long ago (default: all)")
	command.Flags().BoolVar(&options.disputes, "disputes", false, "list arbitrated questions and dispute rates per question version")
	command.Flags().StringVar(&options.question, "question", "", "with --disputes, only this question key")
	command.Flags().StringVar(&options.configPath, "config", "", "path to wb.yaml (default: ~/.config/wb/wb.yaml)")
	shared.AddJSONFormatFlags(command, &options.jsonOut)
	return command
}

func rate(ratio briefcheck.Ratio) string {
	if ratio.Rate == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f%% (%d/%d)", *ratio.Rate*100, ratio.Hits, ratio.Total)
}

func renderStats(stats briefcheck.Stats) string {
	var text strings.Builder
	fmt.Fprintf(&text, "%d checks: %d ready, %d fix, %d error; %d labelled answers\n", stats.Checks, stats.Ready, stats.Fix, stats.Error, stats.Labels)
	fmt.Fprintf(&text, "arbiter called in %d check(s), skipped in %d\n", stats.Arbitrations, stats.ArbitrationsSkipped)
	if stats.SkippedLines > 0 {
		fmt.Fprintf(&text, "%d unreadable store line(s) skipped\n", stats.SkippedLines)
	}
	if len(stats.Questions) > 0 {
		text.WriteString("\n")
		table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(table, "QUESTION\tYES\tDISPUTED\tARBITRATED")
		for _, question := range stats.Questions {
			_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", question.Key, rate(question.Yes), rate(question.Disputed), rate(question.Arbitrated))
		}
		_ = table.Flush()
	}
	if len(stats.Models) > 0 {
		text.WriteString("\n")
		table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(table, "MODEL\tPROFILES\tAGREEMENT\tP50\tP95\tFAILED\tACCURACY\tTOKENS (in/cached/out/reasoning)")
		for _, model := range stats.Models {
			_, _ = fmt.Fprintf(table, "%s/%s\t%s\t%s\t%dms\t%dms\t%s\t%s\t%s\n", model.Provider, model.Model, strings.Join(model.Profiles, ","), rate(model.Agreement), model.LatencyP50MS, model.LatencyP95MS, rate(model.Failed), rate(model.Accuracy), tokensText(model.Tokens))
		}
		_ = table.Flush()
	}
	if arbiter := stats.Arbiter; arbiter != nil {
		fmt.Fprintf(&text, "\narbiter: failed %s, p50 %dms, p95 %dms, accuracy %s, tokens %s\n", rate(arbiter.Failed), arbiter.LatencyP50MS, arbiter.LatencyP95MS, rate(arbiter.Accuracy), tokensText(arbiter.Tokens))
		for _, name := range sortedKeys(arbiter.SidedWith) {
			fmt.Fprintf(&text, "  sided with %s: %s\n", name, rate(arbiter.SidedWith[name]))
		}
	}
	fmt.Fprintf(&text, "consensus accuracy: %s\n", rate(stats.ConsensusAccuracy))
	if stats.Tasks != nil {
		text.WriteString("\ntask checks (wb task check)\n")
		text.WriteString(renderStats(*stats.Tasks))
	}
	return text.String()
}

func renderDisputes(report briefcheck.DisputeReport) string {
	var text strings.Builder
	table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "QUESTION\tVERSION\tDISPUTED\tARBITER AGREES WITH")
	for _, version := range report.Versions {
		var agreement []string
		for _, name := range sortedKeys(version.ArbiterAgreement) {
			agreement = append(agreement, name+" "+rate(version.ArbiterAgreement[name]))
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", version.Question, shortVersion(version.Version), rate(version.Disputed), strings.Join(agreement, ", "))
	}
	_ = table.Flush()
	for _, item := range report.Cases {
		fmt.Fprintf(&text, "\n%s  %s@%s  %s  brief %s\n", item.Time.Format(time.RFC3339), item.Question, shortVersion(item.Version), item.CheckID, shortVersion(item.BriefSHA256))
		fmt.Fprintf(&text, "  voters: %s\n", votesText(item.Votes))
		if item.ArbiterYes == nil {
			fmt.Fprintf(&text, "  arbiter %s failed: %s\n", item.ArbiterModel, item.ArbiterError)
			continue
		}
		fmt.Fprintf(&text, "  arbiter %s: %s. %s\n", item.ArbiterModel, yesNo(*item.ArbiterYes), item.ArbiterWhy)
	}
	return text.String()
}

// tokensText prints in/cached/out/reasoning totals over the attempts, each
// with the number of attempts that did not report it.
func tokensText(totals briefcheck.TokenTotals) string {
	part := func(total briefcheck.TokenTotal) string {
		if total.Unknown == 0 {
			return fmt.Sprintf("%d", total.Known)
		}
		return fmt.Sprintf("%d(+%d?)", total.Known, total.Unknown)
	}
	return fmt.Sprintf("%s/%s/%s/%s over %d attempt(s)", part(totals.Input), part(totals.CachedInput), part(totals.Output), part(totals.Reasoning), totals.Attempts)
}

func shortVersion(digest string) string {
	if len(digest) > 12 {
		return digest[:12]
	}
	return digest
}

func sortedKeys(ratios map[string]briefcheck.Ratio) []string {
	keys := make([]string, 0, len(ratios))
	for key := range ratios {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
