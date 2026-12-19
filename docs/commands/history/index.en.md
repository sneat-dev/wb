---
command: wb history
---

## What it is for
<!-- section: what-it-is-for -->

`wb history` traces what is on the default branch back to the lanes that
brought it in, their tasks and their reviews.

## When to use it
<!-- section: when-to-use-it -->

Use it when you need to know which task and which review are responsible for
a line of code, for example while investigating a regression.

## Example
<!-- section: example -->

```sh
# Who brought in line 42 of internal/app/app.go?
wb history line internal/app/app.go:42
```

## Pitfalls
<!-- section: pitfalls -->

- It reads only lane merges WB recorded; work that reached the branch any
  other way names no lane.
