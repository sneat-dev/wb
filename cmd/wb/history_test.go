package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/orchestrate"
)

func TestHistoryLineCommandRendersAndMapsExitCodes(t *testing.T) {
	t.Parallel()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		args   []string
		result orchestrate.HistoryLineResult
		err    error
		want   string
		code   int
	}{
		{name: "text lane in the current directory", args: []string{"a.txt:2"},
			result: orchestrate.HistoryLineResult{Outcome: orchestrate.LandSuccess, Lane: "lane/t/1", Task: "t"}, want: "lane: lane/t/1\ntask: t\n", code: exitOK},
		{name: "json finding", args: []string{"a.txt:2", "--json"},
			result: orchestrate.HistoryLineResult{Outcome: orchestrate.LandFindings, Finding: orchestrate.HistoryLineNoLane, Reason: "none"}, want: `"finding": "history-line-no-lane"`, code: exitFindings},
		{name: "operational error", args: []string{"a.txt:2"}, err: errors.New("git broke"), code: -1},
		{name: "bad format", args: []string{"a.txt:2", "--format", "yaml"}, code: exitUsage},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			command := newHistoryCmd()
			line, _, findErr := command.Find([]string{"line"})
			if findErr != nil {
				t.Fatal(findErr)
			}
			command.RemoveCommand(line)
			command.AddCommand(newHistoryLineCommand(func(_ context.Context, options orchestrate.HistoryLineOptions) (orchestrate.HistoryLineResult, error) {
				if options.Location != "a.txt:2" || options.Worktree != cwd || options.Ref != "" {
					t.Fatalf("options = %+v", options)
				}
				return test.result, test.err
			}))
			command.SetOut(&output)
			command.SetErr(io.Discard)
			command.SetArgs(append([]string{"line"}, test.args...))
			err := command.Execute()
			switch {
			case test.code == -1:
				if err == nil || !strings.Contains(err.Error(), "git broke") {
					t.Fatalf("err = %v", err)
				}
			case test.code == exitUsage:
				if err == nil {
					t.Fatal("a bad format was accepted")
				}
			default:
				if code := exitCodeOf(t, err); code != test.code || !strings.Contains(output.String(), test.want) {
					t.Fatalf("exit %d output %q", code, output.String())
				}
			}
		})
	}
}

func TestLaneCutAndHistoryLineReportAnUnwritableStdout(t *testing.T) {
	t.Parallel()
	broken := errors.New("stdout closed")
	cut := newLaneCutCommand(&invocation{}, func(context.Context, orchestrate.LaneCutOptions) (orchestrate.LaneCutResult, error) {
		return orchestrate.LaneCutResult{Outcome: orchestrate.LandSuccess}, nil
	})
	trace := newHistoryLineCommand(func(context.Context, orchestrate.HistoryLineOptions) (orchestrate.HistoryLineResult, error) {
		return orchestrate.HistoryLineResult{Outcome: orchestrate.LandSuccess}, nil
	})
	for name, test := range map[string]struct {
		command interface {
			SetOut(io.Writer)
			SetErr(io.Writer)
			SetArgs([]string)
			Execute() error
		}
		args []string
	}{
		"lane cut":     {cut, []string{"--integration", "integration/d"}},
		"history line": {trace, []string{"a.txt:2"}},
	} {
		test.command.SetOut(failingWriter{err: broken})
		test.command.SetErr(io.Discard)
		test.command.SetArgs(test.args)
		if err := test.command.Execute(); !errors.Is(err, broken) {
			t.Errorf("%s: err = %v, want the write failure", name, err)
		}
	}
}
