---
name: wb-change
description: Deliver a safe code change through WB worktrees, fleet-standard hooks, local verification, and coordinated pull requests. Use for implementation work, especially when multiple repositories or paired provider and consumer PRs must pass together.
---

# WB change

Compose the low-level skills; do not restate their command details.

1. Confirm the required WB surface with `$wb-install`.
2. Identify every repository that needs edits. Before creating another task,
   use `$wb-worktrees`' compact active-work preflight and check relevant PRs.
3. Use `$wb-worktrees` to create all editable checkouts in one task.
4. Use `$wb-hooks` to check or repair fleet-standard hooks.
5. Implement and run only the smallest targeted checks needed for the changed
   behavior. Do not repeat broad checks that the landing receipt or CI owns.
6. Push once per meaningful revision and let the managed hook policy classify
   any remaining local work.
7. Hand each conflict-free completed batch to `$wb-merge` and use
   `wb worktree merge <source-worktree...> --route auto --cleanup --progress`; split it
   into `prepare` and `land` only when dependent agents need the candidate SHA
   before remote checks finish. Escalate actual conflicts or behavioral choices.
8. Confirm the receipt reached the exact remote target and cleanup is complete;
   resume the same receipt rather than rebuilding PR/merge state manually.

Before finishing work in a shared checkout, check
[worktree messaging](../wb-worktrees/references/messaging.md) and send any
handoff to the joined session responsible for the next action.

Read [completion.md](references/completion.md) before reporting a terminal
result. It is the canonical definition of done for this workflow; always state
whether the outcome is `implemented`, `published`, `landed`, or `blocked`.

Keep read-only sibling repositories on clean, freshly synchronized canonical
`main`. If a sibling needs any modification, include it in the task's WB
worktrees.

Read [paired-prs.md](references/paired-prs.md) when a provider change can break
its wired consumer or E2E harness.

Minimize work by reusing existing branches, worktrees, reports, and PRs.
Never bypass a guard or hook to save time: that only moves the failure to a
more expensive CI run.
