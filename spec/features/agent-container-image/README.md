---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Agent Container Image

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-container-image?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-container-image?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-container-image?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-container-image?op=request-change) |
**Status:** Draft
**Source Ideas:** —
**Depends On:** [Agent Execution](../agent-execution/README.md) (the `dsh` harness adapter and the run record), [Mandatory Linux-container execution policy](../../plans/linux-container-execution-policy/README.md) (the `agents.execution` policy and the container runtime this image runs in)
**Implemented by:** sneat-dev/wb#1122

## Summary

When `agents.execution.mode: linux-container` is set, every admitted `dsh` run
executes inside a capped Linux container started from an immutable, keyless
image. Today that image exists only as one hand-built arm64 image on the
founder's Mac. Nobody can rebuild it, and it cannot run on an x86_64 host such
as cup1ai.

This feature specifies the image:

- **the contract** an image must meet;
- **a recipe** in this repository, built from pinned inputs for linux/arm64 and
  linux/amd64;
- **one build command**, `wb agent image build`, that each host runs for itself.
  It prints the image ID that goes into that host's `agents.execution.image`;
- **one verify command**, `wb agent image verify`, that checks an image against
  the contract, refuses one that holds a credential, and reports a stale image;
- **the documentation and website pages** that explain the approach.

No image is published and no registry is involved. Each host builds its own
image, and each host's own `wb.yaml` names that host's own image ID.

## Problem

A native `codex` or `opencode` lane is a host process. It runs as the operator's
user and inherits everything that user can reach.

On cup1ai, for example, the `ai` user is in the `docker` and `sudo` groups. It
also holds the fleet's provider keys in `~/.config/secrets` (`deepseek.env`,
`gemini.env`, `jev.env`). A native lane started there can:

- read every one of those keys;
- read the `gh` and `ssh` credentials in that home;
- start a privileged container through the Docker socket, which is equivalent
  to root on the host;
- write anywhere the `ai` user can write.

