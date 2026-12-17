package worktrees

import "testing"

func TestWithoutCreationBriefBodiesBlanksOnlyPromptsThatAreTheBrief(t *testing.T) {
	t.Parallel()
	original := &OriginalPromptView{SHA256: "task-sha", Body: "the task"}
	view := WithoutCreationBriefBodies(WorkLogView{
		Claim:          &WorkLogClaimView{BriefDigest: "task-sha"},
		OriginalPrompt: original,
		Prompts:        []PromptRecord{{SHA256: "task-sha", Body: "the task"}, {SHA256: "other", Body: "a steer"}},
	})
	if view.OriginalPrompt.Body != "" || view.Prompts[0].Body != "" || view.Prompts[1].Body != "a steer" || original.Body != "the task" {
		t.Fatalf("view = %+v %+v; the caller's prompt = %+v", view.OriginalPrompt, view.Prompts, original)
	}
	kept := WithoutCreationBriefBodies(WorkLogView{Claim: &WorkLogClaimView{BriefDigest: "task-sha"}, OriginalPrompt: &OriginalPromptView{SHA256: "request-sha", Body: "the request"}})
	if kept.OriginalPrompt.Body != "the request" {
		t.Fatalf("a different original prompt lost its body: %+v", kept.OriginalPrompt)
	}
	if none := WithoutCreationBriefBodies(WorkLogView{OriginalPrompt: &OriginalPromptView{Body: "kept"}}); none.OriginalPrompt.Body != "kept" {
		t.Fatalf("a view without a creation brief changed: %+v", none.OriginalPrompt)
	}
}
