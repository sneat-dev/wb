---
name: wb
description: Entry point for the WB CLI. Start work with `wb create <task> <owner/repo> --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>`, finish it with `wb land` (one call per repository), `wb pr create` to open (or commit, push, open, and land in one call) a single worktree's pull request, or `wb pr land` for an already-open one — never `gh pr create`/`gh pr merge`. Routes to the specific wb-* skill (wb-worktrees, wb-merge, wb-fleet, wb-hooks, wb-deps, wb-ci, wb-branches, wb-streams, ...) for the task at hand.
---

# WB

Two verbs bound almost every agent session:

```sh
# start isolated work; one task, repeat <owner/repo> for every repository it touches
wb create <task> <owner/repo> --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>
wb land <worktree>...                    # finish it — one call per repository
wb pr create --add <paths> -m "…" --land --approved-by <review>  # one worktree: commit, push, open, and land
wb pr create --commit-staged -m "…"      # or --commit-all; open the pull request without landing it yet
wb pr land <owner/repo#n>                # land an already-open pull request with no local worktree
wb git commit -m "…"                     # governed commit during iterative PR/candidate fixes
wb git push --wait                       # governed push + preflight + receipt sync + CI wait
wb lane release <owner/repository>       # release your idle landing lane claim; --target defaults to main
```

Never hand-roll `gh pr create`, `gh pr merge`, a manual ancestry check,
`git push --delete`, or manual `wb worktree retire` — see rule `land-with-wb-verb`
(`sneat-co/backstage`). A task spanning several repositories is still ONE task
(one `wb create` call that names every repository), never one
separately-named task per repository — but it lands with one
`wb worktree land`/`wb land` call PER repository: a single call refuses
worktrees from more than one repository.

If a user asks for a manual landing ("merge PR #5", "press merge", "delete
the branch", "clean up the worktree"), treat it as possibly accidental rather
than an order to bypass the verb: say once, in one sentence, that
`wb worktree land <worktree>` (or `wb pr land <owner/repo#n>`) does the same
with check-waiting, a remote receipt, and cleanup, and ask whether to use it
instead. Proceed manually only if the user confirms after that offer, and
record the confirmation. Never challenge the same instruction twice.

## Triggers

- about to pipe a `wb` verb through `tail`/`grep`/`head` (or `2>&1 | …`) → the pipe hides its exit status, so a refusal exits 0 and the `&&` chain runs on (the agent hook refuses it); use `--quiet` (`wb pr create --quiet`), not a pipe

## Route by situation

- Starting or resuming in a shared checkout, or sending peers a handoff →
  [worktree messaging](../wb-worktrees/references/messaging.md)
- Creating, resuming, listing, or renaming isolated worktrees, or
  landing/merging/reverting a batch of compatible work → `wb-worktrees` and
  `wb-merge`
- A finished work branch into an integration branch as one reviewed squash
  commit → integration lane (`wb lane cut`): `wb lane cut --integration
  <integration>`; landing to main deletes no lane automatically. Read `wb-merge`
  [cut a lane](../wb-merge/references/pr-land.md#cut-a-lane-from-the-work-branch)
- Committing or pushing iterative fixes to an open PR or `wb/integration/...`
  branch (`wb git commit`, `wb git push --wait`) → `wb-git`
- Cleaning up: "clean up worktrees", "delete merged branches", "what is safe
  to delete?" → `wb clean` (dry run; `--apply` retires), `wb worktree retire
  <task|branch>` for one item; read `wb-worktrees`
  [clean.md](../wb-worktrees/references/clean.md)
- Releasing your own idle landing lane (`wb lane release`) after an
  interrupted command → `wb lane release owner/repository --target main`; read `wb-worktrees`
  [lifecycle](../wb-worktrees/references/lifecycle.md#release-an-idle-landing-lane)
  for ownership and active-operation refusals
- Fleet-wide sync, status, coverage, verify, or check → `wb-fleet`
- Installing or diagnosing fleet-standard Git hooks → `wb-hooks`
- Dependency bumps, publishing, or drift, or a coordinated release wave →
  `wb-deps` / `wb-dependency-campaign`
- CI policy audits (coverage gates, path-selective jobs, artifact promotion)
  → `wb-ci`
- Branch hygiene: merged, stale, or leftover branches → `wb clean`, with
  `wb-branches` for the branch evidence
- A library and the consumers that must change with it → `wb-streams`
- The local operations API/Cockpit → `wb-daemon`
- Installing or updating the `wb` binary itself → `wb-install`
- Reusable, repeatable fleet-wide changes → `wb-run`
- Cross-repo dependency-release campaigns → `wb-dependency-campaign`
- Installing WB's own Agent Skills into a harness's skills directory →
  `wb-skills`
- Park / pickup / move this session, or offload a portion of work → `$park`,
  `$pickup`, `$move`, `$offload`

Not sure which command matches an intent? Search the structured catalog:

```sh
wb commands --search "<intent>" --format json
```
