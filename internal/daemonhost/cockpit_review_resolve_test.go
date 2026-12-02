package daemonhost

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/sneat-dev/wb/internal/cockpit"
	cockpitfleet "github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/daemon"
	daemonv1 "github.com/sneat-dev/wb/internal/gen/wb/daemon/v1"
)

type reviewResolveFunc func(string, string, string) (cockpitfleet.ReviewTarget, bool)

func (f reviewResolveFunc) ResolveReviewTarget(kind, id, repo string) (cockpitfleet.ReviewTarget, bool) {
	return f(kind, id, repo)
}

type fakeReviewQueue struct {
	operations  []*daemonv1.Operation
	workers     []daemon.CockpitWorker
	submissions []*daemonv1.SubmitOperationRequest
}

func (q *fakeReviewQueue) CockpitSnapshot(string) ([]*daemonv1.Operation, []daemon.CockpitWorker) {
	return q.operations, q.workers
}
func (q *fakeReviewQueue) SubmitOperation(_ context.Context, input *connect.Request[daemonv1.SubmitOperationRequest]) (*connect.Response[daemonv1.Operation], error) {
	q.submissions = append(q.submissions, input.Msg)
	op := &daemonv1.Operation{OperationId: "operation", IdempotencyKey: input.Msg.IdempotencyKey, TargetWorkerId: input.Msg.TargetWorkerId, State: daemonv1.OperationState_OPERATION_STATE_QUEUED}
	q.operations = append(q.operations, op)
	return connect.NewResponse(op), nil
}
func testReviews(t *testing.T) (*cockpitReviews, *fakeReviewQueue) {
	t.Helper()
	queue := &fakeReviewQueue{workers: []daemon.CockpitWorker{{ID: "local"}}}
	return &cockpitReviews{root: t.TempDir(), executable: "/usr/local/bin/wb", queue: queue, resolve: reviewResolveFunc(func(kind, id, repo string) (cockpitfleet.ReviewTarget, bool) {
		return cockpitfleet.ReviewTarget{Repository: "acme/app", Branch: "fix", Label: "Fix", Path: "/managed/task"}, (kind == "worktree" || kind == "pull_request") && id == "known"
	})}, queue
}
func TestCockpitReviewRejectsUnknownInputsAndAbsentWorkers(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{}`, `{"target":{"kind":"worktree","id":"known"},"idempotency_key":"abcdefgh","worker_id":"absent"}`, `{"target":{"kind":"worktree","id":"unknown"},"idempotency_key":"abcdefgh","worker_id":"local"}`, `{"target":{"kind":"worktree","id":"known"},"idempotency_key":"abcdefgh","worker_id":"local","argv":["rm"]}`, `{"target":{"kind":"pull_request","id":"known"},"idempotency_key":"abcdefgh","worker_id":"local"}`} {
		r, q := testReviews(t)
		w := httptest.NewRecorder()
		r.run(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if w.Code != 400 && w.Code != 409 {
			t.Fatalf("accepted %s: %d", body, w.Code)
		}
		if len(q.submissions) > 0 {
			t.Fatal("rejected request dispatched")
		}
	}
}
func TestCockpitReviewUsesBoundedWorkerAndDurableIdempotency(t *testing.T) {
	t.Parallel()
	r, q := testReviews(t)
	body := `{"target":{"kind":"worktree","id":"known"},"idempotency_key":"abcdefgh","worker_id":"local","parameters":{}}`
	for range 2 {
		w := httptest.NewRecorder()
		r.run(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if w.Code != 202 && w.Code != 200 {
			t.Fatalf("start: %d %s", w.Code, w.Body.String())
		}
	}
	if len(q.submissions) != 1 {
		t.Fatal("duplicate execution")
	}
	input := q.submissions[0]
	args := strings.Join(input.Argv, " ")
	for _, required := range []string{"--task-type cockpit-review", "--worktree /managed/task", "--no-validate", "--allow-dirty", "--wait --json"} {
		if !strings.Contains(args, required) {
			t.Errorf("missing %s: %s", required, args)
		}
	}
	if strings.Contains(args, "--model") || strings.Contains(args, "--harness") {
		t.Fatal("review must use the worker owner's configured profile")
	}
	if input.LocalRawCommand || input.TargetWorkerId != "local" || len(input.Environment) > 0 {
		t.Fatal("escaped worker authority")
	}
	q.operations[0].State = daemonv1.OperationState_OPERATION_STATE_SUCCEEDED
	q.operations[0].StdoutTail = []byte(`{"agent_id":"agt-1","terminal":true,"execution_status":"completed","result":"One blocker remains."}`)
	w := httptest.NewRecorder()
	r.list(w, httptest.NewRequest("GET", "/", nil))
	var response struct {
		Jobs []reviewJob `json:"jobs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Jobs) != 1 || response.Jobs[0].Items[0].Output != "One blocker remains." || response.Jobs[0].Status != "completed" {
		t.Fatalf("lost progress: %s", w.Body.String())
	}
	q.operations[0].StdoutTail = []byte("SECRET TOKEN RAW OUTPUT")
	q.operations[0].Error = "SECRET"
	w = httptest.NewRecorder()
	r.list(w, httptest.NewRequest("GET", "/", nil))
	if strings.Contains(w.Body.String(), "SECRET") {
		t.Fatal("raw worker content leaked")
	}
}
func TestCockpitReviewCapacityAndRegistryAuthorization(t *testing.T) {
	t.Parallel()
	r, q := testReviews(t)
	for range 20 {
		q.operations = append(q.operations, &daemonv1.Operation{State: daemonv1.OperationState_OPERATION_STATE_RUNNING})
	}
	w := httptest.NewRecorder()
	r.run(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"target":{"kind":"worktree","id":"known"},"idempotency_key":"abcdefgh","worker_id":"local"}`)))
	if w.Code != 409 || len(q.submissions) != 0 {
		t.Fatal("capacity bypassed")
	}
	w = httptest.NewRecorder()
	r.actions(w, httptest.NewRequest("GET", "/?target=worktree:known", nil), cockpit.Principal{Name: cockpit.PrincipalAnonymousLocal})
	if strings.Contains(w.Body.String(), `"authorized":true`) {
		t.Fatal("anonymous action authorized")
	}
}

func TestReviewProgressKeepsBatchAndDistinguishesDispositionAndLostStructuredResults(t *testing.T) {
	t.Parallel()
	r, _ := testReviews(t)
	reviewIDKey, _ := reviewKey(reviewOperationKey{Batch: "shared-batch:0", Kind: "worktree", ID: "known", Action: "review.run"})
	landKey, _ := reviewKeyForTest(reviewOperationKey{Batch: "shared-batch:1", Kind: "pull_request", ID: "gone", Action: "pr.land"})
	jobs := r.jobs([]*daemonv1.Operation{{OperationId: "review", IdempotencyKey: reviewIDKey, State: daemonv1.OperationState_OPERATION_STATE_SUCCEEDED, StdoutTail: []byte(strings.Repeat("x", 65536))}, {OperationId: "land", IdempotencyKey: landKey, State: daemonv1.OperationState_OPERATION_STATE_RUNNING, TargetWorkerId: "local"}})
	if len(jobs) != 1 || len(jobs[0].Items) != 2 || jobs[0].ID != "shared-batch" {
		t.Fatalf("selection split across jobs: %+v", jobs)
	}
	if jobs[0].Items[0].State != "needs_attention" || jobs[0].Items[0].Error == "" {
		t.Fatal("lost structured result was silently successful")
	}
	if strings.Contains(jobs[0].Items[1].Progress, "Review agent") || !strings.Contains(jobs[0].Items[1].Progress, "pr.land") {
		t.Fatal("disposition misrepresented as review")
	}
	item := r.item(&daemonv1.Operation{State: daemonv1.OperationState_OPERATION_STATE_SUCCEEDED, StdoutTail: []byte(`{"state":"completed","summary":"Verified landing receipt","label":"Retired task","task":"old-task"}`)}, reviewOperationKey{Action: "pr.land", Kind: "pull_request", ID: "gone"})
	if item.Output != "Verified landing receipt" || item.Label != "Retired task" || item.Task != "old-task" {
		t.Fatalf("lost completed target identity: %+v", item)
	}
}
func reviewKeyForTest(key reviewOperationKey) (string, error) { return reviewKey(key) }

func TestReadOnlyReviewRetryReturnsOriginalOperationAfterTargetAndWorkerDisappear(t *testing.T) {
	t.Parallel()
	reviews, queue := testReviews(t)
	replay := func(target, worker string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		body := `{"target":{"kind":"worktree","id":"` + target + `"},"worker_id":"` + worker + `","idempotency_key":"one-intent"}`
		reviews.run(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return w
	}
	if first := replay("known", "local"); first.Code != 202 {
		t.Fatalf("admission: %d %s", first.Code, first.Body)
	}
	reviews.resolve = reviewResolveFunc(func(_, _, _ string) (cockpitfleet.ReviewTarget, bool) {
		t.Fatal("retry attempted fresh target resolution")
		return cockpitfleet.ReviewTarget{}, false
	})
	queue.workers = nil
	if retry := replay("known", "local"); retry.Code != 200 || !strings.Contains(retry.Body.String(), "operation_id") {
		t.Fatalf("retry: %d %s", retry.Code, retry.Body)
	}
	for _, intent := range [][2]string{{"known", "different-worker"}, {"different-target", "local"}} {
		if conflict := replay(intent[0], intent[1]); conflict.Code != 409 || !strings.Contains(conflict.Body.String(), "idempotency_conflict") {
			t.Fatalf("changed intent: %d %s", conflict.Code, conflict.Body)
		}
	}
	if len(queue.submissions) != 1 {
		t.Fatalf("retry enqueued %d operations", len(queue.submissions))
	}
}
