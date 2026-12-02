package daemon

import (
	"sort"
	"strings"

	daemonv1 "github.com/sneat-dev/wb/internal/gen/wb/daemon/v1"
)

// CockpitWorker is a local worker whose sandbox permits the Cockpit root.
type CockpitWorker struct {
	ID    string `json:"id"`
	Build string `json:"build"`
	Busy  bool   `json:"busy"`
}

// CockpitSnapshot reads existing queue records only. It never submits or
// executes argv. The HTTP adapter constructs the closed typed command set.
func (service *Service) CockpitSnapshot(root string) ([]*daemonv1.Operation, []CockpitWorker) {
	service.mu.Lock()
	defer service.mu.Unlock()
	operations := []*daemonv1.Operation{}
	workers := []CockpitWorker{}
	for _, item := range service.records {
		if item.ExecutionMode == executionModeWorker && strings.HasPrefix(item.Operation.IdempotencyKey, "cockpit-review/") {
			operations = append(operations, cloneOperation(item.Operation))
		}
	}
	for _, worker := range service.workers {
		permitted, err := pathWithinAny(worker.roots, root)
		if !permitted || err != nil || service.now().Sub(worker.lastSeen) > workerLeaseDuration {
			continue
		}
		busy := false
		for _, item := range service.records {
			if item.TargetWorkerID == worker.id && (item.Operation.State == daemonv1.OperationState_OPERATION_STATE_RUNNING || item.Operation.State == daemonv1.OperationState_OPERATION_STATE_QUEUED) {
				busy = true
			}
		}
		workers = append(workers, CockpitWorker{ID: worker.id, Build: worker.build, Busy: busy})
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].ID < workers[j].ID })
	sort.Slice(operations, func(i, j int) bool { return operations[i].SubmittedUnixMilli > operations[j].SubmittedUnixMilli })
	return operations, workers
}
