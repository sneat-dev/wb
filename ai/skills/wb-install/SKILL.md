---
name: wb-install
description: Install, update, and verify the WB CLI and its build provenance, and install or upgrade sibling fleet CLIs (specscore, codegrapher, cover100) relevant to wb via `wb install`/`wb upgrade`. Use when wb is missing, a required command or flag is unavailable, a task requires the exact build produced by a merged GitHub revision, or the task is to install or upgrade wb itself (`wb self-update`) or a related fleet CLI.
---

# WB install

Avoid downloads when the installed binary already supports the task:

```sh
command -v wb
wb version --json
wb <required-command> --help
```

Install only when a required surface or provenance is missing.

For normal use, install the latest release:

```sh
go install github.com/sneat-dev/wb/cmd/wb@latest
```

For a just-merged feature, first confirm the revision is on `main`, then pin
the immutable merged SHA:

```sh
go install github.com/sneat-dev/wb/cmd/wb@<merged-sha>
```

Do not install a PR head and describe it as merged. Do not use `@main` when
an exact SHA is known. After installation, verify both behavior and source:

```sh
wb version --json
go version -m "$(command -v wb)"
wb <required-command> --help
```

Reuse the verified binary for the rest of the task. Reinstall only if the
required revision changes.

## Discover commands without guessing

Start with the intent-ranked catalog when the exact command path is unknown.
This works without loading an Agent Skill and avoids recursively opening every
help page:

```sh
wb commands --search "finish work" --format json
wb commands --search=finish --format json
wb commands --format json
wb commands --format json --full
```

Open the returned exact path with `--help` before executing a mutating command.
The catalog marks runnable commands even when they also own subcommands.

Every entry carries `docs_url`, the command's page under
`https://sneat.dev/workbench/commands/<word>/…/`, plus `related` commands and
the `workflows` it is a step of. Every public command's `--help` ends with the
same information as sections: `WORKFLOWS` (each workflow's steps with the
current command in brackets, then its page), `SEE ALSO` (related commands with
their summaries) and `DOCS` (the page URL). `--full` exports the complete,
versioned command reference the documentation site is generated from: usage,
long description, accepted flags with types and defaults, examples,
subcommands, related commands, workflows, feature specs and each command's
hand-written page per language.

When you add or rename a command, ship its page in the same change:
`docs/commands/<word>/…/index.en.md` with front matter `command: wb …` and the
H2 sections `What it is for`, `When to use it`, `Example` and `Pitfalls`, each
followed by its `<!-- section: <id> -->` anchor. Translations
(`index.<lang>.md`) are optional and record the English `source_digest` they
were made from; a stale translation is reported, never blocking. Declare
related commands and workflows in `cmd/wb/related.go`, never per command;
workflow ids and titles are mirrored by the website's page map, so change both
together. The pending list `internal/quality/testdata/command_docs.pending`
may only shrink: never add a path to it. Every `wb …` example in a page is
checked against the real command tree, so use real commands and flags, or a
`<placeholder>`, and generic names (`build-host`, `dev`) rather than real
machines or people. After changing a feature's status, regenerate
`spec/features/manifest.json` with
`go test ./cmd/wb -run '^TestFeatureSpecManifestIsFresh$' -update-feature-manifest`.

## Updating an already-installed wb

When a `go install` binary is already present and just needs the latest
published release rather than a pinned SHA, prefer `wb self-update` (alias
`wb update`) over reinstalling by hand:

```sh
wb self-update --check          # report availability only; never modifies
wb self-update                  # confirm, then update; --yes to skip the prompt
wb self-update --version 0.24.0 # install an exact release instead of the latest
```

