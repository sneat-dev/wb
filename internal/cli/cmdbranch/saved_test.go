package cmdbranch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/savedrefs"
)

func TestSavedCommand(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"text", "json", "blocked", "bad", "error", "writer"} {
		var out bytes.Buffer
		runtime := runtimeForTest()
		runtime.ExitError = func(code int, msg string) error { return fmt.Errorf("%d %s", code, msg) }
		c := newSaved(runtime, func(_ context.Context, o savedrefs.Options) (savedrefs.Result, error) {
			if o.Repo != "acme/app" || o.Root != "parsed" || o.Apply {
				t.Fatal(o)
			}
			if mode == "error" {
				return savedrefs.Result{}, errors.New("stopped")
			}
			r := savedrefs.Result{Plan: "digest", Totals: map[string]int{}}
			if mode == "blocked" {
				r.Totals["blocked"] = 1
			}
			return r, nil
		})
		c.SetOut(&out)
		c.SetErr(io.Discard)
		if mode == "writer" {
			c.SetOut(closedSavedWriter{})
		}
		format := "text"
		if mode == "json" || mode == "bad" {
			format = mode
		}
		c.SetArgs([]string{"--repo", "acme/app", "--format", format})
		err := c.Execute()
		switch mode {
		case "text", "json":
			if err != nil || !strings.Contains(out.String(), "digest") || mode == "json" && !json.Valid(out.Bytes()) {
				t.Fatalf("%v %s", err, out.String())
			}
		case "blocked":
			if err == nil || !strings.HasPrefix(err.Error(), "1 ") {
				t.Fatal(err)
			}
		default:
			if err == nil {
				t.Fatalf("%s passed", mode)
			}
		}
	}
}

type closedSavedWriter struct{}

func (closedSavedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
