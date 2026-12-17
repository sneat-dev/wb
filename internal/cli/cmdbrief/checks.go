package cmdbrief

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/cli/shared"
)

// sha256Pattern is a brief digest given directly instead of the brief file.
var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkSummary is one line of wb brief checks: what the check decided, never
// the brief or the reasoning.
type checkSummary struct {
	CheckID     string    `json:"check_id"`
	Time        time.Time `json:"time"`
	Status      string    `json:"status"`
	Verdict     string    `json:"verdict,omitempty"`
	Responses   int       `json:"responses"`
	Arbitrate   string    `json:"arbitrate"`
	AgreedNo    []string  `json:"agreed_no"`
	Disputed    []string  `json:"disputed"`
	BriefSHA256 string    `json:"brief_sha256"`
	Standard    string    `json:"standard_sha256"`
}

func newChecksCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var configPath string
	var jsonOut bool
	command := &cobra.Command{
		Use:   "checks <brief-file|sha256>",
		Short: "List every recorded check of one brief, newest first",
		Long: strings.TrimSpace(`
List the checks wb brief check recorded for one brief, newest first: the
brief is a file (or - for stdin), whose exact bytes are digested, or its
sha256 as 64 lowercase hex digits, such as the brief_sha256 of a check or a
worktree's archived brief. Each line names the check ID for wb brief show.
No brief text or arbiter reasoning is printed.

Exit codes: 0 listed (an empty list when the brief was never checked), 1 the
store could not be read, 2 usage.
`),
		Example: "  wb brief checks task.md\n  wb brief checks 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --format json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			digest := args[0]
			state, err := openSession(runtime, deps, configPath)
			if err != nil {
				return err
			}
			if !sha256Pattern.MatchString(digest) {
				raw, err := readInput(cmd.InOrStdin(), deps.ReadFile, args[0], "brief")
				if err != nil {
					return runtime.ExitError(shared.ExitUsage, err.Error())
				}
				sum := sha256.Sum256(raw)
				digest = hex.EncodeToString(sum[:])
			}
			checks, err := state.store.ChecksForBrief(digest)
			if err != nil {
				return runtime.ExitError(shared.ExitFindings, err.Error())
			}
			summaries := make([]checkSummary, 0, len(checks))
			for _, check := range checks {
				summaries = append(summaries, checkSummary{
					CheckID: check.CheckID, Time: check.Time, Status: check.Status, Verdict: check.Verdict,
					Responses: check.Responses, Arbitrate: check.Arbitrate, AgreedNo: check.AgreedNo, Disputed: check.Disputed,
					BriefSHA256: check.Brief.SHA256, Standard: check.StandardSHA256,
				})
			}
			if jsonOut {
				return writeJSON(cmd.OutOrStdout(), summaries)
			}
			_, err = io.WriteString(cmd.OutOrStdout(), renderChecks(digest, summaries))
			return err
		},
	}
	command.Flags().StringVar(&configPath, "config", "", "path to wb.yaml (default: ~/.config/wb/wb.yaml)")
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

func renderChecks(digest string, summaries []checkSummary) string {
	if len(summaries) == 0 {
		return fmt.Sprintf("brief %s has no recorded check\n", digest)
	}
	var text strings.Builder
	table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "TIME\tCHECK\tVERDICT\tAGREED NO\tDISPUTED")
	for _, summary := range summaries {
		verdict := summary.Verdict
		if verdict == "" {
			verdict = strings.ToUpper(summary.Status)
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", summary.Time.Format(time.RFC3339), summary.CheckID, verdict, listCell(summary.AgreedNo), listCell(summary.Disputed))
	}
	_ = table.Flush()
	return text.String()
}

func listCell(keys []string) string {
	if len(keys) == 0 {
		return "-"
	}
	return strings.Join(keys, ",")
}
