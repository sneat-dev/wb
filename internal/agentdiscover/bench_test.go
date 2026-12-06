package agentdiscover

import (
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkDiscover(b *testing.B) {
	home := b.TempDir()
	wtPath := filepath.Join(home, "worktrees", "effort-bench")
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		b.Fatal(err)
	}
	payload := []byte(`{"pid":501,"cwd":"` + wtPath + `","sessionId":"bench-501","model":"claude-sonnet-4-6"}`)
	for i := 0; i < 8; i++ {
		if err := os.WriteFile(filepath.Join(sessDir, itoa(500+i)+".json"), payload, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	opts := Options{
		Enabled: true,
		HomeDir: home,
		Worktrees: []WorktreeRef{
			{ID: "wt-bench", Repository: "sneat-dev/wb", Task: "effort-bench", Path: wtPath},
		},
		IsPIDAlive: func(int) bool { return true },
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := Discover(opts)
		if !res.Enabled || len(res.Sessions) == 0 {
			b.Fatalf("unexpected benchmark result: %+v", res)
		}
	}
}
