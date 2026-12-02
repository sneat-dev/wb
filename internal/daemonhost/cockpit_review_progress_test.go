package daemonhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/agents"
	"github.com/sneat-dev/wb/internal/cockpit"
	cockpitfleet "github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/daemon"
	daemonv1 "github.com/sneat-dev/wb/internal/gen/wb/daemon/v1"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

func reviewRequest(t *testing.T, target reviewSelection, worker, key string) *http.Request {
	t.Helper()
	body, err := json.Marshal(resolveInput{Target: target, WorkerID: worker, IdempotencyKey: key})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, cockpit.APIPrefix+"actions/review.run/run", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func reviewResponse(t *testing.T, handler http.HandlerFunc, req *http.Request, status int, dest any) {
	t.Helper()
	out := httptest.NewRecorder()
	handler(out, req)
	if out.Code != status {
		t.Fatalf("%s %s returned %d, want %d: %s", req.Method, req.URL, out.Code, status, out.Body)
	}
	if err := json.Unmarshal(out.Body.Bytes(), dest); err != nil {
		t.Fatalf("read %s: %v", req.URL, err)
	}
}

func TestReviewRoutesExposeAvailabilityAndOwnerOperationReports(t *testing.T) {
	t.Parallel()
	const address = "127.0.0.1:8766"
	server := newCockpitServer(address, wbconfig.DefaultCockpitConfig())
	reviews, queue := testReviews(t)
	registerCockpitReviews(server, reviews.root, reviews.resolve, queue)
	mounts := server.Mounts()
	api := mounts[cockpit.APIPrefix].ServeHTTP
	issued, err := server.MintLoginCode()
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodGet, cockpit.LoginPath+"?code="+issued.Code, nil)
	login.Host = address
	out := httptest.NewRecorder()
	mounts[cockpit.PagePrefix].ServeHTTP(out, login)
	cookies := out.Result().Cookies()
	if out.Code != http.StatusSeeOther || len(cookies) != 1 {
		t.Fatalf("login returned %d and %d cookies", out.Code, len(cookies))
	}
	request := func(req *http.Request, owner bool) *http.Request {
		req.Host = address
		req.Header.Set("Origin", "http://"+address)
		if owner {
			req.AddCookie(cookies[0])
			req.Header.Set(cockpit.SessionKeyHeader, issued.Key)
		}
		return req
	}
	get := func(path string) *http.Request {
		return httptest.NewRequest(http.MethodGet, cockpit.APIPrefix+path, nil)
	}

	var metadata struct{ Actions []cockpitAction }
	reviewResponse(t, api, request(get("actions?target=worktree:missing"), false), http.StatusOK, &metadata)
	idx := slices.IndexFunc(metadata.Actions, func(a cockpitAction) bool { return a.ID == "review.run" })
	if idx < 0 || metadata.Actions[idx].Authorized || metadata.Actions[idx].Applicable || metadata.Actions[idx].Reason == "" {
		t.Fatalf("review availability for missing worktree: %+v", metadata.Actions)
	}

	queue.operations = append(queue.operations, &daemonv1.Operation{
		OperationId: "unreadable", IdempotencyKey: reviewOperationPrefix + "%bad", Error: "private queue diagnostic",
	})
	selection := reviewSelection{Kind: "worktree", ID: "known"}
	var response map[string]string
	reviewResponse(t, api, request(reviewRequest(t, selection, "local", "operator-batch"), true), http.StatusAccepted, &response)
	id := response["operation_id"]
	if id == "" || len(queue.submissions) != 1 {
		t.Fatalf("admission returned %v with %d submissions", response, len(queue.submissions))
	}
	path := "operations?id=" + id
	reviewResponse(t, api, request(get(path), false), http.StatusUnauthorized, &response)
	reviewResponse(t, api, request(get("operations?id=unreadable"), true), http.StatusNotFound, &response)
	if response["error"] != "unknown_operation" {
		t.Fatalf("invalid review record was disclosed: %v", response)
	}
	var report reviewItem
	reviewResponse(t, api, request(get(path), true), http.StatusOK, &report)
	if report.Target != selection || report.OperationID != id || report.Label != "Fix" || report.State != "queued" || !strings.Contains(report.Progress, "queued for worker local") {
		t.Fatalf("queued operation report: %+v", report)
	}
	var snapshot struct {
		Jobs    []reviewJob
		Workers []daemon.CockpitWorker
	}
	reviewResponse(t, api, request(get("review-resolve"), true), http.StatusOK, &snapshot)
	if !slices.Equal(snapshot.Workers, queue.workers) || len(snapshot.Jobs) != 1 || snapshot.Jobs[0].ID != "operator-batch" || snapshot.Jobs[0].Status != "running" || !slices.Equal(snapshot.Jobs[0].Items, []reviewItem{report}) {
		t.Fatalf("snapshot disagrees with operation report: %+v", snapshot)
	}
}

