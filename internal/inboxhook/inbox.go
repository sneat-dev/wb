// Package inboxhook supplies advisory model context on harness events.
// The hook never routes using a session ID, path or message from stdin.
package inboxhook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktreerun"
)

type ports struct {
	summary  func(context.Context, worktreecollab.Service, string) (int64, int64, error)
	service  func(string) (worktreecollab.Service, error)
	ancestor func(string, int) (session.Record, bool)
	cacheDir func() (string, error)
}

// Run is fail-open. In particular no diagnostic, input, or permission decision
// may ever be sent back to the model on the hook channel.
func Run(ctx context.Context, root string, input io.Reader, output io.Writer) {
	run(ctx, root, input, output, ports{unread, worktreerun.NewCollaborationService, session.ResolveForProcess, os.UserCacheDir})
}

func run(ctx context.Context, root string, input io.Reader, output io.Writer, p ports) {
	defer func() { _ = recover() }()
	var event struct {
		Name    string `json:"hook_event_name"`
		Session string `json:"session_id"`
		Agent   string `json:"agent_id"`
	}
	// Ignore nested agents sharing their parent's invocation and unexpected events.
	raw, err := io.ReadAll(io.LimitReader(input, 8<<20+1))
	if err != nil || len(raw) > 8<<20 || json.Unmarshal(raw, &event) != nil || event.Session == "" || event.Agent != "" {
		return
	}
	switch event.Name {
	case "SessionStart", "UserPromptSubmit", "PostToolUse":
	default:
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	service, err := p.service(root)
	if err != nil || !service.Store.AllowLegacy {
		return
	}
	home := service.Store.Home
	path := filepath.Join(home, "messageboard", "board.sqlite")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	// The quick ancestor lookup is only a cache hint. A miss must go through
	// the same corroborated caller and roster checks as wb msg inbox.
	record, ok := p.ancestor(filepath.Join(home, session.DirName), os.Getpid())
	if !ok || record.WBSessionID == "" || !matchesSession(record, event.Session) {
		return
	}
	directory, err := p.cacheDir()
	if err != nil {
		return
	}
	key := fingerprint(home, record.WBSessionID)
	// Never cache a timestamp still inside a coarse filesystem write window.
	// The first event outside the window must recheck, even for an equal mtime.
	stamp := info.ModTime().UnixNano()
	if wal, err := os.Stat(path + "-wal"); err == nil {
		stamp = max(stamp, wal.ModTime().UnixNano())
	}
	if time.Since(time.Unix(0, stamp)) < 2*time.Second {
		stamp = 0
	}
	notify(ctx, directory, key, stamp, stamp != 0 && event.Name == "PostToolUse", func() (int64, int64, error) {
		return p.summary(ctx, service, record.WBSessionID)
	}, func(n int64) error {
		text := fmt.Sprintf("WB MessageBoard has %d unread. Run wb msg inbox --unread to review.", n)
		return json.NewEncoder(output).Encode(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": event.Name, "additionalContext": text,
		}})
	})
}

// A single Codex app-server PID can host multiple unrelated threads.
// An unbound registration cannot establish which thread should get mail.
func matchesSession(record session.Record, id string) bool {
	if record.NativeHarnessID != "" {
		return record.NativeHarnessID == id
	}
	return record.Runtime == "claude-code" || record.Runtime == "claude"
}

func unread(ctx context.Context, service worktreecollab.Service, expected string) (int64, int64, error) {
	actor, err := service.Ports.Caller()
	if err != nil || actor != expected {
		return 0, 0, messageboard.ErrDenied
	}
	root := filepath.Dir(service.Store.Home)
	key, err := messageboard.LocalKey(root, false)
	if err != nil {
		return 0, 0, err
	}
	board, err := messageboard.OpenLocal(ctx, root, worktreerun.PilotAuthority{Service: service, Actor: actor}, key)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = board.Close() }()
	return board.UnreadSummary(ctx, actor)
}