`wb self-update` first detects how the running binary was installed. A
Homebrew-managed install (`brew install --cask sneat-dev/tap/wb`) runs the
equivalent managed command `brew upgrade --cask wb` after confirmation; the
cask remains its install authority and wb never overwrites its binary. A manual install (release archive or `go install`) is downloaded,
sha256-verified against the release checksums, and swapped in atomically. If
the install method is ambiguous, it refuses rather than guessing — fall back
to the `go install` recipe above in that case. `--check --format json` gives
a machine-readable verdict (`up_to_date`, `update_available`, or
`undetermined`) for scripts that need to branch on it without parsing text.

## Installing sibling fleet CLIs

`wb install` is a different command from everything above: it installs
*other* fleet CLIs relevant to wb (currently `specscore`, `codegrapher`, and
`cover100`), consistently with how wb itself was installed, rather than
updating wb's own binary.

```sh
wb install                        # list fleet CLIs relevant to wb, with live status
wb install --all                  # list every catalog CLI, not just wb's relevant set
wb install specscore              # show details/relevance/plan for specscore, confirm once, install it
wb install specscore --dry-run    # report the plan without installing anything
wb install specscore --yes        # skip the confirmation prompt
wb install nosuchcli               # refused before any confirmation, network request, or write
wb install --format json          # machine-readable listing/result
```

Detection, release resolution, checksum verification and placement are the
same shared machinery `wb self-update` uses
(`github.com/strongo/cli-helpers`), applied to a fleet-wide catalog instead
of wb's own release. An unrecognized name, an invalid `--format`, or `--all`
combined with names are all refused up front — before any confirmation,
network request, or write — with the list of valid catalog ids where
relevant, and exit `2` (usage: the invocation itself was rejected); every
other failure is reported as a wb `findings` exit (1), never a fourth code.
Every message carries an exact `install: ` prefix.

## Upgrading installed fleet CLIs

`wb upgrade` is the fleet-wide counterpart to `wb self-update`: it brings
every *installed* catalog CLI — named ones, or all of them with `--all` —
to its latest release, including wb itself. `wb self-update` and
`wb upgrade wb` reach the identical outcome, because upgrade configures wb
as a target from the SAME release identity and after-update hook self-update
does.

```sh
wb upgrade                          # read-only report over every installed catalog CLI, plus wb; never modifies
wb upgrade --check                  # same report, but exits findings when an upgrade is available
wb upgrade --all                    # upgrade every installed catalog CLI, plus wb, after one confirmation
wb upgrade specscore                # upgrade just specscore, confirm once
wb upgrade specscore --dry-run      # report the plan without upgrading anything
wb upgrade specscore --yes          # skip the confirmation prompt
wb upgrade wb                       # exactly `wb self-update`: same Config, same after-update hook
wb upgrade nosuchcli                # refused before any confirmation, network request, or write
wb upgrade --all --format json      # machine-readable report/result
```

There is no `update` alias on `upgrade` (only `self-update` keeps one); wb
is always upgraded last in a batch, after every other named target, because
its after-update hook restarts the daemon and re-syncs skills. An unknown
target, an invalid `--format`, or `--all` combined with names exit `2`,
exactly like `install`'s own usage refusals; every other failure exits `1`,
including "an upgrade is available" under an explicit `--check` (the bare,
no-argument report never checks for that and exits `0` unless a lookup
itself failed). Every message carries an exact `upgrade: ` prefix, and a
permission failure names upgrade's own Homebrew cask-upgrade command, not
install's cask-install command.

## Gotchas

- **A new release can 404 for a while after it is tagged.** The WB Homebrew cask
  in the tap is bumped before the release is promoted from draft, so on a
  Homebrew install `wb self-update` or `brew upgrade --cask wb` in that window fails with a 404 on
  the darwin asset ([sneat-dev/wb#512](https://github.com/sneat-dev/wb/issues/512)).
  While the promotion job is still running, wait until
  `gh release view <tag> -R sneat-dev/wb --json isDraft` reports `false`, then
  update and confirm with `wb version`. If the draft disappears instead,
  read the release workflow's promotion and rollback output before retrying, and
  stay on the current version meanwhile.
