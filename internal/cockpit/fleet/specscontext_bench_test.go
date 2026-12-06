package fleet

import (
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkDiscoverSpecsContext(b *testing.B) {
	root := b.TempDir()
	if err := os.WriteFile(filepath.Join(root, "specscore.yaml"), []byte("project:\n  id: sneat-dev\n  name: Sneat Dev\n  repositories:\n    - repo: sneat-dev/wb\n      role: code\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	effortDir := filepath.Join(root, "spec", "efforts", "core-mvp")
	if err := os.MkdirAll(effortDir, 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(effortDir, "README.md"), []byte("# Effort: Core MVP\n\n**Type:** Delivery\n**Lifecycle:** Active\n**Execution:** In Progress\n**Readiness:** Ready\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	decDir := filepath.Join(root, "spec", "decisions")
	if err := os.MkdirAll(decDir, 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decDir, "0001-arch.md"), []byte("# Decision: Architecture\n\n**Status:** Confirmed\n**Date:** 2026-12-06\n"), 0o644); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		ctx := DiscoverSpecsContext(root)
		if !ctx.Present || len(ctx.Efforts) != 1 || len(ctx.Decisions) != 1 {
			b.Fatalf("unexpected benchmark context: %+v", ctx)
		}
	}
}
