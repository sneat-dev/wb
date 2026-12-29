---
command: wb msg cancel
---

## What it is for
<!-- section: what-it-is-for -->

Cancel a question you asked on the isolated shared board.

## When to use it
<!-- section: when-to-use-it -->

Cancel a blocking question when you have chosen a different approach and no longer need input.

## Example
<!-- section: example -->

```sh
wb msg cancel QUESTION_ID --board fixture --idempotency-key cancel-current-question
```

## Pitfalls
<!-- section: pitfalls -->

The shared service checks requester identity and whether the question is still pending.