func TestReviewJobsReportWorkerProgressAndTerminalOutcomesNewestFirst(t *testing.T) {
	t.Parallel()
	reviews, _ := testReviews(t)
	result := strings.Repeat("x", 4096)
	stdout, err := json.Marshal(agents.Result{AgentID: "agent-1", Status: agents.StatusFailed, Terminal: true, Result: result + "beyond report limit"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		id        string
		state     daemonv1.OperationState
		stdout    []byte
		item, job string
	}{
		{"cancelled", daemonv1.OperationState_OPERATION_STATE_CANCELLED, nil, "cancelled", "needs_attention"},
		{"recovery", daemonv1.OperationState_OPERATION_STATE_RECOVERY_REQUIRED, nil, "interrupted", "needs_attention"},
		{"failed", daemonv1.OperationState_OPERATION_STATE_FAILED, nil, "failed", "needs_attention"},
		{"agent-failure", daemonv1.OperationState_OPERATION_STATE_SUCCEEDED, stdout, "failed", "needs_attention"},
		{"running", daemonv1.OperationState_OPERATION_STATE_RUNNING, nil, "running", "running"},
	}
	var operations []*daemonv1.Operation
	for i, tc := range cases {
		key, err := reviewKey(reviewOperationKey{Batch: "request-" + tc.id, Kind: "worktree", ID: "known", Action: "review.run"})
		if err != nil {
			t.Fatal(err)
		}
		operations = append(operations, &daemonv1.Operation{OperationId: tc.id, IdempotencyKey: key, SubmittedUnixMilli: int64(i + 1), State: tc.state, TargetWorkerId: "named-local", StdoutTail: tc.stdout, Error: "private queue diagnostic"})
	}
	jobs := reviews.jobs(operations)
	if len(jobs) != len(cases) {
		t.Fatalf("got %d jobs for %d requests", len(jobs), len(cases))
	}
	for i, job := range jobs {
		tc := cases[len(cases)-1-i]
		if job.ID != "request-"+tc.id || job.Status != tc.job || len(job.Items) != 1 {
			t.Fatalf("unexpected job at position %d: %+v", i, job)
		}
		item := job.Items[0]
		if item.OperationID != tc.id || item.State != tc.item || strings.Contains(item.Error, "private") {
			t.Errorf("unexpected %s report: %+v", tc.id, item)
		}
		switch tc.id {
		case "running":
			if !strings.Contains(item.Progress, "worker named-local") || !strings.Contains(item.Progress, "read-only") {
				t.Errorf("missing worker or sandbox detail: %q", item.Progress)
			}
		case "agent-failure":
			if item.Output != result || !strings.Contains(item.Error, "agent") {
				t.Errorf("failed agent report: %d bytes, error %q", len(item.Output), item.Error)
			}
		case "failed", "recovery":
			if item.Error == "" {
				t.Errorf("%s report missing diagnostic", tc.id)
			}
		}
	}
}

type reviewEvidenceFixture struct {
	mutationResolver
	assessed cockpitfleet.ReviewTarget
	err      error
}

func (f reviewEvidenceFixture) AssessReviewTarget(context.Context, string, string, string) (cockpitfleet.ReviewTarget, error) {
	return f.assessed, f.err
}

func TestReviewAdmissionUsesFreshPullRequestEvidenceOnTheNamedWorker(t *testing.T) {
	t.Parallel()
	reviews, _ := testReviews(t)
	queue := &mutationQueue{}
	reviews.queue = queue
	target := cockpitfleet.ReviewTarget{Repository: "org/repo", Label: "PR 17", Branch: "feature", Path: reviews.root, Canonical: true, Head: strings.Repeat("a", 40), Digest: strings.Repeat("b", 64)}
	reviews.resolve = reviewEvidenceFixture{mutationResolver: mutationResolver{cockpitfleet.ReviewTarget{Path: "/stale"}}, assessed: target}
	selection := reviewSelection{Kind: "pull_request", ID: "selected", Repository: "repo-id"}
	var response map[string]string
	reviewResponse(t, reviews.run, reviewRequest(t, selection, "named-local", "review-pr-17"), http.StatusAccepted, &response)
	if len(queue.submissions) != 1 || response["operation_id"] != "durable" {
		t.Fatalf("admission returned %v with %d submissions", response, len(queue.submissions))
	}
	submitted := queue.submissions[0]
	taskFlag := slices.Index(submitted.Argv, "--task")
	if submitted.TargetWorkerId != "named-local" || submitted.WorkingDirectory != target.Path || !slices.Contains(submitted.Argv, "--allow-canonical") || taskFlag < 0 || taskFlag+1 >= len(submitted.Argv) {
		t.Fatalf("invalid dispatch: %v", submitted)
	}
	task := submitted.Argv[taskFlag+1]
	for _, evidence := range []string{target.Head, target.Digest, target.Repository, target.Branch} {
		if !strings.Contains(task, evidence) {
			t.Errorf("review task omitted evidence %q: %s", evidence, task)
		}
	}
}

func TestReviewAdmissionRefusesUnavailableEvidencePathScopeOrQueue(t *testing.T) {
	t.Parallel()
	target := cockpitfleet.ReviewTarget{Path: t.TempDir()}
	resolver := mutationResolver{target}
	for _, tc := range []struct {
		name, id   string
		resolver   reviewResolver
		queueFails bool
		status     int
		code       string
	}{
		{"assessment", "selected", reviewEvidenceFixture{mutationResolver: resolver, err: errors.New("provider head unavailable")}, false, 409, "target_evidence_unavailable"},
		{"missing path", "selected", reviewEvidenceFixture{mutationResolver: resolver}, false, 409, "target_path_unavailable"},
		{"scope too long", strings.Repeat("a", 220), resolver, false, 400, "invalid_scope"},
		{"submission", "selected", resolver, true, 503, "worker_submission_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			queue := &mutationQueue{fail: tc.queueFails}
			reviews := &cockpitReviews{root: target.Path, executable: "/wb", resolve: tc.resolver, queue: queue}
			var response map[string]string
			reviewResponse(t, reviews.run, reviewRequest(t, reviewSelection{Kind: "pull_request", ID: tc.id}, "named-local", "review-pr-17"), tc.status, &response)
			if response["error"] != tc.code || len(queue.operations) != 0 {
				t.Fatalf("admission returned %v and recorded %d operations", response, len(queue.operations))
			}
		})
	}
}

