---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Self-Update

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/self-update?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/self-update?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/self-update?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/self-update?op=request-change) |
**Status:** Implementing
**Source Ideas:** —

## Summary

`wb self-update` (alias `wb update`) brings a running `wb` binary to the latest
release. The behavior is not specified here: wb binds the shared
[strongo/cli-helpers](https://specscore.studio/app/github.com/strongo/cli-helpers/spec/features/self-update?op=explore)
library, whose Feature owns detection, release resolution, checksum
verification, atomic replacement, and every failure rule. This Feature specifies
only what is wb's own — the command surface, wb's configuration of the library,
and where wb's contract deviates.

## Synopsis

```
wb self-update                          # detect, then self-replace (manual) or upgrade through Homebrew
wb self-update --check                  # report availability only; never modifies
wb self-update --check --format json    # machine-readable verdict
wb self-update --yes                    # skip the confirmation prompt
wb self-update --version v0.24.0        # install an exact release (manual installs)
wb self-update --version 0.23.2 --allow-downgrade   # roll back
wb update                               # alias for `self-update`
```

## Problem

wb ships through a Homebrew cask (`brew install --cask sneat-dev/tap/wb`) and
direct GitHub release archives, plus `go install` for anyone building from
source. Users on any of them have no first-class way to reach the current
release, and agents driving wb cannot tell they are on a stale binary.

The safety rules that make self-update non-trivial are the same for every CLI,
which is why they live in the shared library rather than here. What is genuinely
wb's own is small and worth stating precisely: wb documents a three-code exit
contract that an agent branches on, wb ships a cask rather than a formula, wb
publishes no Windows build, and wb's version placeholder is `unknown` rather
than the `dev` other CLIs use.

## Behavior

### Command surface

#### REQ: command-and-alias

wb MUST expose the command as `wb self-update`, and MUST accept `wb update` as
an alias resolving to identical behavior. The canonical name is `self-update`
because in a CLI whose verbs act on other repositories (`wb sync`, `wb deps`,
`wb migrate`), a bare `update` does not say *what* is updated.

#### REQ: library-provided-behavior

The command MUST obtain its behavior from `github.com/strongo/cli-helpers/selfupdate` rather
than reimplementing it. Install-method detection, stable-release resolution,
version comparison, pinned targets and the downgrade guard, asset download,
sha256 verification before extraction, atomic replacement, the post-swap version
check, and the guarantee that every failure leaves a working binary are
inherited from that library's Feature and MUST NOT be restated or reinterpreted
here. A behavior change belongs upstream, in the library, not in a wb-local
fork.

#### REQ: flag-surface

The command MUST expose `--check`, `--yes` (short `-y`), `--version <tag>`, and
`--allow-downgrade`, bound to the library's corresponding options. `--version`
here is `self-update`-local and MUST NOT collide with the root `wb --version`
that prints build identity.

#### REQ: check-json-format

`--check` MUST accept `--format json` and emit a single JSON document carrying
at least the current version, the latest release, and a `verdict` of
`up_to_date`, `update_available`, or `undetermined`. Because wb's exit codes
cannot distinguish "an update is available" from "the release lookup failed"
(see [REQ: exit-code-mapping](#req-exit-code-mapping)), this document is the
channel that MUST make them distinguishable. Human-readable output stays the
default, matching `wb status` and `wb check`.

#### REQ: readable-version-summary

Normal self-update and dry-run output MUST identify the running WB version and
latest published WB release for both direct and Homebrew installations. Release
lookup failure MUST display the latest version as unavailable, not imply that
WB is current or prevent Homebrew from performing its own upgrade. A pinned
release MUST be labelled as a target, not misrepresented as the latest release.

The shared library owns the ASCII layout and terminal-aware colors. Redirected
output and `NO_COLOR` MUST remain readable without color, and JSON stdout MUST
remain a single unstyled document. The summary precedes confirmation and any
installer execution; Homebrew command completion alone MUST NOT claim that the
latest published WB version was installed.

### wb's configuration of the library

#### REQ: wb-release-identity

wb MUST configure the library with its own release identity: the GitHub
repository `sneat-dev/wb`; the binary name `wb`; release assets named
`wb_<version>_<os>_<arch>.tar.gz` with checksums at
`wb_<version>_checksums.txt`, as this project's GoReleaser publishes them; and
the supported platforms `darwin` and `linux` on `amd64` and `arm64`. A host
outside that set MUST be refused by the library's unsupported-platform rule
rather than attempting a swap wb publishes no asset for.

This identity is a single source, not restated by hand: wb's `selfupdate.Config`
is built from `cliinstall.ByID("wb").Config(version)`, the same compiled-in
`github.com/strongo/cli-helpers/cliinstall` catalog entry that
[Install](../install/README.md#req-wb-host-identity) and every other fleet
CLI's `install wb` resolve, per that library's own
`cli-install#req:catalog-identity-single-source`. A future change to wb's
GoReleaser archive or checksum naming updates that catalog entry first, not
this Feature or wb's own source.

#### REQ: wb-homebrew-cask

wb MUST configure Homebrew as its managing package manager, with the display
command `brew update && brew upgrade --yes --cask -- wb` and two ordered structured
steps: `brew update`, then `brew upgrade --cask wb`. wb ships as a cask, not a
formula, so the upgrade step MUST carry `--cask`. Refreshing Homebrew metadata
prevents a stale custom tap from reporting the old cask as current. After
confirmation the shared updater MUST run both steps without a shell, then probe
the stable `wb` launcher using `version --json` and require the exact known
GitHub release. Homebrew remains the only writer of its cask binary. A failed
refresh MUST stop before upgrade, and a successful manager process that leaves
an older WB binary MUST produce a warning and MUST NOT print a verified-version
claim or run skills sync. `--dry-run` MUST not run the manager and a managed
version pin MUST be refused. Scoop and WinGet MUST NOT be configured while wb
publishes no Windows build.

#### REQ: wb-version-identity

wb MUST supply the version `wb version` reports — the link-time `-ldflags` stamp
of a release build, otherwise the module version and VCS metadata the Go
toolchain embeds — and MUST declare as undetermined every string that version
can take when it identifies no release: `unknown`, wb's own final fallback, and
`(devel)`, what the Go toolchain stamps for a binary built from a source tree
rather than resolved from a module version. An undeclared placeholder is
compared as if it were a real version, which reports an update available *from*
a version that does not exist. A Go pseudo-version such as `v0.23.3-0.20260809071100-889b6d621f76`
is a known version that sorts below its release, not an undetermined one. The
post-swap version probe MUST use `version --json`, wb's machine-readable
spelling.

#### REQ: authenticated-release-lookup

wb MUST supply the library's `HTTPClient` so that requests to
`https://api.github.com` carry a bearer token from the first available source:
`GH_TOKEN`, then `GITHUB_TOKEN`, then `gh auth token --hostname github.com`.
With no token the request goes out unauthenticated. The token MUST be resolved
on the first API request, never when the command tree is built; MUST NOT be
sent to any other host or over plain HTTP, including a redirect hop away from
`api.github.com` and the release-asset download from `github.com`; and MUST
NOT appear in any message. A redirect whose target is still exactly
`https://api.github.com` (GitHub uses these for renamed repositories) keeps the
token; it is never sent to any other host on any hop. A GitHub rate-limit
response MUST be reported as saying whether the request was authenticated and
naming the token's source, and, when it was not, how to authenticate
(sneat-dev/wb#1094). With `X-RateLimit-Remaining: 0` and a `Retry-After`
header, the earliest retry is the later of `Retry-After` and the reset, and the
message reports that one. A `Retry-After` in seconds is reported as given; one
too large for a duration (above about 292 years) is treated as unparseable and
falls back to the reset. For a secondary limit (`X-RateLimit-Remaining` not `0`)
or a `Retry-After` that is the later deadline, the message MUST NOT print the
primary `X-RateLimit-Reset` time: it gives the wait from `Retry-After` (seconds
or an HTTP date), otherwise says to wait at least one minute. No rate-limit
message ever advises a higher-limit token: it says only whether the request was
authenticated (and the token's source), the deadline, and, for an
unauthenticated request, how to authenticate. When wb has
no token it MUST NOT send an `Authorization` header with a blank credential
(for example `Bearer `) on an `api.github.com` request, and when it has one it
sets its own; a non-blank header someone else set is left alone. A rate-limit
response is a 403 or 429 with no requests
remaining (`X-RateLimit-Remaining: 0`), or marked as a secondary limit: with a
`Retry-After` header, or with a body (at most the first 4 KiB is read; the body
is restored for any response that is not a limit) containing "secondary rate
limit", case-insensitively. `wb self-update` and `wb upgrade wb` MUST both use
this authenticated config. With Go's `GODEBUG=http2debug=1` or `=2` debug switch the
standard library logs request headers including `Authorization`; that
operator-enabled debug mode is out of scope.

### Exit codes

#### REQ: exit-code-mapping

The command MUST report through wb's documented three exit codes and MUST NOT
introduce a fourth, mapping the library's outcomes and failure kinds onto them.
`0` means success: the swap completed, the Homebrew manager command completed, or the
binary is already current. `1` means the command ran and reported a finding or a
failure: an update is available under `--check`, or the run failed (ambiguous
install, network, checksum, permission, non-interactive without `--yes`, unknown
tag, refused downgrade). `2` stays reserved for a rejected invocation. This
deliberately differs from other consumers of the library, which reserve a
dedicated code for "update available"; callers needing that distinction in wb
use `--format json`.

#### REQ: permission-remedy-names-brew

When the library reports a permission failure, wb MUST print the executable's
path and a remedy naming both elevated permissions and wb's own installation
channel (`brew install --cask sneat-dev/tap/wb`), so the message is actionable
for a wb user specifically.

## Interaction with Other Features

| Feature | Interaction |
|---|---|
| [strongo/cli-helpers: Self-Update Library](https://specscore.studio/app/github.com/strongo/cli-helpers/spec/features/self-update?op=explore) | Owns the behavior contract this Feature binds. wb is a consumer; behavior changes belong there. |
| [Install](../install/README.md) | Sibling command built on the same fleet catalog entry (`cliinstall.ByID("wb")`); `wb install wb` reports wb as already installed with a `wb self-update` pointer rather than reinstalling — library behavior per cli-install#req:already-installed-no-op, not restated or independently tested here. `wb upgrade`, from the same Feature, is the fleet-wide counterpart: `wb upgrade wb` configures the EXACT SAME `selfupdate.Config` and after-update hook this command does (install#req:upgrade-host-config-and-hook), so `wb self-update` is `wb upgrade wb` by construction, not by convention. |
| [Fleet Status](../fleet-status/README.md) | Unrelated in mechanism. Self-update is the one wb command that deliberately writes to the wb install itself. |

## Acceptance Criteria

### AC: canonical-and-alias

**Requirements:** self-update#req:command-and-alias, self-update#req:flag-surface

**Given** an installed wb binary
**When** the user runs `wb self-update --check` and, separately, `wb update --check`
**Then** both invocations execute the same command and produce identical output and exit code, and `wb self-update --version <tag>` is taken as the pinned release rather than as a request for wb's build identity.

### AC: behavior-comes-from-the-library

**Requirements:** self-update#req:library-provided-behavior, self-update#req:wb-release-identity, self-update#req:wb-version-identity, self-update#req:authenticated-release-lookup

**Given** the wb source tree
**When** the self-update command is built
**Then** detection, release resolution, verification, and replacement come from `github.com/strongo/cli-helpers/selfupdate`, wb supplies only its release identity, version, undetermined placeholder and the authenticated HTTP client, and no copy of that logic exists in wb's own tree.

### AC: release-lookup-authenticated-when-a-token-exists

**Requirements:** self-update#req:authenticated-release-lookup

**Given** `GH_TOKEN`, `GITHUB_TOKEN` or a signed-in `gh`, and separately none of them
**When** the user runs `wb self-update --check` and GitHub answers with a rate limit
**Then** the release lookup to api.github.com carries the token when one exists and no other host ever receives it, and the error says whether the lookup was authenticated and how to authenticate, without printing the token.

### AC: homebrew-updates-through-manager-never-overwritten

**Requirements:** self-update#req:wb-homebrew-cask

**Given** a wb binary whose resolved path is inside a Homebrew Caskroom or Cellar
**When** the user runs `wb self-update`, including with `--yes` and with `--version <tag>`
**Then** it asks for confirmation (unless `--yes`), runs `brew update` and then
`brew upgrade --cask wb` with structured argv, exits `0` after successful
manager commands, and performs no download, no direct write, and no replacement.
A failed refresh prevents the upgrade; a managed version pin is refused; and
`--dry-run` reports both steps without running them. After the upgrade, the
shared provider resolves the stable `wb` launcher, proves `version --json`
contains the exact known release, and only then lets WB claim that version and
sync its embedded skills. A stale installed version produces warnings without a
false verification claim.

### AC: homebrew-version-summary-is-readable-and-machine-safe

**Requirements:** self-update#req:readable-version-summary, self-update#req:check-json-format, self-update#req:wb-homebrew-cask

**Given** a Homebrew installation with a known current version and a newer
published WB release
**When** the user runs `wb self-update --dry-run` in text and JSON modes
**Then** the command resolves release availability once, reports the current and
latest versions and `brew update && brew upgrade --yes --cask -- wb`, and does not run Homebrew. Text
uses labelled ASCII rows with terminal-aware color; redirected output has no
ANSI escapes. JSON stdout contains one document with the version and manager
fields, while any human-readable preview goes to stderr.

### AC: wb-exit-codes-and-json-verdict

**Requirements:** self-update#req:check-json-format, self-update#req:exit-code-mapping, self-update#req:permission-remedy-names-brew

**Given** a newer published release, and separately a release lookup that fails
**When** the user runs `wb self-update --check` with and without `--format json`
**Then** an available update exits `1` and reports `update_available` in JSON, a failed lookup also exits `1` but is distinguishable in JSON, an up-to-date binary exits `0`, no fourth exit code is ever returned, and a permission failure names the executable path and wb's cask install command.

## Open Questions

- Should `wb self-update --check` run implicitly — once a day, cached — during an
  unrelated wb command, so a stale fleet binary is noticed without anyone asking?
  That trades wb's "no surprise network access" property for discoverability, and
  is deliberately out of scope here. The shared library carries the same question
  for all consumers.

---
*This document follows the https://specscore.org/feature-specification*
