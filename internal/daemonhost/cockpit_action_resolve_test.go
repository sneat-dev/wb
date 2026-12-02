package daemonhost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sneat-dev/wb/internal/githubobserver/testfixture"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/sneat-dev/wb/internal/cockpit"
	cockpitfleet "github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/cockpitaction"
	"github.com/sneat-dev/wb/internal/daemon"
	daemonv1 "github.com/sneat-dev/wb/internal/gen/wb/daemon/v1"
)

type mutationResolver struct{ target cockpitfleet.ReviewTarget }

func (r mutationResolver) ResolveReviewTarget(kind, id, repo string) (cockpitfleet.ReviewTarget, bool) {
	return r.target, id == "selected"
}
func (r mutationResolver) AssessReviewTarget(context.Context, string, string, string) (cockpitfleet.ReviewTarget, error) {
	return r.target, nil
}

type mutationQueue struct {
	workers     []daemon.CockpitWorker
	fail        bool
	operations  []*daemonv1.Operation
	submissions []*daemonv1.SubmitOperationRequest
}

func (q *mutationQueue) CockpitSnapshot(string) ([]*daemonv1.Operation, []daemon.CockpitWorker) {
	if q.workers != nil {
		return q.operations, q.workers
	}
	return q.operations, []daemon.CockpitWorker{{ID: "named-local"}}
}
func (q *mutationQueue) SubmitOperation(_ context.Context, r *connect.Request[daemonv1.SubmitOperationRequest]) (*connect.Response[daemonv1.Operation], error) {
	if q.fail {
		return nil, errors.New("private submission error")
	}
	q.submissions = append(q.submissions, r.Msg)
	op := &daemonv1.Operation{OperationId: "durable", IdempotencyKey: r.Msg.IdempotencyKey, State: daemonv1.OperationState_OPERATION_STATE_QUEUED, TargetWorkerId: r.Msg.TargetWorkerId}
	q.operations = append(q.operations, op)
	return connect.NewResponse(op), nil
}
func mutationFixture(t *testing.T) (*cockpitReviews, *mutationQueue) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "repo")
	remote := filepath.Join(root, "origin")
	for _, args := range [][]string{{"init", "--initial-branch", "feature", dir}, {"init", "--bare", remote}, {"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "fixture"}, {"-C", dir, "remote", "add", "origin", remote}} {
		if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("fixture: %v %s", e, b)
		}
	}
	q := &mutationQueue{}
	reviews := &cockpitReviews{root: root, executable: "/wb", queue: q, resolve: mutationResolver{cockpitfleet.ReviewTarget{Repository: "org/repo", Path: dir, Branch: "feature", Task: "selected"}}}
	reviews.resolveInspect = func(ctx context.Context, s reviewSelection) (cockpitaction.Snapshot, error) {
		ports := cockpitaction.DefaultPorts()
		ports.Remote = func(context.Context, string, string) (string, error) { return "remote-head", nil }
		return cockpitaction.Observe(ctx, cockpitaction.Snapshot{Kind: s.Kind, ID: s.ID, Repository: "org/repo", Branch: "feature", Path: dir, Task: "selected"}, ports)
	}
	return reviews, q
}