func TestReviewWorkerLimitAdmitsExistingWorkerAndReleasesCompletedSlot(t *testing.T) {
	t.Parallel()
	reviews, queue := testReviews(t)
	for i := range 4 {
		worker := fmt.Sprintf("worker-%d", i)
		queue.workers = append(queue.workers, daemon.CockpitWorker{ID: worker})
		key, err := reviewKey(reviewOperationKey{Batch: fmt.Sprintf("request-%d", i), Kind: "worktree", ID: "known", Action: "review.run"})
		if err != nil {
			t.Fatal(err)
		}
		queue.operations = append(queue.operations, &daemonv1.Operation{OperationId: fmt.Sprintf("op-%d", i), IdempotencyKey: key, State: daemonv1.OperationState_OPERATION_STATE_QUEUED, TargetWorkerId: worker})
	}
	run := func(worker, key string, status int) map[string]string {
		t.Helper()
		var response map[string]string
		reviewResponse(t, reviews.run, reviewRequest(t, reviewSelection{Kind: "worktree", ID: "known"}, worker, key), status, &response)
		return response
	}
	if refusal := run("local", "another-job", 409); refusal["error"] != "review_worker_capacity_reached" || len(queue.submissions) != 0 {
		t.Fatalf("fifth worker admission: %v", refusal)
	}
	if replay := run("worker-1", "request-1", 200); replay["operation_id"] != "op-1" || len(queue.submissions) != 0 {
		t.Fatalf("replayed queued operation: %v", replay)
	}
	run("worker-0", "existing-worker", 202)
	queue.operations[1].State = daemonv1.OperationState_OPERATION_STATE_SUCCEEDED
	run("local", "another-job", 202)
	if len(queue.submissions) != 2 || queue.submissions[0].TargetWorkerId != "worker-0" || queue.submissions[1].TargetWorkerId != "local" {
		t.Fatalf("worker dispatches: %v", queue.submissions)
	}
}
