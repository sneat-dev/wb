package daemonhost

import (
	"context"
	"errors"

	"strings"
	"testing"

	"connectrpc.com/connect"
	cockpitfleet "github.com/sneat-dev/wb/internal/cockpit/fleet"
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