func TestMutationNonceBindsSessionParametersConfirmationAndIdempotency(t *testing.T) {
	t.Parallel()
	r, queue := mutationFixture(t)
	selection := reviewSelection{Kind: "worktree", ID: "selected", Repository: "repo-id"}
	previewBody, _ := json.Marshal(map[string]any{"target": selection, "parameters": map[string]any{}})
	request := httptest.NewRequest("POST", "/", strings.NewReader(string(previewBody)))
	request.Header.Set("Cookie", "owner=session-one")
	recorder := httptest.NewRecorder()
	r.resolvePreview(recorder, request, "worktree.retire")
	if recorder.Code != 200 {
		t.Fatalf("preview: %d %s", recorder.Code, recorder.Body.String())
	}
	var preview struct{ Token, Confirmation string }
	if e := json.Unmarshal(recorder.Body.Bytes(), &preview); e != nil {
		t.Fatal(e)
	}
	body := map[string]any{"target": selection, "parameters": map[string]any{}, "worker_id": "named-local", "idempotency_key": "request-one", "preview_token": preview.Token, "confirmation": preview.Confirmation}
	submit := func(cookie string) int {
		data, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/", strings.NewReader(string(data)))
		req.Header.Set("Cookie", cookie)
		out := httptest.NewRecorder()
		r.resolveRun(out, req, "worktree.retire")
		return out.Code
	}
	if code := submit("owner=another-session"); code != 409 {
		t.Fatalf("replayed another session: %d", code)
	}
	body["confirmation"] = "wrong"
	if code := submit("owner=session-one"); code != 409 {
		t.Fatalf("accepted wrong confirmation: %d", code)
	}
	body["confirmation"] = preview.Confirmation
	for _, want := range []int{202, 200} {
		if code := submit("owner=session-one"); code != want {
			t.Fatalf("submission=%d want=%d", code, want)
		}
	}
	if len(queue.submissions) != 1 {
		t.Fatalf("duplicate disposition: %d", len(queue.submissions))
	}
	argv := queue.submissions[0].Argv
	if strings.Contains(strings.Join(argv, " "), "owner=session") || queue.submissions[0].LocalRawCommand || queue.submissions[0].TargetWorkerId != "named-local" {
		t.Fatal("escaped worker authority")
	}
	if len(argv) != 6 || argv[3] != "--" {
		t.Fatalf("signed arguments must follow the end-of-options marker: %v", argv)
	}
	public, e := base64.RawURLEncoding.DecodeString(argv[len(argv)-2])
	if e != nil {
		t.Fatal(e)
	}
	payload, e := cockpitaction.Verify(argv[len(argv)-1], public, time.Now())
	if e != nil || payload.Action != "worktree.retire" || payload.Target.Branch != "feature" {
		t.Fatalf("unsigned or mismatched queued snapshot %+v %v", payload, e)
	}
	body["parameters"] = map[string]any{"comment": "changed"}
	if code := submit("owner=session-one"); code != 409 {
		t.Fatalf("accepted changed intent: %d", code)
	}
	body["parameters"] = map[string]any{}
	body["worker_id"] = "other"
	if code := submit("owner=session-one"); code != 409 {
		t.Fatalf("accepted changed worker: %d", code)
	}
}
func TestMutationRejectsDirtyDriftAndExpiredPreviewWithoutQueueing(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"expired", "missing", "dirty"} {
		t.Run(failure, func(t *testing.T) {
			r, q := mutationFixture(t)
			target := reviewSelection{Kind: "worktree", ID: "selected"}
			snapshot, e := r.assessResolve(context.Background(), target)
			if e != nil {
				t.Fatal(e)
			}
			request := httptest.NewRequest("POST", "/", nil)
			r.resolvePreviews = map[string]resolvePreview{"nonce": {Payload: cockpitaction.Payload{Action: "worktree.retire", Target: snapshot}, Selection: target, Session: resolveSession(request), Expires: time.Now().Add(time.Minute)}}
			if failure == "expired" {
				p := r.resolvePreviews["nonce"]
				p.Expires = time.Now().Add(-time.Minute)
				r.resolvePreviews["nonce"] = p
			}
			nonce := "nonce"
			if failure == "missing" {
				nonce = "missing"
			}
			if failure == "dirty" {
				if b, e := exec.Command("git", "-C", snapshot.Path, "checkout", "-b", "changed").CombinedOutput(); e != nil {
					t.Fatalf("fixture branch: %v %s", e, b)
				}
			}
			body, _ := json.Marshal(map[string]any{"target": target, "parameters": map[string]any{}, "worker_id": "named-local", "idempotency_key": "request-key", "preview_token": nonce, "confirmation": "feature"})
			out := httptest.NewRecorder()
			r.resolveRun(out, httptest.NewRequest("POST", "/", strings.NewReader(string(body))), "worktree.retire")
			if out.Code != 409 || len(q.submissions) > 0 {
				t.Fatalf("unsafe queue status=%d", out.Code)
			}
		})
	}
}

