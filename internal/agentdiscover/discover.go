// Package agentdiscover provides bounded, opt-in local discovery of
// independently launched, unregistered coding-agent sessions (Effort 004b).
//
// Privacy and determinism contract:
//   - Disabled by default (Options.Enabled must be explicitly true).
//   - Reads ONLY small allowlisted session-metadata JSON files for the three
//     primary daily-driver runtimes (claude-code, codex, antigravity).
//   - NEVER reads prompt text, conversation transcripts (*.jsonl), command-line
//     arguments, or environment variables.
//   - Maps each discovered session strictly to a known WB worktree via clean
//     path boundary matching, skips already-registered PIDs and non-live PIDs,
//     and tags every match with ProvenanceDiscoveredInferred.
package agentdiscover

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// ProvenanceDiscoveredInferred explicitly marks every session surfaced by
	// this package so callers and UIs never confuse it with an explicitly
	// registered WB session.
	ProvenanceDiscoveredInferred = "discovered (inferred)"

	RuntimeClaudeCode  = "claude-code"
	RuntimeCodex       = "codex"
	RuntimeAntigravity = "antigravity"

	DefaultMaxFilesPerRuntime = 64
	DefaultMaxSessions        = 64
	DefaultMaxMetadataBytes   = 32 * 1024
)

// WorktreeRef identifies one known WB worktree to correlate against a
// discovered session's working directory.
type WorktreeRef struct {
	ID         string
	Repository string
	Task       string
	Path       string
}

// Options controls bounded opt-in discovery.
type Options struct {
	// Enabled must be true to perform any filesystem inspection.
	Enabled bool
	// HomeDir overrides the user's home directory; required when Enabled is true.
	HomeDir string
	// Worktrees is the set of discovered WB worktrees used for cwd matching.
	Worktrees []WorktreeRef
	// RegisteredPIDs lists PIDs already tracked by `wb session register` so they
	// are never duplicated as inferred discoveries.
	RegisteredPIDs map[int]bool
	// IsPIDAlive optionally filters out stale session metadata files whose PID
	// is no longer running. When nil, PID liveness filtering is skipped.
	IsPIDAlive func(pid int) bool
	// MaxFilesPerRuntime bounds metadata files read per runtime directory.
	MaxFilesPerRuntime int
	// MaxSessions bounds total discovered sessions returned.
	MaxSessions int
	// MaxMetadataBytes bounds bytes read from any single metadata file.
	MaxMetadataBytes int64
}

