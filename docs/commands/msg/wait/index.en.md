---
command: wb msg wait
---

## What it is for
<!-- section: what-it-is-for -->

Block for new eligible activity until the timeout expires.

## When to use it
<!-- section: when-to-use-it -->

Use a local MessageBoard worktree or an explicitly configured isolated shared board. Use the activity cursor returned by inbox or a prior wait.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg wait --board local --worktree . --cursor CURSOR --timeout 1m --format json
```

## Pitfalls
<!-- section: pitfalls -->

Use the same subscription as the cursor. On an isolated shared board, select the question with `--id ID --until answered` and use a timeout of 1–25 whole seconds. The shared wait defaults to 25 seconds. Longer shared waits require repeated calls. Waiting leaves read and acknowledgement state untouched. Ordinary local cleanup does not create an arrival or change the cursor sequence.
