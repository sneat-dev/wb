---
command: wb task check
---

## What it is for
<!-- section: what-it-is-for -->

`wb task check` is the last step of a task: it checks an agent's finished
work against the brief it was given. Mechanical checks run first (a clean
tree, every changed path inside the brief's scope, every listed check passing
at the head). Then voting models answer one question per acceptance
criterion.

## When to use it
<!-- section: when-to-use-it -->

Run it in the task's worktree when the agent says it is done, before you land
the work. Pass the agent's report with `--report` to also ask whether its
claims match the diff.

## Example
<!-- section: example -->

```sh
# Check the worktree you are in
wb task check

# Check a named task at a given commit, as JSON
wb task check --task fix-login --head 1a2b3c4 --format json
```

## Pitfalls
<!-- section: pitfalls -->

- A worktree without an archived brief is a finding, not a pass.
- Exit code 1 means FIX or a mechanical finding; read the findings before
  re-running.
- The checks listed in the brief need a passing `wb run` at the same head
  commit, so run them through `wb run` first.
