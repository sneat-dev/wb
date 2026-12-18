//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// terminalQueries are the requests Lip Gloss writes to a terminal to learn
// its background colour: OSC 11 and the DA1 device-attributes query.
var terminalQueries = []string{"\x1b]11;?", "\x1b[c"}

// TestTerminalQueryPTYHelper is the process TestOnlyHelpQueriesTheTerminal
// runs on a pseudo-terminal: wb's real entry point on the real descriptors.
func TestTerminalQueryPTYHelper(t *testing.T) {
	args, ok := os.LookupEnv("WB_TERMINAL_QUERY_ARGS")
	if !ok {
		t.Skip("helper process for TestOnlyHelpQueriesTheTerminal")
	}
	os.Exit(dispatch(strings.Split(args, "\x1f"), os.Stdin, os.Stdout, os.Stderr))
}

// runOnPTY runs wb with args on a pseudo-terminal that answers a background
// query only when answer is set, and returns everything wb wrote to it.
func runOnPTY(t *testing.T, answer bool, args ...string) (string, time.Duration) {
	t.Helper()
	home := t.TempDir()
	command := exec.Command(os.Args[0], "-test.run=^TestTerminalQueryPTYHelper$")
	command.Env = append(os.Environ(),
		"WB_TERMINAL_QUERY_ARGS="+strings.Join(args, "\x1f"),
		"HOME="+home, "XDG_CONFIG_HOME="+home, "XDG_STATE_HOME="+home, "XDG_CACHE_HOME="+home,
		"WB_PROJECTS_ROOT="+home, "TERM=xterm-256color", "NO_COLOR=", "CLICOLOR_FORCE=", "TTY_FORCE=", "WB_NON_INTERACTIVE=",
		// A -race binary sleeps a second at exit by default; the time bound
		// measures wb, not that sleep.
		"GORACE=atexit_sleep_ms=0")
	started := time.Now()
	terminal, err := pty.Start(command)
	if err != nil {
		t.Fatalf("start on a pty: %v", err)
	}
	t.Cleanup(func() { _ = terminal.Close() })
	var (
		mu     sync.Mutex
		output bytes.Buffer
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buffer := make([]byte, 4096)
		answered := false
		for {
			n, readErr := terminal.Read(buffer)
			mu.Lock()
			output.Write(buffer[:n])
			asked := strings.Contains(output.String(), "\x1b[c")
			mu.Unlock()
			if answer && asked && !answered {
				answered = true
				_, _ = io.WriteString(terminal, "\x1b]11;rgb:0000/0000/0000\x1b\\\x1b[?62c")
			}
			if readErr != nil {
				return
			}
		}
	}()
	waitErr := command.Wait()
	elapsed := time.Since(started)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	if waitErr != nil {
		t.Fatalf("wb %s: %v\n%q", strings.Join(args, " "), waitErr, output.String())
	}
	mu.Lock()
	defer mu.Unlock()
	return strings.ReplaceAll(output.String(), "\r\n", "\n"), elapsed
}

func queried(output string) bool {
	for _, query := range terminalQueries {
		if strings.Contains(output, query) {
			return true
		}
	}
	return false
}

// TestOnlyHelpQueriesTheTerminal runs wb on a pseudo-terminal that never
// answers. A command that is not help must not query the terminal (such a
// query waits up to two seconds for an answer and lands in front of its
// output), with or without --non-interactive and --format json. Help does
// query, once, through Fang, which proves the check can see a query.
func TestOnlyHelpQueriesTheTerminal(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"version"},
		{"version", "--non-interactive"},
		{"commands", "--format", "json"},
		{"commands", "--format", "json", "--full", "--non-interactive"},
	} {
		output, elapsed := runOnPTY(t, false, args...)
		if queried(output) {
			t.Errorf("wb %s queried the terminal:\n%q", strings.Join(args, " "), output[:min(len(output), 200)])
		}
		t.Logf("wb %s: %v", strings.Join(args, " "), elapsed)
		if elapsed > 1800*time.Millisecond {
			t.Errorf("wb %s took %v on a terminal that never answers", strings.Join(args, " "), elapsed)
		}
		if args[0] == "commands" && !json.Valid([]byte(output)) {
			t.Errorf("wb %s is not bare JSON on a terminal:\n%q", strings.Join(args, " "), output[:min(len(output), 200)])
		}
	}
	help, _ := runOnPTY(t, true, "worktree", "create", "--help")
	if !queried(help) || !strings.Contains(help, "DOCS") {
		t.Fatalf("help on a terminal made no background query, so the check cannot see one:\n%q", help[:min(len(help), 300)])
	}
	if strings.Count(help, "\x1b]11;?") != 1 {
		t.Fatalf("help queried the background %d times, want once (Fang's)", strings.Count(help, "\x1b]11;?"))
	}
}
