---
command: wb agent image verify
---

## What it is for
<!-- section: what-it-is-for -->

`wb agent image verify` checks an image against the runtime contract and
records a verification receipt when it passes. The status is one of `current`,
`stale`, `missing` or `invalid`.

## When to use it
<!-- section: when-to-use-it -->

Use it after a build, after changing a provider credential, or to refresh the
receipt that admission requires for a contained run.

## Example
<!-- section: example -->

```sh
wb agent image verify
wb agent image verify sha256:<64 hex>
```

## Pitfalls
<!-- section: pitfalls -->

- A failed verification revokes the image's earlier receipt, so admission
  refuses it until verify passes again.
- Changing a configured credential makes an earlier receipt stale.
