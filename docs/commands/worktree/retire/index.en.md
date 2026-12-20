---
command: wb worktree retire
---

## What it is for
<!-- section: what-it-is-for -->

`wb worktree retire` ends one named task, or one branch: it removes the task's
worktrees and branches once their work has landed. Modes cover work that did
not land: `--preserve` archives it, `--saved` drops only the local checkout of
work saved on origin, and `--discard` deletes unmerged work the founder decided
to drop. Every mode is a dry run until `--apply`.

## When to use it
<!-- section: when-to-use-it -->

Use it for one task you just finished or dropped. Use `wb clean` to sweep every
finished item across the fleet. Use `--discard` only for work someone decided
to throw away, such as a lane replaced by a squash or a comparison attempt that
lost: it deletes the checkout with its dirty files, the local branch and the
remote branch in every repository of the task, and archives nothing.

## Example
<!-- section: example -->

```sh
# Retire a landed task, including its origin branch
wb worktree retire my-task --apply --remote

# See what discarding a dropped task would delete, then delete it
wb worktree retire my-task --discard --confirm my-task
wb worktree retire my-task --discard --confirm my-task --apply

# Pin each head under refs/tags/retired/ before discarding
wb worktree retire my-task --discard --confirm my-task --keep-tag --apply
```

## Pitfalls
<!-- section: pitfalls -->

- Without landing evidence, plain retirement refuses. It never deletes
  unmerged work; that takes `--preserve`, `--saved` or `--discard`.
- `--discard` takes exactly one task, and `--confirm` must repeat its exact
  name. Any other retirement flag with it is a usage error (exit 2).
- An open pull request, a lifecycle lock, or a remote branch that moved after
  its SHA was printed refuses the whole task. Close the pull request first.
- An interrupted discard is finished by rerunning the same command.