func TestMutationRegistryOffersOnlyTypedKindSpecificCapabilities(t *testing.T) {
	t.Parallel()
	r, _ := mutationFixture(t)
	for _, kind := range []string{"worktree", "branch", "pull_request", "unknown"} {
		for _, known := range []bool{true, false} {
			id := "selected"
			if !known {
				id = "missing"
			}
			actions := r.resolveActions(kind, id, "", cockpit.Principal{Capabilities: []cockpit.Capability{resolveCapability}})
			for _, action := range actions {
				if !action.Authorized || action.Applicable != known {
					t.Fatalf("availability=%+v known=%v", action, known)
				}
				if !known && action.Reason == "" {
					t.Fatal("missing refusal reason")
				}
				if action.ID == "pr.comment" && len(action.Parameters) != 1 {
					t.Fatal("comment input not declared")
				}
			}
		}
	}
	for _, action := range r.resolveActions("worktree", "selected", "", cockpit.Principal{}) {
		if action.Authorized {
			t.Fatal("anonymous mutation authorized")
		}
	}
}
func TestMutationPreviewRejectsMalformedUnavailableAndUnboundedNonceRequests(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"malformed", "unknown-review", "failed-assessment", "invalid-action", "capacity", "pr-comment", "review", "pr-close", "expired-prune"} {
		t.Run(failure, func(t *testing.T) {
			r, _ := mutationFixture(t)
			target := reviewSelection{Kind: "worktree", ID: "selected"}
			action := "worktree.retire"
			parameters := map[string]any{}
			switch failure {
			case "unknown-review":
				action = "review.run"
				target.ID = "missing"
			case "failed-assessment":
				r.resolveInspect = func(context.Context, reviewSelection) (cockpitaction.Snapshot, error) {
					return cockpitaction.Snapshot{}, errors.New("private path")
				}
			case "invalid-action":
				action = "invalid"
			case "review":
				action = "review.run"
			case "pr-comment", "pr-close":
				target.Kind = "pull_request"
				action = "pr.close"
				if failure == "pr-comment" {
					action = "pr.comment"
					parameters["comment"] = "Exact requested comment"
				}
				r.resolveInspect = func(context.Context, reviewSelection) (cockpitaction.Snapshot, error) {
					return cockpitaction.Snapshot{Kind: "pull_request", ID: "selected", Repository: "org/repo", Branch: "feature", Path: "/checkout", Number: 7, State: "open"}, nil
				}
			}
			if failure == "capacity" {
				r.resolvePreviews = map[string]resolvePreview{}
				for i := range 100 {
					r.resolvePreviews[fmt.Sprint(i)] = resolvePreview{Expires: time.Now().Add(time.Hour)}
				}
			}
			if failure == "expired-prune" {
				r.resolvePreviews = map[string]resolvePreview{"expired": {Expires: time.Now().Add(-time.Hour)}}
			}
			body, _ := json.Marshal(map[string]any{"target": target, "parameters": parameters})
			if failure == "malformed" {
				body = []byte(`{"argv":["rm"]}`)
			}
			out := httptest.NewRecorder()
			r.resolvePreview(out, httptest.NewRequest("POST", "/", strings.NewReader(string(body))), action)
			want := 200
			switch failure {
			case "malformed":
				want = 400
			case "unknown-review", "failed-assessment", "invalid-action":
				want = 409
			case "capacity":
				want = 429
			}
			if out.Code != want {
				t.Fatalf("%s got=%d want=%d %s", failure, out.Code, want, out.Body.String())
			}
			if strings.Contains(out.Body.String(), "private path") {
				t.Fatal("private assessment error leaked")
			}
			if failure == "pr-comment" && !strings.Contains(out.Body.String(), "Exact requested comment") {
				t.Fatal("comment intent omitted")
			}
			if failure == "expired-prune" {
				if _, found := r.resolvePreviews["expired"]; found {
					t.Fatal("expired nonce not pruned")
				}
			}
		})
	}
}
func preparedMutation(t *testing.T) (*cockpitReviews, *mutationQueue, map[string]any) {
	t.Helper()
	r, q := mutationFixture(t)
	target := reviewSelection{Kind: "worktree", ID: "selected"}
	snapshot, e := r.assessResolve(context.Background(), target)
	if e != nil {
		t.Fatal(e)
	}
	request := httptest.NewRequest("POST", "/", nil)
	r.resolvePreviews = map[string]resolvePreview{"nonce": {Payload: cockpitaction.Payload{Action: "worktree.retire", Target: snapshot, Root: r.root, Expires: time.Now().Add(time.Hour)}, Selection: target, Session: resolveSession(request), Expires: time.Now().Add(time.Minute)}}
	return r, q, map[string]any{"target": target, "parameters": map[string]any{}, "worker_id": "named-local", "idempotency_key": "request-key", "preview_token": "nonce", "confirmation": "feature"}
}
func TestMutationRunEnforcesQueueBoundsAndImmutableIntentOnFailure(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"malformed", "scope", "already-bound", "capacity", "worker-capacity", "worker-absent", "target-error", "signing-error", "submission-error", "pr-confirmation"} {
		t.Run(failure, func(t *testing.T) {
			r, q, body := preparedMutation(t)
			action := "worktree.retire"
			switch failure {
			case "scope":
				body["target"] = reviewSelection{Kind: "worktree", ID: strings.Repeat("x", 220)}
				p := r.resolvePreviews["nonce"]
				p.Selection = body["target"].(reviewSelection)
				r.resolvePreviews["nonce"] = p
			case "already-bound":
				p := r.resolvePreviews["nonce"]
				p.Key = "other-key"
				r.resolvePreviews["nonce"] = p
			case "capacity":
				for range 20 {
					q.operations = append(q.operations, &daemonv1.Operation{State: daemonv1.OperationState_OPERATION_STATE_RUNNING})
				}
			case "worker-capacity":
				for i := range 4 {
					q.operations = append(q.operations, &daemonv1.Operation{State: daemonv1.OperationState_OPERATION_STATE_RUNNING, TargetWorkerId: fmt.Sprintf("other-%d", i)})
				}
			case "worker-absent":
				q.workers = []daemon.CockpitWorker{}
			case "target-error":
				r.resolveInspect = func(context.Context, reviewSelection) (cockpitaction.Snapshot, error) {
					return cockpitaction.Snapshot{}, errors.New("private source read")
				}
			case "signing-error":
				r.resolveSigningPrivate = []byte("invalid")
			case "submission-error":
				q.fail = true
			case "pr-confirmation":
				action = "pr.close"
				p := r.resolvePreviews["nonce"]
				p.Payload.Action = action
				p.Selection.Kind = "pull_request"
				p.Payload.Target.Number = 7
				r.resolvePreviews["nonce"] = p
				body["target"] = p.Selection
				body["confirmation"] = "wrong-pr"
			}
			data, _ := json.Marshal(body)
			if failure == "malformed" {
				data = []byte(`{}`)
			}
			out := httptest.NewRecorder()
			r.resolveRun(out, httptest.NewRequest("POST", "/", strings.NewReader(string(data))), action)
			want := 409
			if failure == "malformed" || failure == "scope" {
				want = 400
			}
			if failure == "signing-error" || failure == "submission-error" {
				want = 503
			}
			if out.Code != want || len(q.submissions) > 0 {
				t.Fatalf("%s=%d want=%d body=%s", failure, out.Code, want, out.Body.String())
			}
			if strings.Contains(out.Body.String(), "private") {
				t.Fatal("private errors leaked")
			}
		})
	}
}
func TestMutationAssessmentUsesRealHardenedSourceReaderWithFakeProvider(t *testing.T) {
	r, _ := mutationFixture(t)
	r.resolveInspect = nil
	head := strings.Repeat("a", 40)
	_ = testfixture.InstallGH(t, "#!/bin/sh\nprintf '%s' '[{\"ref\":\"refs/heads/feature\",\"object\":{\"sha\":\""+head+"\"}}]'\n")
	snapshot, e := r.assessResolve(context.Background(), reviewSelection{Kind: "worktree", ID: "selected"})
	if e != nil || snapshot.LocalHead == "" || snapshot.RemoteHead != head {
		t.Fatalf("fresh snapshot %+v %v", snapshot, e)
	}
}

