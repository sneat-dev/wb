---
command: wb branch saved
---

## What it is for
<!-- section: what-it-is-for -->

`wb branch saved` finds origin branches kept by `wb worktree retire --saved`.
It compares each recorded run and commit with the live branch and reports
what can be retired, what has a receiving owner and what still needs attention.

## When to use it
<!-- section: when-to-use-it -->

Review the remaining refs at session close. Use `--target` to check a specific
landing branch. For unique commits, first check the private destination with
`wb branch archive-target`. Supply a reviewed JSON array of 1–256 entries from
the preview's `manifest` to `--archive`. WB verifies an independent fetch and
records the recovery digest before it attempts any deletion.

## Example
<!-- section: example -->

```sh
wb branch saved --repo acme/app --format json
wb branch saved --repo acme/app --archive reviewed.json
wb branch saved --repo acme/app --restore "$recovery" --branch topic/example
```

These commands preview the operation. To apply a reviewed plan, repeat its
command with `--plan` and the digest it returned, plus `--apply`. Omit
`--branch` to preview restoring the whole archive.

## Pitfalls
<!-- section: pitfalls -->

Keep the local recovery receipt. Restore refuses an existing ref. Refresh
peer snapshots before retrying a blocked plan. Check open PRs, downstream
branches and live claims. A name match alone cannot authorize deletion.
After the receiver confirms completion, preview `--release-handoff` with
the recorded handoff ID. Applying that plan only clears the local hold.
Review the remote again before retiring it.
