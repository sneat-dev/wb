---
command: wb agent image
---

## What it is for
<!-- section: what-it-is-for -->

`wb agent image` builds and verifies the keyless container image that
contained agent runs execute in. Each host builds its own image from the recipe
embedded in the `wb` binary.

## When to use it
<!-- section: when-to-use-it -->

Use it once per host, and again after a `wb` release that carries a new recipe,
before running contained agents.

## Example
<!-- section: example -->

```sh
wb agent image build --apply
wb agent image verify
```

## Pitfalls
<!-- section: pitfalls -->

- An image ID is meaningful only on the host that built it.
- A contained run is admitted only for an image with a passing verification
  receipt for this binary's recipe.
