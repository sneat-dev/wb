---
command: wb history line
---

## What it is for
<!-- section: what-it-is-for -->

`wb history line` names the lane branch, task, lane commit, merge commit,
review URL and reviewer that last changed one line on origin's default
branch (or another branch with `--ref`).

## When to use it
<!-- section: when-to-use-it -->

Run it from any checkout of the repository when you need the review behind a
line: before changing code whose intent is unclear, or while tracing a
regression to the task that introduced it.

## Example
<!-- section: example -->

```sh
# The lane and review behind line 42 on the default branch
wb history line internal/app/app.go:42

# The same line on a release branch, as JSON
wb history line internal/app/app.go:42 --ref release --format json
```

## Pitfalls
<!-- section: pitfalls -->

- The path is relative to the repository root, even when you run it from a
  subdirectory that holds a file of the same name.
- A line that no recorded lane merge brought in is a finding
  (`history-line-no-lane`, exit 1), not an error.
