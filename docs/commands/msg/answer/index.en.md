---
command: wb msg answer
---

## What it is for
<!-- section: what-it-is-for -->

Answer a private question as its assigned agent.

## When to use it
<!-- section: when-to-use-it -->

Use the ID from pending or thread on the same isolated shared board.

## Example
<!-- section: example -->

```sh
wb msg answer QUESTION_ID --board fixture --idempotency-key answer-alias "Keep"
```

## Pitfalls
<!-- section: pitfalls -->

Use a listed choice when the requester supplied choices. The authenticated shared service checks assignment.
