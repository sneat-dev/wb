package daemon

import (
	"connectrpc.com/connect"
	"context"
	daemonv1 "github.com/sneat-dev/wb/internal/gen/wb/daemon/v1"
	"testing"
	"time"
)

//nolint:paralleltest // newTestService points the WB home at the fixture with t.Setenv.
func TestCockpitQueueSnapshotExposesOnlyItsOperationsAndCompatibleLiveWorkers(t *testing.T) {
	root := t.TempDir()
	service, err := newTestService(t, root, "build", "generation", nil)
	if err != nil {
		t.Fatal(err)
	}
	registerWorkerForTest(t, service, "local", root)
	registerWorkerForTest(t, service, "elsewhere", t.TempDir())
	_, err = service.SubmitOperation(context.Background(), connect.NewRequest(&daemonv1.SubmitOperationRequest{IdempotencyKey: "cockpit-review/test", WorkingDirectory: root, Argv: []string{"wb", "agent", "run"}, TargetWorkerId: "local"}))
	if err != nil {
		t.Fatal(err)
	}
	submitWorkerTestOperation(t, service, root, "unrelated", "local")
	operations, workers := service.CockpitSnapshot(root)
	if len(operations) != 1 || len(workers) != 1 || workers[0].ID != "local" || !workers[0].Busy {
		t.Fatalf("wrong scope: %+v %+v", operations, workers)
	}
	operations[0].Error = "mutated copy"
	again, _ := service.CockpitSnapshot(root)
	if again[0].Error != "" {
		t.Fatal("snapshot mutates durable operation")
	}
	service.mu.Lock()
	service.workers["local"].lastSeen = time.Time{}
	service.mu.Unlock()
	_, workers = service.CockpitSnapshot(root)
	if len(workers) != 0 {
		t.Fatal("expired worker remains available")
	}
}

//nolint:paralleltest // newTestService points the WB home at the fixture with t.Setenv.
func TestCockpitSnapshotOrdersWorkersByNameAndReviewsByNewest(t *testing.T) {
	root := t.TempDir()
	service, err := newTestService(t, root, "build", "generation", nil)
	if err != nil {
		t.Fatal(err)
	}
	registerWorkerForTest(t, service, "second", root)
	registerWorkerForTest(t, service, "first", root)
	older := submitWorkerTestOperation(t, service, root, "cockpit-review/older", "second")
	newer := submitWorkerTestOperation(t, service, root, "cockpit-review/newer", "first")
	service.mu.Lock()
	for _, record := range service.records {
		if record.Operation.IdempotencyKey == older.IdempotencyKey {
			record.Operation.SubmittedUnixMilli = 1
		} else {
			record.Operation.SubmittedUnixMilli = 2
		}
	}
	service.mu.Unlock()
	ops, workers := service.CockpitSnapshot(root)
	if len(workers) != 2 || workers[0].ID != "first" || workers[1].ID != "second" || len(ops) != 2 || ops[0].IdempotencyKey != newer.IdempotencyKey || ops[1].IdempotencyKey != older.IdempotencyKey {
		t.Fatalf("workers=%v operations=%v", workers, ops)
	}
}
