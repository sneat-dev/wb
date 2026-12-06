package agents

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// claudeCodeHarness adapts Claude Code's non-interactive `--print` stream-json
// protocol (`claude --print --output-format stream-json --verbose`). Prompts
// travel on stdin so task text never appears in argv or the process table.
type claudeCodeHarness struct{}

func (claudeCodeHarness) Name() string { return HarnessClaudeCode }

func (claudeCodeHarness) Capabilities() HarnessCapabilities {
	return HarnessCapabilities{
		Harness:      HarnessClaudeCode,
		JSONEvents:   true,
		TaskDelivery: TaskDeliveryStdin,
		TokenUsage:   UsageFromEvents,
		Cost:         CostHarnessEstimated,
		Effort:       EffortConfig,
		Credential:   CredentialHarnessStore,
		Isolation:    IsolationUserHome,
	}
}

func (claudeCodeHarness) Prepare(launch Launch) (HarnessLaunch, error) {
	if strings.TrimSpace(launch.WorktreeDir) == "" {
		return HarnessLaunch{}, fmt.Errorf("claude-code launch requires a working directory")
	}
	model := strings.TrimSpace(launch.Model)
	if model == "" {
		return HarnessLaunch{}, fmt.Errorf("claude-code launch requires a model")
	}
	if strings.TrimSpace(launch.Task) == "" {
		return HarnessLaunch{}, fmt.Errorf("claude-code launch requires a task")
	}
	permissionMode := "acceptEdits"
	if launch.ReadOnly {
		permissionMode = "plan"
	}
	// Never pass --dangerously-skip-permissions for unattended runs: keep
	// Claude Code's explicit permission modes (plan for read-only, acceptEdits
	// for workspace edits) and disable session persistence for ephemeral runs.
	argv := []string{
		"--print",
		"--output-format", "stream-json",
		"--verbose",
		"--no-session-persistence",
		"--permission-mode", permissionMode,
		"--model", model,
	}
	if effort := strings.TrimSpace(launch.Effort); effort != "" {
		argv = append(argv, "--effort", effort)
	}
	return HarnessLaunch{
		Argv:        argv,
		Stdin:       launch.Task,
		SplitStderr: true,
	}, nil
}

type claudeCodeUsage struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
}

type claudeCodeContentBlock struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	Input *struct {
		Command string `json:"command"`
	} `json:"input"`
}

type claudeCodeEvent struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
	Message *struct {
		Content []claudeCodeContentBlock `json:"content"`
	} `json:"message"`
	TotalCostUSD *float64         `json:"total_cost_usd"`
	Usage        *claudeCodeUsage `json:"usage"`
	Error        *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// readClaudeCode parses Claude Code's NDJSON stream-json events, extracting
// tool counts, final message, exact pointer-typed token usage, and honest cost
// provenance (never fabricating $0 for subscription runs).
func readClaudeCode(reader io.Reader, limit int) (HarnessSummary, []string) {
	var summary HarnessSummary
	var actions []string
	var lastText string
	appendAction := func(action string) {
		if limit <= 0 {
			return
		}
		actions = append(actions, condense(action))
		if len(actions) > limit {
			actions = actions[1:]
		}
	}

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), harnessLogLimit)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var event claudeCodeEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			summary.MalformedLines++
			continue
		}
		switch event.Type {
		case "assistant":
			if event.Message == nil {
				continue
			}
			for _, block := range event.Message.Content {
				switch block.Type {
				case "text":
					if text := strings.TrimSpace(block.Text); text != "" {
						lastText = block.Text
					}
				case "tool_use":
					summary.ToolCalls++
					action := "called tool " + block.Name
					if block.Name == "Bash" && block.Input != nil && strings.TrimSpace(block.Input.Command) != "" {
						action = "ran: " + block.Input.Command
					}
					appendAction(action)
				}
			}
		case "result":
			summary.TurnCompleted = !event.IsError && event.Subtype == "success"
			summary.TurnFailed = !summary.TurnCompleted
			if strings.TrimSpace(event.Result) != "" {
				summary.FinalMessage = event.Result
			} else if lastText != "" {
				summary.FinalMessage = lastText
			}
			if summary.TurnFailed {
				summary.Diagnostics = append(summary.Diagnostics, "claude-code result "+event.Subtype+": "+strings.TrimSpace(event.Result))
			}
			var outputTokens int
			if u := event.Usage; u != nil && (u.InputTokens != nil || u.OutputTokens != nil || u.CacheReadInputTokens != nil || u.CacheCreationInputTokens != nil) {
				summary.Tokens = &Tokens{
					Input:      u.InputTokens,
					Output:     u.OutputTokens,
					CacheRead:  u.CacheReadInputTokens,
					CacheWrite: u.CacheCreationInputTokens,
				}
				if u.OutputTokens != nil {
					outputTokens = *u.OutputTokens
				}
			}
			if event.TotalCostUSD != nil {
				if *event.TotalCostUSD == 0 && outputTokens > 0 {
					summary.CostNote = "harness reported zero cost with non-zero tokens (subscription plan); no per-run price was observed"
				} else if *event.TotalCostUSD > 0 {
					cost := *event.TotalCostUSD
					summary.CostUSD = &cost
				}
			}
		case "error":
			summary.TurnFailed = true
			summary.TurnCompleted = false
			if event.Error != nil {
				message := strings.TrimSpace(event.Error.Message)
				if event.Error.Type != "" {
					message = event.Error.Type + ": " + message
				}
				if message != "" {
					summary.Diagnostics = append(summary.Diagnostics, message)
					appendAction("error: " + message)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		summary.TurnFailed = true
		summary.TurnCompleted = false
		summary.Diagnostics = append(summary.Diagnostics, "read claude-code events: "+err.Error())
	}
	return summary, actions
}

func (claudeCodeHarness) Summarize(reader io.Reader) HarnessSummary {
	summary, _ := readClaudeCode(reader, 0)
	return summary
}

func (claudeCodeHarness) Actions(reader io.Reader, limit int) []string {
	_, actions := readClaudeCode(reader, limit)
	return actions
}
