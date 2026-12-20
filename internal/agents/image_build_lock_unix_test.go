//go:build !windows

package agents

import (
	"context"
	"os"
	"path/filepath"
	"runtime/debug"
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
	// The other build finished: its image of this recipe now exists. The
	// image is complete before the engine holds it: the waiting build is
	// ordered after this only by the kernel file lock, which the race
	// detector cannot see, so nothing may change it after add.
	held := newGoodImage(goodID("a"), "arm64")
	held.labels = recipeLabels()
	engine.add(held)
	unlock()
	got := <-done
	if got.err != nil || !slices.Equal(got.result.Findings, []string{"build.exists"}) || len(engine.buildArgs) != 0 {
		t.Fatalf("build = %+v, %v; want it to stop at the other build's image", got.result, got.err)
	}
	if _, kept := engine.images[goodID("a")]; !kept || countImageVerb(engine, "rm") != 0 {
		t.Fatalf("the other build's image was removed: images %v", engine.images)
	}
}

// With the garbage collector off, a lock file the build leaked open would stay
// locked: a finalizer closing it is what would otherwise hide the leak.
//
//nolint:paralleltest // switches the process-wide garbage collector off
func TestImageBuildReleasesItsLockOnEveryPath(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	held := func(engine *fakeEngine) {
		image := engine.add(newGoodImage(goodID("b"), "arm64"))
		image.labels = recipeLabels()
	}
	for name, setup := range map[string]func(*ImageService, *fakeEngine) bool{
		"an existing image": func(_ *ImageService, engine *fakeEngine) bool { held(engine); return false },
		"a rejected build":  func(service *ImageService, _ *fakeEngine) bool { failVerificationState(service, nil); return false },
		"a verified build":  func(*ImageService, *fakeEngine) bool { return true },
	} {
		//nolint:paralleltest // the garbage collector is off for the whole test
		t.Run(name, func(t *testing.T) {
			service, engine, receipts := lockTestService(t)
			root := func() (string, error) { return receipts, nil }
			ok := setup(service, engine)
			result, err := service.Build(context.Background(), false, nil)
			if err != nil || (ok && result.ImageID == "") {
				t.Fatalf("build = %+v, %v", result, err)
			}
			service.deps.receiptRoot = root // the rejected build failed it on purpose
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			unlock, err := service.lockBuild(ctx, testEngineID)
			if err != nil {
				t.Fatalf("the build left the engine's build lock held: %v", err)
			}
			unlock()
		})
	}
}