// DiscoveredSession is the sanitized, privacy-safe summary of one unregistered
// agent session correlated to a WB worktree. It intentionally omits prompts,
// transcripts, environment variables, and raw host filesystem paths.
type DiscoveredSession struct {
	Runtime    string `json:"runtime"`
	Provenance string `json:"provenance"`
	SessionID  string `json:"session_id,omitempty"`
	PID        int    `json:"pid"`
	WorktreeID string `json:"worktree_id"`
	Repository string `json:"repository"`
	Task       string `json:"task"`
	Model      string `json:"model,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
}

// Result is the deterministic output of Discover.
type Result struct {
	Enabled   bool                `json:"enabled"`
	Sessions  []DiscoveredSession `json:"sessions,omitempty"`
	Truncated bool                `json:"truncated,omitempty"`
}

type runtimeSource struct {
	runtime string
	relDir  string
}

func defaultSources() []runtimeSource {
	return []runtimeSource{
		{runtime: RuntimeClaudeCode, relDir: filepath.Join(".claude", "sessions")},
		{runtime: RuntimeCodex, relDir: filepath.Join(".codex", "sessions", "meta")},
		{runtime: RuntimeAntigravity, relDir: filepath.Join(".gemini", "antigravity", "sessions")},
	}
}

// rawSessionMeta captures ONLY allowlisted non-sensitive metadata fields.
// Unknown fields (such as prompts, messages, env, or transcripts) are ignored
// by json.Unmarshal and never retained.
type rawSessionMeta struct {
	PID          int    `json:"pid"`
	CWD          string `json:"cwd"`
	SessionID    string `json:"session_id"`
	SessionIDAlt string `json:"sessionId"`
	Model        string `json:"model"`
	StartedAt    string `json:"started_at"`
	StartedAtAlt string `json:"startedAt"`
}

// Discover performs bounded opt-in local discovery of unregistered agent
// sessions matching known WB worktrees.
func Discover(opts Options) Result {
	if !opts.Enabled || strings.TrimSpace(opts.HomeDir) == "" || len(opts.Worktrees) == 0 {
		return Result{Enabled: opts.Enabled}
	}
	maxFiles := opts.MaxFilesPerRuntime
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFilesPerRuntime
	}
	maxSessions := opts.MaxSessions
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	maxBytes := opts.MaxMetadataBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxMetadataBytes
	}

	normalizedWorktrees := normalizeWorktrees(opts.Worktrees)
	if len(normalizedWorktrees) == 0 {
		return Result{Enabled: true}
	}

	result := Result{Enabled: true}
	seenKey := make(map[string]bool)

	for _, source := range defaultSources() {
		dir := filepath.Join(opts.HomeDir, source.relDir)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		readCount := 0
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			if readCount >= maxFiles {
				result.Truncated = true
				break
			}
			readCount++
			meta, ok := readBoundedMetadata(filepath.Join(dir, entry.Name()), maxBytes)
			if !ok {
				continue
			}
			if meta.PID <= 0 || opts.RegisteredPIDs[meta.PID] {
				continue
			}
			if opts.IsPIDAlive != nil && !opts.IsPIDAlive(meta.PID) {
				continue
			}
			wt, matched := matchWorktree(meta.CWD, normalizedWorktrees)
			if !matched {
				continue
			}
			dedup := source.runtime + ":" + wt.ID + ":" + strings.TrimSpace(meta.sessionID()) + ":" + itoa(meta.PID)
			if seenKey[dedup] {
				continue
			}
			seenKey[dedup] = true

			if len(result.Sessions) >= maxSessions {
				result.Truncated = true
				break
			}
			result.Sessions = append(result.Sessions, DiscoveredSession{
				Runtime:    source.runtime,
				Provenance: ProvenanceDiscoveredInferred,
				SessionID:  sanitizeToken(meta.sessionID(), 64),
				PID:        meta.PID,
				WorktreeID: wt.ID,
				Repository: wt.Repository,
				Task:       wt.Task,
				Model:      sanitizeToken(meta.Model, 80),
				StartedAt:  sanitizeToken(meta.startedAt(), 40),
			})
		}
	}

	sort.Slice(result.Sessions, func(i, j int) bool {
		a, b := result.Sessions[i], result.Sessions[j]
		if a.Runtime != b.Runtime {
			return a.Runtime < b.Runtime
		}
		if a.WorktreeID != b.WorktreeID {
			return a.WorktreeID < b.WorktreeID
		}
		return a.PID < b.PID
	})
	return result
}

func (m rawSessionMeta) sessionID() string {
	if s := strings.TrimSpace(m.SessionID); s != "" {
		return s
	}
	return strings.TrimSpace(m.SessionIDAlt)
}

func (m rawSessionMeta) startedAt() string {
	if s := strings.TrimSpace(m.StartedAt); s != "" {
		return s
	}
	return strings.TrimSpace(m.StartedAtAlt)
}

func readBoundedMetadata(path string, maxBytes int64) (rawSessionMeta, bool) {
	file, err := os.Open(path)
	if err != nil {
		return rawSessionMeta{}, false
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return rawSessionMeta{}, false
	}
	var meta rawSessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return rawSessionMeta{}, false
	}
	return meta, true
}

func normalizeWorktrees(in []WorktreeRef) []WorktreeRef {
	out := make([]WorktreeRef, 0, len(in))
	for _, wt := range in {
		cleaned := strings.TrimSpace(wt.Path)
		if cleaned == "" {
			continue
		}
		wt.Path = filepath.Clean(cleaned)
		out = append(out, wt)
	}
	// Longest path first so nested worktrees match the most specific root.
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].Path) != len(out[j].Path) {
			return len(out[i].Path) > len(out[j].Path)
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func matchWorktree(rawCWD string, worktrees []WorktreeRef) (WorktreeRef, bool) {
	cwd := strings.TrimSpace(rawCWD)
	if cwd == "" {
		return WorktreeRef{}, false
	}
	cleanCWD := filepath.Clean(cwd)
	sep := string(filepath.Separator)
	for _, wt := range worktrees {
		if cleanCWD == wt.Path || strings.HasPrefix(cleanCWD, wt.Path+sep) {
			return wt, true
		}
	}
	return WorktreeRef{}, false
}

func sanitizeToken(raw string, maxLen int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) > maxLen {
		trimmed = trimmed[:maxLen]
	}
	return trimmed
}

func itoa(n int) string {
	// Small non-negative PID formatting without pulling strconv just for one key.
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