A prompt-injected task, or a model that misreads its brief, has all of that
within reach. Until a contained path exists on cup1ai, no unattended native
lane may run there (sneat-dev/wb#1122).

The container runtime that closes this gap is implemented on WB's candidate
branch (see the [plan](../../plans/linux-container-execution-policy/README.md)).
It still needs an image, and the only image in existence is the hand-built one
described in [What the existing image contains](#what-the-existing-image-contains).
The plan left open which host prepares the image and how its immutable ID
reaches each host. This feature answers that question.

## Behavior

### Why a contained lane is safer

A `dsh` lane under `agents.execution` gets four guarantees that a native lane
does not have. Each one exists in the runtime today; this image is what lets a
host use them.

| | Native `codex`/`opencode` lane | Contained `dsh` lane |
|---|---|---|
| Credentials | Every variable and file the host user can read | Exactly one provider credential, passed into the container by variable *name* |
| Host home, `~/.config/secrets`, `gh`/`ssh` credentials, Docker socket | Reachable | Not mounted |
| Where it can write on the host | Anywhere the user can write | Only the worktree. The Git common directory and the scoped input directory are read-only |
| Resource limits | None beyond the operating system's | Memory, swap, CPUs and PIDs are kernel cgroup limits, and WB reads them back and checks them before the worker starts |

The container is **not** network-isolated, because the harness must reach its
model provider. The one credential it holds can therefore still be misused or
sent elsewhere. What containment protects is everything else: the other keys,
the host's identity, the Docker socket and every path outside the worktree.

#### REQ: why-is-documented
The [documentation page](#docs-and-website) and the website page MUST state the
four guarantees in the table above, the cup1ai example, and the network caveat,
in plain language.

### What the existing image contains

The founder's Mac holds image
`sha256:84aa8f9b78bbebd9a16c9e9ec7ac59aeff2dbdd96e3f414c7867290a338fc3cf`
(linux/arm64, 4.81 GB, created 2026-10-29). It is the image the Mac's
`~/.config/wb/wb.yaml` names today. The facts below come from
`docker image inspect` and `docker history` only; nothing was run inside it.

| Layer | Size | Source | What is known |
|---|---|---|---|
| Debian bookworm (arm64), snapshot `@1793059200` | 108 MB | `debuerreotype 0.17` | The base OS |
| `node` user, UID/GID 1000 | 53 kB | Dockerfile | Inherited from the Node.js image |
| Node.js 24.22.1, Yarn 1.22.22 | 151 MB + 7 MB | Dockerfile | Official `node:24.22.1-bookworm-slim`, still present locally as `node@sha256:be8204d4bd32…` |
| Entrypoint script | 4 kB | Dockerfile | `docker-entrypoint.sh`, overridden later |
| Committed layer, label `owner=wb-linux-containment-01a17a72-image` | 1.13 GB | `docker commit` | Unknown contents; the "keyless" base |
| Committed layer, label `owner=wb-public-browser-tools-01a17a72` | 2.06 GB | `docker commit` | Unknown contents; `PLAYWRIGHT_BROWSERS_PATH=/ms-playwright` suggests Playwright browsers |
| Committed layer, label `owner=wb-git-tools-image-r3-01a17a72` | 137 MB | `docker commit` | Unknown contents; the name suggests Git tooling |

Image configuration: `Entrypoint ["/bin/sh"]`, `User 0:0`, no `Volumes`, and
labels `io.wb.linux-execution.contract=1` plus the last `owner` label above. The
`Cmd` is WB's PID1 watchdog script with a baked-in lifetime. That lifetime
changed per commit (`300s`, `900s`, `720s`), so it is a leftover of `docker
commit`, not part of the contract. WB overrides the entrypoint, user and command
on every run.

**Not determined.** The three committed layers (3.3 GB, over two thirds of the
image) were produced by `docker commit`, so their history records only the
container's command. Inspect and history cannot show:

- the `dsh` version and the profile contents at `/opt/wb-dsh-profile`;
- the package set under `/opt/agent/node_modules`;
- whether Git, pnpm, Go or other toolchains are present, and at which versions;
- which Playwright browsers are present;
- whether any credential file was captured, or captured and later deleted.

The Mac's *host* profile at `~/.dsh/profiles/headless` composes the bundles
`@deepseek-ai/dsh-base` and `@deepseek-ai/dsh-headless`. Its tree holds 276
top-level packages, with `@deepseek-ai/dsh` at 0.1.1-rc.2. That is the most
likely source of the image's tree, but it is a host fact, not an image fact. The
same directory family also holds `~/.dsh/.credentials.yaml` and private `0600`
patch files, so the recipe must never build from it.

The existing image cannot be reproduced and cannot be checked for credentials.
Under this feature it is retired: an image without WB's recipe label is refused
(REQ: admission-checks-recipe), so the Mac rebuilds from the recipe like every
other host.

#### REQ: existing-image-retired
Once the recipe check ships, `sha256:84aa8f9b…` MUST NOT be admitted. The Mac's
`agents.execution.image` is replaced by the ID of an image built from the
recipe, as part of sneat-dev/wb#1122's proof.

### The image contract

The contract comes from what WB's container runtime actually does
(`internal/agents/container_runtime.go`, `container_transport.go`,
`container_verify.go`, `container_workspace.go`), not from the existing image's
configuration. On every run WB forces `--entrypoint /bin/sh`, `--user 0:0` for
PID1, `--init`, `--cap-drop ALL`, `--security-opt no-new-privileges` and
`--pull=never`, and supplies its own watchdog script and lifetime. It runs every
worker command as the **caller's** numeric UID:GID, with a fixed environment.
The image must work under exactly those conditions.

Each requirement says whether WB enforces it today or whether #1122 adds the
check.

#### REQ: contract-linux-platform
The image MUST be a Linux image for the host's own architecture: linux/arm64 or
linux/amd64. *Today:* WB refuses a non-Linux image. *#1122 adds:* refusing an
architecture that differs from the Docker Engine's own architecture.

#### REQ: contract-immutable-id
`agents.execution.image` MUST be a full `sha256:<64 hex>` ID, or a
`name@sha256:<64 hex>` reference. A mutable tag is refused. *Today:* enforced.
The ID is whatever `docker image inspect --format '{{.Id}}'` reports on **that
host's** Docker Engine, because that is the value WB compares. With the
containerd image store (the Mac, Docker Engine 29.8.2) it is the manifest
digest. With the classic `overlay2` store (cup1ai, Docker Engine 26.1.5) it is
normally the config digest. An ID is therefore only meaningful on the host that
built it.

#### REQ: contract-pid1-watchdog
`/bin/sh`, `cat`, and a `timeout` that supports `-k`, MUST be executable by root.
WB's PID1 is the root shell script `trap "exit 143" TERM INT; exec 3<&0;
(timeout -k 2s "$1" cat <&3 >/dev/null; kill -TERM $$) & exec 3<&-; wait`. It
ends the container when the owner's stdin pipe closes or the lifetime elapses.
Docker's `--init` reaps orphans. The image MUST NOT bake a lifetime that WB
depends on; WB always supplies the lifetime. *Today:* used; a missing tool
fails at container start. *#1122 adds:* a probe in `wb agent image verify`.

#### REQ: contract-worker-identity
Every path the worker needs MUST be usable by an arbitrary positive numeric
UID:GID that has no `/etc/passwd` entry. The Mac's worker runs as 501:20 and
cup1ai's as 1000:1000. `/tmp` MUST be mode `1777`, because WB creates the
worker's home, `DSH_HOME`, temporary, configuration and cache directories under
`/tmp` at run time. The image MUST NOT need any other writable path, and it MUST
NOT give UID 1000 or any other UID privileges inside the image beyond what any
UID gets. *Today:* the worker runs with the caller's UID:GID. *#1122 adds:* a
verify probe that runs as a UID with no passwd entry.

#### REQ: contract-paths
- `/opt/wb-dsh-profile` MUST hold the composed **headless** `dsh` profile
  *contents*: `package.json` naming the profile bundles, `pnpm-workspace.yaml`
  and a keyless `cordis.yml`. Its `node_modules` MUST be a symlink to
  `/opt/agent/node_modules`. WB copies this directory into
  `$DSH_HOME/profiles/headless` for each run.
- `/opt/agent/node_modules` MUST hold the profile's complete tool tree,
  installed for the image's own Linux architecture. It is never copied from a
  macOS host.
- Both trees MUST be owned by root, readable and traversable by any UID, and
  not writable by the worker.

*Today:* WB's prepare step fails closed when either directory is missing.
*#1122 adds:* the ownership and mode checks.

#### REQ: contract-path
The worker `PATH` is fixed by WB:
`/tmp/wb-bin:/opt/agent:/opt/agent/node_modules/.bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`.
On that `PATH`, `dsh` MUST resolve to the DeepSeek harness at the recipe's
pinned version, and `node` (Node.js at the pinned version), `git` and the GNU
coreutils MUST resolve as well. *Today:* WB checks only that `command -v dsh`
succeeds. *#1122 adds:* verify checks `dsh --version`, `node --version` and
`git --version` against the recipe's pins.

#### REQ: contract-no-volume
The image MUST declare no `VOLUME`. *Today:* WB refuses a container that has
anonymous volumes.

#### REQ: contract-no-credential
No layer, configuration field, label or history entry may contain a
credential. This includes files that a later layer deleted, because the earlier
layer still ships them. *#1122 adds:* the checks in REQ: credential-scan.

#### REQ: contract-labels
An image built from the recipe MUST carry these labels:

| Label | Value |
|---|---|
| `dev.wb.agents.image.contract` | The contract revision this feature defines: `1` |
| `dev.wb.agents.image.recipe` | The recipe digest (REQ: recipe-digest) |
| `dev.wb.agents.image.platform` | `linux/arm64` or `linux/amd64` |
| `org.opencontainers.image.source` | `https://github.com/sneat-dev/wb` |
| `org.opencontainers.image.revision` | The sneat-dev/wb commit the building binary was built from |

The old label `io.wb.linux-execution.contract` is not read by any WB code and
is not carried forward.

#### REQ: contract-pinned-versions
Every input MUST be pinned (REQ: recipe-pinned-inputs). The image MUST record
the resolved versions in `/opt/wb-image/manifest.json`: recipe digest,
platform, base image digest, Debian snapshot, and the versions of Node.js,
pnpm, `dsh`, Git and every other installed toolchain.

### The recipe

#### REQ: recipe-location
The recipe MUST live in `images/agent/` in this repository. It contains:

- a `Dockerfile`;
- the profile manifest (`profile/package.json`, `profile/pnpm-workspace.yaml`,
  `profile/cordis.yml`);
- a committed `profile/pnpm-lock.yaml`;
- an `embed.go` that embeds those files into the `wb` binary, following the
  precedent of `ai/embed.go`.

Because the recipe ships inside the binary, any host with an installed `wb`
can build. cup1ai runs an installed sneat-dev/wb 0.228.0 binary and has no
checkout, and that is enough.

#### REQ: recipe-pinned-inputs
Every input MUST be pinned:

- the base image by its multi-platform index digest
  (`node:<version>-bookworm-slim@sha256:…`), so both architectures resolve from
  one pin;
- Debian packages by exact version from `snapshot.debian.org` at a fixed
  timestamp;
- pnpm by exact version;
- the `dsh` tool tree by the committed lockfile, installed with
  `--frozen-lockfile`;
- every other toolchain the image carries, by exact version and checksum;
- `SOURCE_DATE_EPOCH` fixed by the recipe.

A change to any pin is a change to the recipe.

#### REQ: recipe-reproducible
**Reproducible** means: the same recipe built for the same platform yields the
same `/opt/wb-image/manifest.json` and the same file set under `/opt`, on any
host. It does **not** mean the same image ID. IDs differ between image stores,
between hosts and between builds, which is why each host records its own.

#### REQ: recipe-multi-arch
The recipe MUST build for linux/arm64 and linux/amd64 without architecture
branches beyond the base image's own selection and native package installs.
Each host builds only its **native** platform; emulated cross-builds are out of
scope.

#### REQ: recipe-keyless-inputs
The build context MUST be a fresh private temporary directory filled only from
the embedded recipe files. It is never the current directory, never the host's
home, never `~/.dsh` and never a host `node_modules`.

The recipe MUST NOT use `ARG`, `ENV`, `--build-arg`, `--secret` or `--ssh` to
carry a credential. A unit test MUST assert this against the embedded
`Dockerfile`.

The Docker client receives only the transport allowlist the runtime already
uses (`HOME`, `PATH` and the `DOCKER_*` names); no provider credential is in
its environment.

#### REQ: recipe-digest
The recipe digest MUST be the SHA-256 of the embedded recipe files in a
canonical order. The binary MUST expose it as a constant computed at build time,
and a test MUST fail when the files change without the constant changing.

#### REQ: no-registry
Nothing in this feature pushes, pulls or names an image registry for the
agent image. Only the base image is pulled, by digest, during the build. Each
host builds and keeps its own image.

### Build and verify commands

#### REQ: build-command
`wb agent image build [--format text|json]` builds the recipe for the Docker
Engine's native platform:

1. It refuses, with a finding, an engine whose platform is not linux/arm64 or
   linux/amd64, or an engine without BuildKit. Debian's `docker.io` needs the
   `docker-buildx` package; cup1ai has 0.13.1 installed.
2. It builds into the local engine only, with no `--push`.
3. It runs the full verification (REQ: verify-command) on the result.
4. Only if verification passes does it print the image ID.

Text output gives the image ID, the platform, the recipe digest and the exact
line to paste:

```
image: sha256:<64 hex>
```

JSON output is an object with `image_id`, `platform`, `recipe_digest`,
`contract`, `wb_revision`, `manifest` and `verification`.

If verification fails, the command prints the findings and no usable ID, and it
leaves the image untagged for inspection.

Exit codes follow this repository's contract:

- `0` — built and verified;
- `1` — findings: Docker unavailable, unsupported platform, build failure or
  verification failure;
- `2` — usage.

The help text MUST say how to verify an image later and how to set
`agents.execution.image`.

#### REQ: verify-command
`wb agent image verify [<image>] [--format text|json]` checks an image. With no
argument it checks the image the user's `agents.execution.image` names. It
reports one status:

- `current` — conforms to the contract and matches this binary's recipe;
- `stale` — conforms, but was built from a different recipe digest;
- `missing` — this host's engine does not have the image;
- `invalid` — any contract or credential finding.

Exit codes: `0` for `current`; `1` for `stale`, `missing` or `invalid`; `2` for
usage.

It checks the image configuration, labels, manifest file, the credential scan,
and in-container probes for REQ: contract-pid1-watchdog,
REQ: contract-worker-identity, REQ: contract-paths and REQ: contract-path.

The probes run in a throwaway container with `--network none`, `--cap-drop
ALL`, `--security-opt no-new-privileges`, `--pull=never`, no mounts, the fixed
worker environment and no credential. Probes that need a worker run as a
numeric UID:GID with no passwd entry. The container is removed afterwards.

#### REQ: credential-scan
The credential check MUST be a closed, mechanical list. Any hit makes the image
`invalid`.

1. **Configuration.** An `Env` entry whose name is one of the host's configured
   provider credential names, or that ends in `_KEY`, `_TOKEN`, `_SECRET` or
   `_PASSWORD`, with a non-empty value.
2. **Exact values.** Any layer file, `Env` value, label or history `CreatedBy`
   string that contains the value of a provider credential configured in this
   host's `wb.yaml`. The values are resolved in memory and compared there, and
   are never printed or written.
3. **Forbidden paths,** in **every layer tar** of `docker image save`, including
   entries a later layer whited out:
   - `.dsh/.credentials*`, `.git-credentials`, `.netrc`;
   - `.npmrc` containing `_authToken` or `_auth`;
   - `.ssh/id_*` private keys;
   - `.config/gh/hosts.yml`;
   - `.docker/config.json` with a non-empty `auths`;
   - anything under `.config/secrets/`;
   - any `*.env` file under a home or configuration directory.

A finding names the check, the layer digest and the path or field. It never
names the value.

#### REQ: command-surface
Both leaves MUST have a row in `ai/capabilities.json` whose flags exactly match
the implementation, a line in `docs/cli-flag-matrix.md`, and help text that
matches observed behaviour. Neither leaf accepts `--to`.

### How each host gets its ID

#### REQ: per-host-id
Each host MUST run `wb agent image build` itself and put the printed ID into its
own `~/.config/wb/wb.yaml` under `agents.execution.image`. An ID is never copied
between hosts. An arm64 Mac ID does not exist on an amd64 host and is refused
there as `missing`.

The fleet's hosts are: the Mac (linux/arm64), and cup1ai, ovh-vm1 and Hetzner
(linux/amd64).

#### REQ: admission-checks-recipe
Before it creates a container, contained admission MUST check:

- that the configured image exists on this host's engine with the exact ID
  (enforced today);
- that its `dev.wb.agents.image.contract` label equals the binary's contract
  revision;
- that its `dev.wb.agents.image.recipe` label equals the binary's recipe digest;
- that its platform label equals the engine's platform.

A failure is a preflight refusal. The message names the expected and found
values and the command `wb agent image build`. A missing label counts as a
mismatch, which is what retires the existing image. Admission does not repeat
the layer scan, because the build already ran it; it reads only the
configuration.

#### REQ: recipe-change-flow
When a sneat-dev/wb release changes the recipe, the new binary's recipe digest
changes. On every host that upgrades, contained runs are refused as stale until
the operator runs:

1. `wb agent image build`;
2. pastes the new ID into `agents.execution.image`;
3. `wb agent image verify` (status `current`).

A release that changes the recipe MUST say so in its release notes. The operator
tells that a host is stale from `wb agent image verify` (status `stale`, exit
`1`) or from the preflight refusal of a contained run.

### Host `dsh` collisions

#### REQ: image-dsh-only
`/usr/bin/dsh` on cup1ai is Debian's unrelated "Distributed Shell" (package
`dsh`), which runs commands on remote machines. On the Mac, `~/.local/bin/dsh`
is a refusal shim that exits `126`.

Contained preflight, the build command and the verify command MUST invoke only
the image's `dsh`, inside the container, on the fixed worker `PATH`. They MUST
NEVER resolve `dsh` on the host `PATH`. *Today:* contained preflight already
runs no host `dsh` probe.

A test MUST put a fake `dsh` first on the host `PATH` and show that it is never
executed.

#### REQ: native-dsh-identity
When no `agents.execution` policy is set and a profile uses `harness: dsh`
natively, preflight MUST establish the harness's identity before it passes a
task. A `dsh` whose `--dump-config` does not produce a `dsh` configuration MUST
be treated as `harness-missing`, naming the resolved path. The task MUST never be
passed to it, because a task passed to Debian's `dsh` would be read as a
command to run.

### Docs and website

#### REQ: docs-page
`docs/agent-container-image.md` MUST explain:

- why lanes run in a container (REQ: why-is-documented);
- the image contract;
- the recipe location and what is pinned;
- `wb agent image build` and `wb agent image verify`, with real output;
- setting `agents.execution`, per host, with the image ID from that host's own
  build;
- what happens when the recipe changes, and how to spot a stale image;
- troubleshooting:
  - Docker unavailable;
  - BuildKit missing (Debian `docker-buildx`);
  - `missing`, `stale` and `invalid` results;
  - a credential finding;
  - the host `dsh` collision;
  - the prepare step failing because the profile tree or `dsh` is missing.

The README's "Mandatory Linux-container execution" section MUST link to it.
Its two statements that WB has "no image-build steps" MUST be replaced, because
this feature adds them. The README still says correctly that there are no
registry steps.

#### REQ: website-page
The WB website, built from sneat-dev/workbench-web, MUST gain a page at the
`agent-containers/` route under the site's configured base. The founder refers
to the site as sneat.work/bench; the repository's Astro configuration currently
sets its base to `sneat.dev/workbench`. Links MUST use the site's base variable,
not a hard-coded host. The page MUST explain:

- why agent lanes run in a container, including the cup1ai example and the
  network caveat;
- setup in four steps: install `wb`, `wb agent image build`, set
  `agents.execution`, `wb agent image verify`;
- a link to the wb `docs/` page.

The site's docs page MUST link to it. It MUST land with #1122's release, so
every command on it is a real command of that release.

## Dependencies

- [agent-execution](../agent-execution/README.md): the `dsh` adapter, preflight
  and run record.
- [linux-container-execution-policy](../../plans/linux-container-execution-policy/README.md):
  the `agents.execution` policy, the container runtime and the image contract
  this feature makes buildable.

## Acceptance Criteria

### AC: mac-rebuild-runs-a-real-task

**Requirements:** agent-container-image#req:build-command, agent-container-image#req:recipe-multi-arch, agent-container-image#req:per-host-id, agent-container-image#req:existing-image-retired

**Given** the founder's Mac (linux/arm64 Docker Engine, containerd image store) with a sneat-dev/wb binary that embeds the recipe
**When** the operator runs `wb agent image build`, sets the printed ID as `agents.execution.image`, and runs `wb agent run --task-type coding` on a small real task
**Then** the build exits `0` and prints a `sha256:` ID that `docker image inspect` reports with platform linux/arm64 and the recipe labels; the run executes contained with the `dsh-flash` profile, verified cgroup limits and a completed record; and the record's runtime identity names the new ID, not `sha256:84aa8f9b…`.

### AC: cup1ai-amd64-build-runs-a-real-task

**Requirements:** agent-container-image#req:build-command, agent-container-image#req:recipe-multi-arch, agent-container-image#req:per-host-id, agent-container-image#req:recipe-location, agent-container-image#req:image-dsh-only

**Given** cup1ai (Debian 13, Docker Engine 26.1.5 with `docker-buildx` 0.13.1, x86_64), with an installed `wb` binary and no sneat-dev/wb checkout, with `/usr/bin/dsh` being Debian's Distributed Shell, and with `agents.execution` naming the `deepseek-official` provider and the `dsh-flash` profile
**When** the operator runs `wb agent image build`, sets the printed ID in cup1ai's own `wb.yaml`, and runs `wb agent run --task-type coding` on a small real task
**Then** the image is linux/amd64 with an ID different from the Mac's; the run completes contained, with `DEEPSEEK_API_KEY` passed by name only; `/usr/bin/dsh` is never executed; and `/opt/wb-image/manifest.json` lists the same pinned versions as the Mac's image except for the platform.

### AC: credential-in-image-is-refused

**Requirements:** agent-container-image#req:credential-scan, agent-container-image#req:contract-no-credential, agent-container-image#req:verify-command

**Given** test images derived from a recipe-built image, each adding one of: a configured provider's real credential value in a file; a `.dsh/.credentials.yaml` that a later layer deletes; an `ENV DEEPSEEK_API_KEY=…`; and an `.npmrc` with `_authToken`
**When** `wb agent image verify <id>` runs on each
**Then** each reports `invalid` and exits `1`, naming the check, the layer digest and the path or field; no output, log or record contains the credential value; and `wb agent image build` on a recipe that produces such an image prints no usable ID.

### AC: stale-or-mismatched-image-is-refused

**Requirements:** agent-container-image#req:admission-checks-recipe, agent-container-image#req:recipe-change-flow, agent-container-image#req:contract-immutable-id, agent-container-image#req:contract-linux-platform, agent-container-image#req:existing-image-retired

**Given** four configurations: an image built from a previous recipe digest; the hand-built `sha256:84aa8f9b…` with no recipe label; an ID copied from another host that this engine does not have; and an image whose platform label differs from the engine's
**When** `wb agent image verify` runs, and a contained `wb agent run` is attempted, for each
**Then** verify reports `stale`, `invalid`, `missing` and `invalid` respectively, each exiting `1`; every run is refused at preflight before a container is created, with a message naming the expected and found value and `wb agent image build`; and no worker starts.

### AC: recipe-is-pinned-keyless-and-reproducible

**Requirements:** agent-container-image#req:recipe-pinned-inputs, agent-container-image#req:recipe-keyless-inputs, agent-container-image#req:recipe-digest, agent-container-image#req:recipe-reproducible, agent-container-image#req:contract-pinned-versions, agent-container-image#req:no-registry

**Given** the embedded recipe
**When** the unit tests run, and when the recipe is built twice on one host
**Then** the tests find:
- the base image pinned by digest, the lockfile used with `--frozen-lockfile`, and no credential-carrying `ARG`, `ENV`, secret or ssh mount;
- a build context containing only embedded files;
- no push or registry reference other than the base image digest;
- a recipe digest that changes whenever any recipe file changes;

and the two builds produce byte-identical `/opt/wb-image/manifest.json` files.

### AC: image-meets-the-runtime-contract

**Requirements:** agent-container-image#req:contract-pid1-watchdog, agent-container-image#req:contract-worker-identity, agent-container-image#req:contract-paths, agent-container-image#req:contract-path, agent-container-image#req:contract-no-volume, agent-container-image#req:contract-labels

**Given** a recipe-built image, and test images that each break one rule: no `timeout -k`, an unreadable `/opt/agent/node_modules`, a worker-writable `/opt/wb-dsh-profile`, `dsh` off the fixed `PATH`, a declared `VOLUME`, and a missing contract label
**When** `wb agent image verify` runs on each
**Then** the recipe-built image is `current`, with the probes run as a UID that has no passwd entry, under `--network none`; each broken image is `invalid`, with a finding naming the rule; and no probe container remains.

### AC: native-dsh-collision-is-refused

**Requirements:** agent-container-image#req:native-dsh-identity, agent-container-image#req:image-dsh-only

**Given** a host with no `agents.execution` policy, a profile with `harness: dsh`, and a non-DeepSeek `dsh` first on `PATH`
**When** `wb agent run` uses that profile
**Then** preflight fails as `harness-missing`, naming the resolved path; the task text is never passed to that executable; and no worktree work starts.

### AC: docs-and-website-match-the-release

**Requirements:** agent-container-image#req:docs-page, agent-container-image#req:website-page, agent-container-image#req:why-is-documented, agent-container-image#req:command-surface

**Given** the release that ships #1122
**When** a reader follows the website page and the `docs/` page on a clean host
**Then**:
- every `wb` command on both pages parses against that release's command tree;
- both pages state the four guarantees, the cup1ai example and the network caveat;
- the README no longer says WB has no image-build steps;
- both leaves have capability rows and flag-matrix lines.

## Non-goals

- **A registry.** No image is published, pushed or pulled. No registry
  credential exists anywhere.
- **Other harnesses inside the container.** `codex`, `opencode` and
  `antigravity` stay host-only; the policy keeps refusing them when it is set.
- **Windows,** as a host or as a container platform. Also macOS containers and
  emulated cross-architecture builds.
- **Network isolation** of the container (see the network caveat above).

## Open Questions

1. **Which toolchains beyond the contract minimum go into the image?** The
   existing image is 4.81 GB. Its 2.06 GB layer appears to be Playwright
   browsers (`/ms-playwright`), and a 1.13 GB layer of unknown content may hold
   Go. *Example:* a contained validation that runs `go test ./...` fails
   without Go, and an Angular e2e check fails without Chromium. *Recommended:*
   Node.js, pnpm, Git and a pinned Go toolchain, plus Playwright's Chromium
   only (no Firefox or WebKit). That keeps the image near today's capability
   while cutting about 1 GB.
2. **Where do the `@deepseek-ai` packages come from?** It is not verified
   whether `@deepseek-ai/dsh` 0.1.1-rc.2 and its 276-package tree install from
   the public npm registry without a token. *Example:* `pnpm install
   --frozen-lockfile` returns `401` on cup1ai, and the build stops.
   *Recommended:* install from the public registry. If a token turns out to be
   required, pass it only as a BuildKit secret mount, never as `ARG` or `ENV`,
   and let the layer scan prove it never reached a layer.
3. **Should `wb agent image build` write the ID into `wb.yaml`?** As specified,
   it only prints the line. *Example:* after a recipe change the operator runs
   the build on four hosts and edits four YAML files by hand. *Recommended:*
   add `--apply`. After verification passes, it rewrites only
   `agents.execution.image` in the user's `wb.yaml` and keeps a timestamped
   backup. Without the flag, behaviour stays print-only.

---
*This document follows the https://specscore.md/feature-specification*
