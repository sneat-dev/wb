//go:build !windows

package agents

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func lockTestService(t *testing.T) (*ImageService, *fakeEngine, string) {
	t.Helper()
	engine := newFakeEngine()
	engine.buildImage = newGoodImage(goodID("a"), "arm64")
	service, root := newTestService(t, engine, testImageCredentials)
	return service, engine, root
}

func TestImageBuildLockRefusesWhenItCannotBeTaken(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, service *ImageService, root string) context.Context{
		"no receipt state": func(_ *testing.T, service *ImageService, _ string) context.Context {
			service.deps.receiptRoot = func() (string, error) { return "", os.ErrNotExist }
			return context.Background()
		},
		"the lock path is a directory": func(t *testing.T, _ *ImageService, root string) context.Context {
			if err := os.MkdirAll(filepath.Join(root, testEngineID+imageBuildLockSuffix), 0o700); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		},
		"the lock file is open to others": func(t *testing.T, _ *ImageService, root string) context.Context {
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, testEngineID+imageBuildLockSuffix)
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o666); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		},
		"another build holds the lock until the context ends": func(t *testing.T, service *ImageService, _ string) context.Context {
			unlock, err := service.lockBuild(context.Background(), testEngineID)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			t.Cleanup(cancel)
			return ctx
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, engine, root := lockTestService(t)
			ctx := setup(t, service, root)
			result, err := service.Build(ctx, false, nil)
			if err != nil || result.ImageID != "" || !slices.Equal(result.Findings, []string{"build.lock-unavailable"}) || result.RejectedImageRemoved != nil {
				t.Fatalf("build = %+v, %v", result, err)
			}
			if len(engine.buildArgs) != 0 || len(engine.images) != 0 || countImageVerb(engine, "rm") != 0 {
				t.Fatalf("a build ran or an image was removed: builds %v images %v", engine.buildArgs, engine.images)
			}
		})
	}
}

func TestImageBuildWaitsForAnotherBuildOnTheSameEngine(t *testing.T) {
	t.Parallel()
	service, engine, _ := lockTestService(t)
	unlock, err := service.lockBuild(context.Background(), testEngineID)
	if err != nil {
		t.Fatal(err)
	}
	failVerificationState(service, nil)
	type outcome struct {
		result ImageBuildResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := service.Build(context.Background(), false, nil)
		done <- outcome{result, err}
	}()
	select {
	case <-done:
		t.Fatal("a build ran while another build held the engine's lock")
	case <-time.After(200 * time.Millisecond):
	}
	// The other build finished: it created, verified and configured the ID.
	engine.add(engine.buildImage)
	configured := executionYAML(ExecutionModeLinuxContainer, goodID("a"), 8589934592, 8589934592, 2, 128, 1)
	if err := os.WriteFile(service.deps.configPath(), []byte(configured), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock()
	got := <-done
	if got.err != nil || got.result.RejectedImageRemoved == nil || *got.result.RejectedImageRemoved || !slices.Contains(got.result.Findings, "build.kept-preexisting") {
		t.Fatalf("build = %+v, %v; want the other build's image kept", got.result, got.err)
	}
	if _, kept := engine.images[goodID("a")]; !kept || countImageVerb(engine, "rm") != 0 {
		t.Fatalf("the other build's image was removed: images %v", engine.images)
	}
}
