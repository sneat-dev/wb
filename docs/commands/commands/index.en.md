---
command: wb commands
---

## What it is for
<!-- section: what-it-is-for -->

`wb commands` finds the WB command for an intent without opening every help
page. It searches the paths, summaries, examples, aliases and discovery terms
of every public command, and it prints the whole catalog as JSON for agents
and adapters.

## When to use it
<!-- section: when-to-use-it -->

Use it when you know what you want to do but not which command does it, or
when a script or agent needs the command list as data. Use
`wb commands --format json --full` to export the complete reference that the
documentation site is built from.

## Example
<!-- section: example -->

```sh
# Which command finishes and lands agent work?
wb commands --search "finish work" --format json

# Every public command, one per line
wb commands
```

## Pitfalls
<!-- section: pitfalls -->

- Every search word must match, so a long query can return nothing; drop a
  word and search again.
- `--full` needs `--format json` and cannot be combined with `--search`.
