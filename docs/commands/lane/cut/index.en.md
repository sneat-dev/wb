---
command: wb lane cut
---

## What it is for
<!-- section: what-it-is-for -->

`wb lane cut` turns the current state of a task's work branch into one
reviewable commit, `lane/<task>/<n>`, on top of the integration branch. The
work branch itself is pushed as often as you like and is never reviewed,
merged or rewritten; reviewers read the lane SHA, and
`wb integration merge` merges it.

## When to use it
<!-- section: when-to-use-it -->

Run it in the task's worktree when the work branch is ready for a review
round. After a lane has merged into the integration branch, merge
`origin/<integration>` into the work branch and push before the next cut, so
later fixes and reverts reach the next lane. A lane whose review said
`land=no` never merged and needs no sync.

## Example
<!-- section: example -->

```sh
# Cut the next lane of this worktree's task against integration/demo
wb lane cut --integration integration/demo

# The same, from another directory, as JSON
wb lane cut --integration integration/demo --worktree ~/work/my-task --format json
```

## Pitfalls
<!-- section: pitfalls -->

- A dirty tree, an unpushed head, a merged lane the work branch has not
  synced (`lane-cut-sync-needed`), a conflict or an empty delta is a finding
  (exit 1) and no lane is created.
- A cut never deletes or rewrites a lane; each cut takes the next number.
- Only the newest lane of a task merges: an older one is refused
  (`integration-lane-superseded`), and so is a lane cut before a lower lane of
  its task merged (`integration-lane-unsynced`).
