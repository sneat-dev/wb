package daemonhost

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"github.com/sneat-dev/wb/internal/cockpit"
	cockpitfleet "github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/cockpitaction"
	daemonv1 "github.com/sneat-dev/wb/internal/gen/wb/daemon/v1"
)

const resolveCapability cockpit.Capability = "action.resolve"

type resolvePreview struct {
	Payload             cockpitaction.Payload
	Selection           reviewSelection
	Session             string
	Expires             time.Time
	Key, Worker, Signed string
}
type resolveInput struct {
	Target     reviewSelection `json:"target"`
	Parameters struct {
		Comment string `json:"comment,omitempty"`
	} `json:"parameters"`
	WorkerID       string `json:"worker_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	PreviewToken   string `json:"preview_token,omitempty"`
	Confirmation   string `json:"confirmation,omitempty"`
}

func resolveSession(r *http.Request) string {
	sum := sha256.Sum256([]byte(r.Header.Get(cockpit.SessionKeyHeader) + "\x00" + r.Header.Get("Cookie")))
	return hex.EncodeToString(sum[:])
}
func (r *cockpitReviews) registerResolve(server *cockpit.Server) {
	for _, action := range []string{"review.run", "pr.land", "worktree.retire", "branch.delete", "pr.close", "pr.comment"} {
		action := action
		cap := resolveCapability
		if action == "review.run" {
			cap = cockpit.CapabilityReviewRun
		}
		server.HandleOwner(http.MethodPost, cockpit.APIPrefix+"actions/"+action+"/preview", cap, func(w http.ResponseWriter, q *http.Request) { r.resolvePreview(w, q, action) })
		if action != "review.run" {
			server.HandleOwner(http.MethodPost, cockpit.APIPrefix+"actions/"+action+"/run", cap, func(w http.ResponseWriter, q *http.Request) { r.resolveRun(w, q, action) })
		}
	}
}
func (r *cockpitReviews) resolveActions(kind, id, repo string, p cockpit.Principal) []cockpitAction {
	target, known := r.resolve.ResolveReviewTarget(kind, id, repo)
	type descriptor struct{ id, title, safety string }
	var candidates []descriptor
	switch kind {
	case "worktree":
		candidates = []descriptor{{"worktree.retire", "Clean worktree and origin branch when proven safe", "destructive"}}
		known = known && !target.Canonical && target.Task != ""
	case "branch":
		candidates = []descriptor{{"branch.delete", "Delete unused local and origin branch when proven safe", "destructive"}}
	case "pull_request":
		candidates = []descriptor{
			{"pr.land", "Land pull request with WB guards", "guarded"},
			{"pr.close", "Close pull request", "guarded"},
			{"pr.comment", "Comment on pull request", "guarded"},
		}
	}
	result := []cockpitAction{}
	for _, a := range candidates {
		reason := ""
		if !known {
			reason = "Target must be local, readable and free of an active owner."
		}
		parameters := []any{}
		if a.id == "pr.comment" {
			parameters = append(parameters, map[string]any{"name": "comment", "type": "string", "required": true})
		}
		result = append(result, cockpitAction{ID: a.id, Title: a.title, Applicable: known, Reason: reason, Parameters: parameters, Capability: resolveCapability, Safety: a.safety, Authorized: p.Has(resolveCapability)})
	}
	return result
}

type resolveAssessment func(context.Context, reviewSelection) (cockpitaction.Snapshot, error)
type resolveAssessor interface {
	AssessReviewTarget(context.Context, string, string, string) (cockpitfleet.ReviewTarget, error)
}

func (r *cockpitReviews) assessResolve(ctx context.Context, s reviewSelection) (cockpitaction.Snapshot, error) {
	if r.resolveInspect != nil {
		return r.resolveInspect(ctx, s)
	}
	assessor, ok := r.resolve.(resolveAssessor)
	if !ok {
		return cockpitaction.Snapshot{}, fmt.Errorf("fresh assessment unavailable")
	}
	target, e := assessor.AssessReviewTarget(ctx, s.Kind, s.ID, s.Repository)
	if e != nil {
		return cockpitaction.Snapshot{}, e
	}
	snapshot := cockpitaction.Snapshot{Kind: s.Kind, ID: s.ID, Repository: target.Repository, Branch: target.Branch, Path: target.Path, Task: target.Task, Number: target.Number, Canonical: target.Canonical}
	return cockpitaction.Observe(ctx, snapshot, cockpitaction.DefaultPorts())
}
func (r *cockpitReviews) resolvePreview(w http.ResponseWriter, q *http.Request, action string) {
	var input resolveInput
	if !reviewDecode(w, q, &input) || input.WorkerID != "" || input.IdempotencyKey != "" || input.PreviewToken != "" || input.Confirmation != "" {
		reviewReply(w, 400, map[string]string{"error": "invalid_preview"})
		return
	}
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	var snapshot cockpitaction.Snapshot
	var err error
	if action == "review.run" {
		target, known := r.resolve.ResolveReviewTarget(input.Target.Kind, input.Target.ID, input.Target.Repository)
		if !known {
			reviewReply(w, 409, map[string]string{"error": "target_unavailable"})
			return
		}
		snapshot = cockpitaction.Snapshot{Kind: input.Target.Kind, ID: input.Target.ID, Repository: target.Repository, Branch: target.Branch, Path: target.Path, Task: target.Task, Number: target.Number, Canonical: target.Canonical}
	} else {
		snapshot, err = r.assessResolve(ctx, input.Target)
	}
	if err != nil || cockpitaction.ValidateAction(action, snapshot, input.Parameters.Comment) != nil {
		reviewReply(w, 409, map[string]string{"error": "target_unavailable_or_changed"})
		return
	}
	var nonce [32]byte
	// Go 1.27 crypto/rand.Read always fills the buffer or terminates the
	// process; it never returns an error.
	_, _ = rand.Read(nonce[:])
	token := hex.EncodeToString(nonce[:])
	now := time.Now()
	expires := now.Add(5 * time.Minute)
	preview := resolvePreview{Payload: cockpitaction.Payload{Action: action, Target: snapshot, Comment: input.Parameters.Comment, Root: r.root, Expires: now.Add(30 * time.Minute)}, Selection: input.Target, Session: resolveSession(q), Expires: expires}
	r.mu.Lock()
	if r.resolvePreviews == nil {
		r.resolvePreviews = map[string]resolvePreview{}
	}
	for key, p := range r.resolvePreviews {
		if now.After(p.Expires) {
			delete(r.resolvePreviews, key)
		}
	}
	if len(r.resolvePreviews) >= 100 {
		r.mu.Unlock()
		reviewReply(w, 429, map[string]string{"error": "too_many_previews"})
		return
	}
	r.resolvePreviews[token] = preview
	r.mu.Unlock()
	summary := fmt.Sprintf("%s: %s · %s · %s. Current local and remote refs will be checked again by the selected worker. WB guards must prove landing or safe cleanup before lifecycle changes.", action, snapshot.Repository, snapshot.Branch, snapshot.Head)
	if action == "review.run" {
		summary = fmt.Sprintf("Inspect %s in %s with a read-only review agent. Cockpit will verify the current commit when you submit. The review includes local uncommitted changes.", input.Target.Kind+" "+input.Target.ID, snapshot.Repository)
	}
	if action == "worktree.retire" || action == "branch.delete" {
		summary += " This removes the selected local worktree/ref and its unchanged origin branch after WB verifies landing evidence and any required recovery records."
	}
	if action == "pr.close" || action == "pr.comment" {
		summary += fmt.Sprintf(" This action applies to pull request %s#%d, including any commits arriving after the worker's final head check. GitHub does not provide an atomic head-conditional close or comment.", snapshot.Repository, snapshot.Number)
	}
	if action == "pr.comment" {
		summary += " Comment: " + input.Parameters.Comment
	}
	confirmation := ""
	if action != "review.run" {
		confirmation = snapshot.Branch
		if input.Target.Kind == "pull_request" {
			confirmation = fmt.Sprintf("%s#%d", snapshot.Repository, snapshot.Number)
		}
	}
	reviewReply(w, 200, map[string]any{"token": token, "summary": summary, "expires_at": expires, "confirmation": confirmation})
}
func (r *cockpitReviews) resolveRun(w http.ResponseWriter, q *http.Request, action string) {
	var input resolveInput
	if !reviewDecode(w, q, &input) || len(input.IdempotencyKey) < 8 || len(input.IdempotencyKey) > 64 || input.WorkerID == "" {
		reviewReply(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	preview, ok := r.resolvePreviews[input.PreviewToken]
	if !ok || preview.Session != resolveSession(q) || preview.Payload.Action != action || preview.Selection != input.Target || preview.Payload.Comment != input.Parameters.Comment {
		reviewReply(w, 409, map[string]string{"error": "invalid_preview"})
		return
	}
	confirmation := preview.Payload.Target.Branch
	if input.Target.Kind == "pull_request" {
		confirmation = fmt.Sprintf("%s#%d", preview.Payload.Target.Repository, preview.Payload.Target.Number)
	}
	if confirmation != input.Confirmation {
		reviewReply(w, 409, map[string]string{"error": "confirmation_required"})
		return
	}
	key, e := reviewKey(reviewOperationKey{Batch: input.IdempotencyKey, Kind: input.Target.Kind, ID: input.Target.ID, Repository: input.Target.Repository, Action: action})
	if e != nil {
		reviewReply(w, 400, map[string]string{"error": "invalid_scope"})
		return
	}
	operations, workers := r.queue.CockpitSnapshot(r.root)
	for _, op := range operations {
		if parsed, found := parseReviewKey(op.IdempotencyKey); found && parsed.Batch == input.IdempotencyKey {
			if op.IdempotencyKey != key || preview.Key != input.IdempotencyKey || preview.Worker != input.WorkerID {
				reviewReply(w, 409, map[string]string{"error": "idempotency_conflict"})
				return
			}
			reviewReply(w, 200, map[string]string{"operation_id": op.OperationId})
			return
		}
	}
	if time.Now().After(preview.Expires) {
		reviewReply(w, 409, map[string]string{"error": "preview_expired"})
		return
	}
	if preview.Key != "" && (preview.Key != input.IdempotencyKey || preview.Worker != input.WorkerID) {
		reviewReply(w, 409, map[string]string{"error": "preview_already_bound"})
		return
	}
	active := 0
	activeWorkers := map[string]bool{}
	for _, operation := range operations {
		state := reviewState(operation)
		if state == "queued" || state == "running" {
			active++
			activeWorkers[operation.TargetWorkerId] = true
		}
	}
	if active >= 20 {
		reviewReply(w, 409, map[string]string{"error": "action_capacity_reached"})
		return
	}
	if len(activeWorkers) >= 4 && !activeWorkers[input.WorkerID] {
		reviewReply(w, 409, map[string]string{"error": "active_worker_limit_reached"})
		return
	}
	compatible := false
	for _, worker := range workers {
		if worker.ID == input.WorkerID {
			compatible = true
		}
	}
	if !compatible {
		reviewReply(w, 409, map[string]string{"error": "local_worker_unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	fresh, e := r.assessResolve(ctx, input.Target)
	if e != nil || fresh != preview.Payload.Target {
		reviewReply(w, 409, map[string]string{"error": "target_changed"})
		return
	}
	payload := preview.Payload
	payload.Worker = input.WorkerID
	payload.Key = input.IdempotencyKey
	if len(r.resolveSigningPrivate) == 0 {
		var seed [ed25519.SeedSize]byte
		_, _ = rand.Read(seed[:])
		private := ed25519.NewKeyFromSeed(seed[:])
		r.resolveSigningPrivate = private
		r.resolveSigningPublic = private.Public().(ed25519.PublicKey)
	}
	signed, e := cockpitaction.Sign(payload, r.resolveSigningPrivate)
	if e != nil {
		reviewReply(w, 503, map[string]string{"error": "signing_unavailable"})
		return
	}
	preview.Key = input.IdempotencyKey
	preview.Worker = input.WorkerID
	preview.Signed = signed
	r.resolvePreviews[input.PreviewToken] = preview
	argv := []string{r.executable, "cockpit", "apply-action", "--", base64.RawURLEncoding.EncodeToString(r.resolveSigningPublic), signed}
	result, e := r.queue.SubmitOperation(q.Context(), connect.NewRequest(&daemonv1.SubmitOperationRequest{IdempotencyKey: key, WorkingDirectory: fresh.Path, Argv: argv, TargetWorkerId: input.WorkerID, CpuUnits: 1}))
	if e != nil {
		reviewReply(w, 503, map[string]string{"error": "worker_submission_failed"})
		return
	}
	reviewReply(w, 202, map[string]string{"operation_id": result.Msg.OperationId})
}
