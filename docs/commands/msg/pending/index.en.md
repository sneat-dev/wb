---
command: wb msg pending
---

## What it is for
<!-- section: what-it-is-for -->

List questions the selected isolated shared board assigns to this agent.

## When to use it
<!-- section: when-to-use-it -->

Drain pending questions before starting the next task.

## Example
<!-- section: example -->

```sh
wb msg pending --board fixture --format json
```

## Pitfalls
<!-- section: pitfalls -->

Keep the same board and session when continuing a page.
