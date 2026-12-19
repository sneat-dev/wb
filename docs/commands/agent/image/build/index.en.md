---
command: wb agent image build
---

## What it is for
<!-- section: what-it-is-for -->

`wb agent image build` builds the embedded recipe for this Docker Engine's
native platform, verifies the result and prints its image ID. Nothing is pushed
and no registry is used.

## When to use it
<!-- section: when-to-use-it -->

Use it to prepare a host for contained agent runs. With `--apply` it also
writes the ID to `agents.execution.image` in `wb.yaml`, after a backup.

## Example
<!-- section: example -->

```sh
wb agent image build
wb agent image build --apply
```

## Pitfalls
<!-- section: pitfalls -->

- There is one image per recipe per engine. When one exists the build stops
  with `build.exists`; remove it with `docker image rm <id>` to rebuild, or use
  `--apply` to verify and reuse it.
- The provider credential must resolve before anything is built.
- A rejected image is removed only when this build created it.