func TestRegisteredDispositionEndpointsRequireOwnerAndValidateRequests(t *testing.T) {
	t.Parallel()
	reviews, _ := mutationFixture(t)
	server := cockpit.New(cockpit.Options{CanonicalHost: "127.0.0.1"})
	reviews.registerResolve(server)
	mounts := server.Mounts()
	const origin = "http://127.0.0.1:8766"
	login, err := server.MintLoginCode()
	if err != nil {
		t.Fatal(err)
	}
	session := httptest.NewRecorder()
	mounts[cockpit.PagePrefix].ServeHTTP(session, httptest.NewRequest(http.MethodGet, origin+cockpit.LoginPath+"?code="+login.Code, nil))
	if session.Code != http.StatusSeeOther || len(session.Result().Cookies()) != 1 {
		t.Fatalf("local login failed: status %d", session.Code)
	}
	for _, path := range []string{"actions/review.run/preview", "actions/worktree.retire/run"} {
		request := func(owner bool) *httptest.ResponseRecorder {
			q := httptest.NewRequest(http.MethodPost, origin+cockpit.APIPrefix+path, strings.NewReader(`{}`))
			q.Header.Set("Origin", origin)
			q.Header.Set("Content-Type", "application/json")
			if owner {
				q.AddCookie(session.Result().Cookies()[0])
				q.Header.Set(cockpit.SessionKeyHeader, login.Key)
			}
			w := httptest.NewRecorder()
			mounts[cockpit.APIPrefix].ServeHTTP(w, q)
			return w
		}
		if result := request(false); result.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s: %d", path, result.Code)
		}
		result := request(true)
		// Once authenticated, the empty intent is rejected by the registered action.
		if result.Code != http.StatusBadRequest && result.Code != http.StatusConflict {
			t.Fatalf("owner %s: %d %s", path, result.Code, result.Body)
		}
	}
}

type failingFreshReviewResolver struct{ mutationResolver }

func (failingFreshReviewResolver) AssessReviewTarget(context.Context, string, string, string) (cockpitfleet.ReviewTarget, error) {
	return cockpitfleet.ReviewTarget{}, errors.New("dirty worktree held by an owner")
}

func TestDispositionRefusesWhenFreshEvidenceIsUnavailable(t *testing.T) {
	t.Parallel()
	reviews, _ := testReviews(t)
	target := reviewSelection{Kind: "worktree", ID: "known"}
	if _, err := reviews.assessResolve(context.Background(), target); err == nil || err.Error() != "fresh assessment unavailable" {
		t.Fatalf("resolver without a live assessment returned %v", err)
	}
	reviews.resolve = failingFreshReviewResolver{}
	if _, err := reviews.assessResolve(context.Background(), target); err == nil || !strings.Contains(err.Error(), "held by an owner") {
		t.Fatalf("lost refusal from the live assessment: %v", err)
	}
}
