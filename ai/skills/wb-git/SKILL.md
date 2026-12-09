---
name: wb-git
description: Use governed write-boundary Git commands (`wb git commit` and `wb git push`) during the iterative fix loop after a PR or integration candidate is already open. Keeps canonical clones safe, applies org/repo author identity and WB provenance trailers, runs pre-commit/pre-push hooks through WB CPU admission, catches Go/CI-parity drift locally before pushing, atomically syncs merge receipts on `wb/integration/...` branches, chains `--wait` into `wb ci wait`, and records privacy-safe telemetry for `wb run --history` and Cockpit. Never wraps read-only `git status`, `git diff`, `git log`, or `git show` — run raw `git` for inspection.
---

# WB git

WB wraps **only** the Git write boundaries — `wb git commit` and `wb git push` —
to close the iterative fix loop after a pull request or integration candidate is
already open.

Do **not** look for `wb git status`, `wb git diff`, `wb git log`, or `wb git
show`: read-only Git inspection stays raw `git`.

## Fast path

```sh
wb git commit -m fix-nil-response --format json
wb git commit --all -m fix-error-mapping --quiet
wb git commit --amend --quiet
wb git push --format json
wb git push --wait --format json
wb git push --force-with-lease --reason rebased-onto-main --quiet
```

## When to use `wb git` vs other WB verbs

- **Opening a brand-new PR** from an isolated worktree → `wb pr create` (or
  `wb worktree land` / `wb land` to deliver directly).
- **Iterating on an already-open PR or `wb/integration/...` candidate branch**
  (addressing review feedback or fixing red CI) → `wb git commit` + `wb git
  push --wait`.
- **Landing an approved PR or batch** → `wb pr land` or `wb worktree land`
  (never raw `git push` to `main` or `gh pr merge`).
- **Read-only inspection** (`status`, `diff`, `log`, `show`) → raw `git`.

## `wb git commit`

```sh
wb git commit [path] -m "<message>" [--all] [--amend] [--no-verify] [--allow-canonical] [--reason "<why>"] [--quiet] [--non-interactive] [--format json]
```

- **Canonical-clone & default-branch guard:** refuses committing in a canonical
  clone or directly on `main`/`master`/default branch unless `--allow-canonical`
  is supplied together with a recorded `--reason`.
- **Identity & provenance:** applies org/repo `user.name` and `user.email` from
  `~/.config/wb/wb.yaml` (`git:` section) via per-invocation environment
  variables without mutating `.git/config`, and attaches non-duplicate
  `Wb-Effort`, `Wb-Session`, and `Wb-Umbrella` trailers when enabled.
- **CPU-admitted hooks & `--no-verify` policy:** runs `pre-commit` hooks
  through WB's CPU admission queue and records timing + pass/fail receipts.
  `--no-verify` is refused by default (`git.allow_no_verify: false`); when
  explicitly enabled by policy, it still requires `--reason` and is audited.

## `wb git push`

```sh
wb git push [path] [--wait] [--force-with-lease] [--reason "<why>"] [--skip-preflight] [--remote origin] [--quiet] [--non-interactive] [--format json]
```

- **Safety defaults:**
  - Refuses pushing directly to protected/default branches (`main`/`master`).
  - Never allows bare `--force`; requires `--force-with-lease` (and requires
    `--reason` on shared or `wb/integration/...` / `stream/...` branches).
  - Automatically sets upstream (`-u`) on the first push of a worktree branch.
  - Refuses pushing from a worktree carrying a live local link (`wb deps
    propagate local ... --undo`).
- **Lane & merge-receipt consistency:**
  - Checks landing-lane ownership and active merge-lane claims so concurrent
    agents cannot clobber the same remote branch.
  - On `wb/integration/...` branches backed by a `WorktreeMergeReceipt`, checks
    remote CAS consistency before pushing and atomically updates
    `published_candidate_sha` and `candidate.sha` after pushing, so subsequent
    `wb worktree merge resume` and `wb pr land` calls never fail with a
    compare-and-swap conflict.
- **Fast-fail CI-parity preflight & CPU-admitted pre-push hooks:**
  - In Go repositories (`go.mod`), catches disallowed local `replace`
    directives and `go.sum` readonly drift (`go mod download all`) locally
    before burning a CI run. Use `--skip-preflight` only when justified (it is
    recorded in the receipt).
  - Runs `pre-push` hooks through WB's CPU admission queue.
- **Seamless CI handoff (`--wait`):**
  - Chains directly into exact-head CI waiting (`wb ci wait --head <sha>`) with
    open-PR corroboration so agents never drop down to `gh run watch`.
  - Exits `1` (`findings`) with exact `wb ci wait` resume arguments when checks
    remain pending or fail.

## Telemetry & Cockpit stats

Every `wb git commit` and `wb git push` records privacy-safe receipts (no
prompts, commit message bodies, diffs, or secrets) in both:

- The worktree's `runlog` (`wb run --history`, classified as `wb/git-commit`
  and `wb/git-push`).
- `<projects-root>/.wb/telemetry/git-events.jsonl`, linking
  `session -> effort -> commit SHA -> push -> CI -> PR -> merge` and exposed to
  Cockpit via `GET /api/v1/cockpit/git-workflow-stats?days=7|30|90` (rework
  rate, first-push CI pass rate by repo/harness/model, lead times, and local
  preflight/hook catch rates).

## Configuration (`~/.config/wb/wb.yaml` and `.wb/git.yaml`)

```yaml
git:
  author:
    name: "Default Author"
    email: "dev@example.com"
  allow_no_verify: false
  trailers: true
  preflight:
    go_mod_sum_check: true
    disallow_local_replace: true
  organizations:
    sneat-dev:
      author:
        name: "Sneat Bot"
        email: "bot@sneat.dev"
```
