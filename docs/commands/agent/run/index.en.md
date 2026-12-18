---
command: wb agent run
---

## What it is for
<!-- section: what-it-is-for -->

`wb agent run` hands one bounded task to a configured agent harness and runs
it in an isolated worktree. A task type from `wb.yaml` decides which profile,
harness and model run it, and which validation suites the result must pass.

## When to use it
<!-- section: when-to-use-it -->

Use it to delegate a well-scoped change to another model, to run several
tasks in parallel, or to keep an experiment away from your own checkout. It
returns as soon as the worker starts; follow it with `wb agent await` and
`wb agent review`.

## Example
<!-- section: example -->

```sh
# Preview what would run, then start it and wait for the result
wb agent run --task-type coding --dry-run --task-file task.md
wb agent run --task-type coding --task-file task.md --wait
```

## Pitfalls
<!-- section: pitfalls -->

- A vague task produces a vague result. Write what done means and how to
  check it in the task file.
- `--effort` asks the model to think harder; `--task-complexity` chooses which
  profile runs. They are not the same setting.
- A run in the current checkout refuses existing uncommitted work unless you
  pass `--allow-dirty`.
