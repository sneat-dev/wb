---
format: https://specscore.org/feature-specification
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
founder's Mac. Nobody can rebuild it, and it cannot run on an x86_64 host.

This feature specifies the image:

- **the contract** an image must meet;
- **a recipe** in this repository, built from pinned inputs for linux/arm64 and
  linux/amd64;
- **one build command**, `wb agent image build`, that each host runs for itself.
  It prints the image ID that goes into that host's `agents.execution.image`;
- **one verify command**, `wb agent image verify`, that checks an image and
  records a host-local **verification receipt**. Admission runs only an image
  that has a passing receipt for the current recipe;
- **the documentation and website pages** that explain the approach.

No image is published and no registry is involved. Each host builds its own
image, and each host's own `wb.yaml` names that host's own image ID.

## Problem

A native `codex` or `opencode` lane is a host process. It runs as the operator's
user and inherits everything that user can reach.

Take, for example, a shared build host where the agent user is in the `docker`
group and keeps provider key files in its home directory. A native lane started
there can:

- read every one of those keys;
- read the `gh` and `ssh` credentials in that home;
- start a privileged container through the Docker socket, which is equivalent
  to root on the host;
- write anywhere that user can write.

A prompt-injected task, or a model that misreads its brief, has all of that
within reach. Until a contained path exists on such a host, no unattended
native lane may run there (sneat-dev/wb#1122).

The container runtime that closes this gap is in this repository's
`internal/agents/container_*.go` (see the
[plan](../../plans/linux-container-execution-policy/README.md) for its delivery
state). It still needs an image, and the only image in existence is the
hand-built one described in
[What the existing image contains](#what-the-existing-image-contains). The plan
left open which host prepares the image and how its immutable ID reaches each
host. This feature answers that question.

## Behavior

### Why a contained lane is safer

A `dsh` lane under `agents.execution` differs from a native lane in four ways.
Each exists in the runtime today; this image is what lets a host use them.

| | Native `codex`/`opencode` lane | Contained `dsh` lane |
|---|---|---|
| Credentials | Every variable and file the host user can read | WB injects exactly one provider credential, by variable *name*. The worker can also read whatever the mounted worktree, Git common directory and scoped input directory contain |
| Host home and the key files in it, `gh`/`ssh` credentials, Docker socket | Reachable | Not mounted |
| Where it can write on the host | Anywhere the user can write | Only the worktree. The Git common directory and the scoped input directory are read-only |
| Resource limits | None beyond the operating system's | Memory, swap, CPUs and PIDs are kernel cgroup limits, and WB reads them back and checks them before the worker starts |

Two limits are stated, not hidden:

- **Mounted content is readable.** WB does not sanitize the worktree or the Git
  common directory. A credential committed to the worktree, or one embedded in
  `.git/config` (for example a token in a remote URL), is visible to the worker.
- **The container is not network-isolated**, because the harness must reach
  its model provider. Anything the worker can read can therefore be sent
  elsewhere.

What containment protects is everything not mounted: the other keys, the host
home and identity, the Docker socket, and every path outside the worktree.

#### REQ: why-is-documented
The [documentation page](#docs-and-website) and the website page MUST state the
four differences in the table above, an anonymised example host (a shared build
host whose agent user is in the `docker` group and keeps provider key files in
its home), and both limits, in plain language. Neither page may claim the worker
sees only one credential. Neither page, nor any other published text, may name a
real fleet host, its address, its users or its secret paths; the real-host
acceptance criteria below name their host only as the place they are verified.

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

#### REQ: existing-image-retired
The existing image cannot be reproduced and has no receipt, so it MUST NOT be
admitted once REQ: admission-requires-receipt ships. The Mac's
`agents.execution.image` is replaced by the ID of an image built from the
recipe, as part of sneat-dev/wb#1122's proof.

### The image contract

The contract comes from what WB's container runtime actually does
(`internal/agents/container_runtime.go`, `container_transport.go`,
`container_verify.go`, `container_workspace.go`, `contained_owner.go`), not from
the existing image's configuration. On every run WB forces
`--entrypoint /bin/sh`, `--user 0:0` for PID1, `--init`, `--cap-drop ALL`,
`--security-opt no-new-privileges` and `--pull=never`, and supplies its own
watchdog script and lifetime. It runs every worker command as the **caller's**
numeric UID:GID, with a fixed environment. The image must work under exactly
those conditions.

Each requirement says whether WB enforces it today or whether #1122 adds the
check. "Verify" means `wb agent image verify` (REQ: verify-command).

#### REQ: contract-linux-platform
The image's real `Os` MUST be `linux` and its real `Architecture` MUST equal the
Docker Engine's own architecture (`arm64` or `amd64`), both read from
`docker image inspect`, never from a label. *Today:* WB refuses a non-Linux
image. *#1122 adds:* the architecture check, in verify and again at admission.

#### REQ: contract-immutable-id
`agents.execution.image` MUST be a full `sha256:<64 hex>` ID, or a
`name@sha256:<64 hex>` reference. A mutable tag is refused. *Today:* enforced.
The ID is whatever `docker image inspect --format '{{.Id}}'` reports on **that
host's** Docker Engine, because that is the value WB compares. With the
containerd image store (the Mac, Docker Engine 29.8.2) it is the manifest
digest. With the classic `overlay2` store it is normally the config digest. An ID is therefore only meaningful on the host that
built it.

#### REQ: contract-pid1-watchdog
`/bin/sh`, `cat`, and a `timeout` that supports `-k`, MUST be executable by root.
WB's PID1 is the root shell script `trap "exit 143" TERM INT; exec 3<&0;
(timeout -k 2s "$1" cat <&3 >/dev/null; kill -TERM $$) & exec 3<&-; wait`. It
ends the container when the owner's stdin pipe closes or the lifetime elapses.
Docker's `--init` reaps orphans. The image MUST NOT bake a lifetime that WB
depends on; WB always supplies the lifetime. *Today:* used; a missing tool
fails at container start. *#1122 adds:* verify runs its probe under this same
watchdog, so a broken watchdog fails verification.

#### REQ: contract-worker-identity
Every path the worker needs MUST be usable by an arbitrary positive numeric
UID:GID that has no `/etc/passwd` entry. A typical macOS owner is 501:20 and a
typical Linux owner 1000:1000. `/tmp` MUST be mode `1777`, because WB creates the
worker's home, `DSH_HOME`, temporary, configuration and cache directories under
`/tmp` at run time. The image MUST NOT need any other writable path. *Today:*
the worker runs with the caller's UID:GID. *#1122 adds:* verify's probe runs as
a UID:GID with no passwd entry, and verify refuses an image whose merged `/tmp`
is not a directory of mode `1777` (`contract.tmp`), checked from the layer tars.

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
*#1122 adds:* verify checks ownership and modes statically, from the layer tar
headers. A later layer that replaces a directory with a link or a file hides
that directory's children, so the merged inventory drops them. A hard link under
either tree is refused (`contract.paths-hardlink`): its tar header does not
carry the target's mode, and the recipe installs with copy import, so a real
build has none.

#### REQ: contract-path
The worker `PATH` is fixed by WB:
`/tmp/wb-bin:/opt/agent:/opt/agent/node_modules/.bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`.
On that `PATH`, `dsh` MUST resolve to the DeepSeek harness at the recipe's
pinned version, and `node` (Node.js at the pinned version), `git` and the GNU
coreutils MUST resolve as well. *Today:* contained preflight runs the prepare
step (`command -v dsh`), `dsh --version` and `dsh --dump-config`, and validates
the composed configuration against the run's model, credential name and base
URL. *#1122 adds:* verify compares `dsh`, `node` and `git` versions with the
recipe's pins.

#### REQ: contract-no-volume
The image MUST declare no `VOLUME`. *Today:* WB refuses a container that has
anonymous volumes. *#1122 adds:* verify refuses an image whose config declares
one.

#### REQ: contract-no-known-credential
No layer, configuration field or history entry may contain a value of a
credential configured on the host, or a file at a forbidden path
(REQ: credential-scan). This includes files that a later layer deleted, because
the earlier layer still ships them. This is a check for **known** credentials
and **known** credential locations. It is not a proof that the image holds no
secret of any kind, and no page may present it as one.

#### REQ: contract-labels
An image built from the recipe carries these labels, for humans and tooling
only:

| Label | Value |
|---|---|
| `dev.wb.agents.image.contract` | The contract revision this feature defines: `1` |
| `dev.wb.agents.image.recipe` | The recipe digest (REQ: recipe-digest) |
| `org.opencontainers.image.source` | `https://github.com/sneat-dev/wb` |
| `org.opencontainers.image.revision` | The sneat-dev/wb commit the building binary was built from |

**Labels are informational.** An image can assert any label about itself, so no
admission or verification decision reads them; the receipt
(REQ: verification-receipt) and the image's real configuration decide. The old
label `io.wb.linux-execution.contract` is not carried forward.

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

Because the recipe ships inside the binary, any host with an installed `wb` can
build without a checkout, and the image always matches the binary that will
admit it. A host may run an installed `wb` binary next to a clone of this
repository; the build MUST NOT read that clone.

#### REQ: recipe-pinned-inputs
Every input MUST be pinned:

- the base image by its multi-platform index digest
  (`node:<version>-bookworm-slim@sha256:…`), so both architectures resolve from
  one pin;
- Debian packages by exact version from `snapshot.debian.org` at a fixed
  timestamp;
- pnpm by exact version and the SHA-256 of its registry tarball;
- the `dsh` tool tree by the committed lockfile, installed with
  `--frozen-lockfile` and copy import (no hard links), with the package store
  removed afterwards;
- every other toolchain the image carries, by exact version and checksum;
- `SOURCE_DATE_EPOCH` fixed by the recipe.

A change to any pin is a change to the recipe.

#### REQ: recipe-reproducible
**Reproducible** means: two builds of the same recipe digest for the same
platform, each with an empty build cache, yield the same `/opt` **inventory**.
The inventory is the sorted list of every entry under `/opt` in the image's
merged filesystem, with its path, type, mode, owner, size, symlink target and
content SHA-256, but not its timestamps. Verify computes it from the layer tars
and records its digest in the receipt.

It does **not** mean the same image ID. IDs differ between image stores,
between hosts and between builds, because of timestamps the engine writes; this
feature does not attempt byte-identical images. Across platforms only the
pinned versions in `/opt/wb-image/manifest.json` are expected to match, apart
from the platform itself.

#### REQ: recipe-multi-arch
The recipe MUST build for linux/arm64 and linux/amd64 without architecture
branches beyond the base image's own selection and native package installs.
Each host builds only its **native** platform; emulated cross-builds are out of
scope.

#### REQ: recipe-keyless-inputs
The build context MUST be a fresh private temporary directory filled only from
the embedded recipe files. It is never the current directory, never the host's
home, never `~/.dsh` and never a host `node_modules`.

The recipe MUST NOT use `ARG`, `ENV`, `--build-arg`, `--secret`, `--ssh` or a
`RUN --mount=type=secret|ssh` to carry a credential. A unit test MUST assert
this against the embedded `Dockerfile`.

#### REQ: recipe-digest
The recipe digest MUST be the SHA-256 of a canonical serialization of every
embedded recipe file: for each file in byte order of its relative path, the
path's length and bytes, then the content's length and bytes. The binary MUST
expose the digest as a constant, and a test MUST fail when any embedded file
changes without the constant changing.

#### REQ: no-registry
Nothing in this feature pushes, pulls or names an image registry for the
agent image. Only the base image is pulled, anonymously and by digest, during
the build. Each host builds and keeps its own image.

### Isolated Docker client

#### REQ: isolated-docker-client
The user's Docker client configuration can add material to builds and
containers without WB asking for it. Its `proxies` section is injected as
`HTTP_PROXY`-style build arguments and container variables, and a proxy URL can
carry a credential. Its `auths`, `credsStore` and `credHelpers` supply registry
credentials.

`wb agent image build`, `wb agent image verify` and contained execution MUST
therefore run the Docker client with:

- `DOCKER_CONFIG` set to a fresh, private directory owned by WB. It holds a
  link to the `docker-buildx` plugin that WB resolved from the user's and the
  system plugin directories, so BuildKit still works, and the endpoint
  material described below; never a `config.json`;
- `HOME` set to an empty private directory and `PATH` to a private directory
  holding only a link to the resolved `docker` client. With no
  `docker-credential-*` helper on `PATH` and no configuration, the client can
  neither auto-detect nor run a credential helper (`osxkeychain`, `desktop`,
  `pass`, `secretservice` or any other);
- the engine context resolved once by asking the user's own client,
  `docker context inspect` run with the user's environment, so Docker's own
  precedence decides which engine is used and WB never reimplements it.
  (Docker 29.8.2 reports the `default` context with the `DOCKER_HOST` endpoint
  when both `DOCKER_HOST` and `DOCKER_CONTEXT` are set.) WB never rebuilds
  Docker's TLS settings; the Docker CLI applies TLS, `SkipTLSVerify` and the
  certificates itself:
  - for a named context WB copies exactly the files Docker reads from its
    store entry, under the directories the client reported:
    `contexts/meta/<id>/meta.json` and `contexts/tls/<id>/docker/{ca.pem,
    cert.pem,key.pem}`, where `<id>` is the digest of the context name. Every
    path component below the `contexts` directory is checked with `lstat`:
    each directory (`meta`, `tls`, `<id>`, `docker`) must be a directory and
    not a link, and each file a regular file and not a link, so a linked
    directory can never redirect the copy outside the selected entry. The
    entry is located by that digest, not by the reported path, and the notice
    of files left behind walks the same entry. Files
    are size bounded and copied with mode `0600`; a missing certificate is
    skipped. Nothing is copied
    recursively: any other file in the entry, such as a planted
    `config.json` or a credential helper, is left behind and named in a
    one-line notice. The client selects the copy with `DOCKER_CONTEXT=<name>`;
    the user's `DOCKER_HOST` and `DOCKER_TLS*` variables are dropped. Metadata
    or a certificate that cannot be copied exactly refuses the operation. The
    copy pins the context for the client's lifetime; the engine-ID checks
    below are what bind it to one engine;
  - for the `default` context WB sets `DOCKER_HOST` to the reported endpoint
    and passes `DOCKER_TLS`, `DOCKER_TLS_VERIFY` and `DOCKER_CERT_PATH` through
    unchanged. Only when TLS is in effect (`DOCKER_TLS` or `DOCKER_TLS_VERIFY`
    set) and `DOCKER_CERT_PATH` is unset does it copy the user's default
    certificates (`ca.pem`, `cert.pem`, `key.pem` from their `DOCKER_CONFIG`
    or `~/.docker`, following a link to a regular file) into the private
    `DOCKER_CONFIG`, where the client then looks for them; with
    `DOCKER_CERT_PATH` set, Docker reads them there itself. With TLS off no
    certificate is read, so a missing, unused or dangling one never blocks;
- no `--ssh`, no `--secret`, no `--build-arg`, and the default builder of that
  engine only (no remote or `docker-container` builder).

Two host features remain outside the client and can still inject something:

1. **The engine's own configuration.** Docker Desktop and `daemon.json` proxy
   settings, and a Docker Desktop that adds environment to containers. These
   cannot be switched off from the client.
2. **The default builder's daemon-side settings**, such as registry mirrors.
   These affect where the base image is pulled from, not what the layers
   contain; the build pulls the base image by digest, so a mirror cannot change
   its contents.

WB refuses what it can observe:

- **Build:** the built image's real `Config.Env` MUST contain only the variable
  names the recipe declares. Any other name makes the build fail verification.
- **Verify probe and contained execution:** after `create` and before any
  worker or probe command starts, WB inspects the container's real
  `Config.Env` and refuses the run when it holds any name outside the image's
  recipe-declared names. The worker's exec environment is WB's fixed list plus
  the one credential name. The refusal reports the SHA-256 of each unexpected
  variable name (REQ: safe-diagnostics), never the name or its value.
  Contained execution creates the container with `--no-healthcheck`, as the
  verify probe does, so no healthcheck defined by the image ever runs, whether
  as root or as any other user.
- **Pre-start check:** between `create` and the start of PID1, both the verify
  probe and contained execution re-read the engine ID and refuse when it is not
  the one admission (or verify) read (`engine.changed`), and inspect the created
  container: its `Image` MUST equal the admitted image ID
  (`container.image-mismatch`), its `Config.Healthcheck.Test` MUST be `["NONE"]`
  (`container.healthcheck-enabled`) and its `Config.Env` MUST hold only
  recipe-declared names. A refusal attaches nothing, so no image code runs.

### Build and verify commands

#### REQ: build-command
`wb agent image build` takes the shared `--format text|json` and `--json`
output flags and one more, `--apply`, and no others. Without `--apply` it only
prints the `agents.execution.image` line. With `--apply`, and only after
verification passes and the receipt is written, it rewrites that one key in the
user's `wb.yaml`, after copying the file to a timestamped backup beside it; any
failure leaves `wb.yaml` untouched. `--apply` needs an existing
`agents.execution.image` key. While it applies, it holds a lock on `wb.yaml`
itself; the backup is `wb.yaml.bak-<UTC time>-<random>` and the replacement a
uniquely named temporary file, so two concurrent applies never share or
overwrite one. If `wb.yaml` changed after it was read, the apply is refused and
nothing is replaced. It builds the recipe for the Docker Engine's native
platform:

1. It refuses, with a finding, an engine whose platform is not linux/arm64 or
   linux/amd64, or an engine without BuildKit. Debian's `docker.io` needs the
   `docker-buildx` package. It then resolves the credential snapshot verify
   uses; when that fails it reports verify's finding
   (`credential.unresolved provider=<name>`, `credential.undeclared
   provider=<name>` or `credential.config`), builds nothing and removes
   nothing.
2. It builds into the local engine only, with no `--push`, through the isolated
   client (REQ: isolated-docker-client).
3. It runs the full verification (REQ: verify-command) on the result, which
   writes the receipt.
4. Only if verification passes does it print the image ID.

Text output gives the image ID, the platform, the recipe digest and the exact
line to paste:

```
image: sha256:<64 hex>
```

JSON output is an object with `image_id`, `platform`, `recipe_digest`,
`contract`, `wb_revision`, `manifest_sha256` and `findings` (a list of rule
identifiers). The manifest's contents are image-controlled and are not
printed.

If verification does not return `current`, for any reason including a
receipt-state failure or a cancelled command, the command removes the built
image by its ID with its own bounded deadline, confirms the engine no longer
has it, reports whether that removal succeeded, and prints the findings and no
usable ID. There is one image per recipe per engine (counting images that carry
the recipe and contract labels; a hand build without them is not discovered),
and the command removes only an image it created. Builds by one WB home on one
engine are serialized by a build lock (`<engine ID>.build.lock` beside the
engine's receipt directory, separate from the receipt directory's own lock) held
from before the recipe image list until the rejected image is removed or
`--apply` has written; when it cannot be taken the build builds and removes
nothing and reports `build.lock-unavailable`. Under the lock, after the
credential and BuildKit checks, it lists the engine's images that carry this
recipe's `dev.wb.agents.image.recipe` and `dev.wb.agents.image.contract` labels
(`docker image ls -a -q --no-trunc --filter label=… --filter label=…`; `-a` is
required because Docker CLI 29 hides untagged images, which WB images are). If a
list cannot be read it builds nothing and reports `build.list-failed`. If any
such image exists it builds nothing and removes nothing: it reports
`build.exists` and each ID in `existing_images`, and the text output adds, per
ID, `to rebuild, remove it first: docker image rm <id>`. The exception is
`--apply` with exactly one existing image: that image is verified as
`wb agent image verify <id>` would (receipt written) and, if `current`, applied
to `wb.yaml` as above, with no build; the result reports `reused` and exits 0.
If it does not verify, nothing is applied and the verify findings and the remove
hint are reported (the failed verification revokes its receipt, so admission
refuses it until `wb agent image verify` passes). With two or more existing
images `--apply` applies nothing and lists them. Because the label filter can
skip an image the engine failed to read, a build also records every image ID on
the engine (`docker image ls -a -q --no-trunc`) before building, and a rejected
image is removed (`docker image rm --no-prune <id>`) only when its ID is absent
from that record; otherwise it is kept, with `rejected_image_removed` false and
the finding `build.kept-preexisting`. Limit: the lock lives under the WB home,
so two WB homes (HOME directories, such as another user, sudo or a sandboxed
harness) building the same recipe at the same moment on one engine are not
serialized; a collision also needs the same WB revision. Then one home's
rejected build can remove an identical-ID image the other home built and
applied at the same moment, leaving that home's `wb.yaml` pointing at a missing
image; `wb agent image build --apply` repairs it (the rebuilt ID may differ).

Build progress shows only the recipe's own step names, taken from the embedded
`Dockerfile`, and each step's status. BuildKit's raw output, which includes
text from package install scripts, is neither printed nor stored.

Exit codes follow this repository's contract:

- `0` — built and verified;
- `1` — findings: Docker unavailable, unsupported platform, build failure,
  verification failure, or a failed removal of a rejected image;
- `2` — usage.

The help text MUST say how to verify an image later and how to set
`agents.execution.image`.

#### REQ: verify-command
`wb agent image verify [<image>]` takes the shared `--format text|json` and
`--json` flags. With no argument it checks the image the user's
`agents.execution.image` names. It reports exactly one status, decided in this
order:

1. `missing` — this host's engine does not have the image;
2. `stale` — the image has a passing receipt, but for a recipe digest or
   contract revision other than this binary's. Verify does not re-run the
   checks; the operator rebuilds. A receipt whose only difference is the
   credential fingerprint (REQ: verification-receipt) is not `stale`: verify
   re-runs every check against the current credentials;
3. `current` — every check below passed; verify writes or refreshes the
   receipt;
4. `invalid` — any check failed, or verification could not complete. An image
   built from an older recipe that has no receipt fails the pin checks and is
   `invalid`, not `stale`. An `invalid` result deletes any passing receipt for
   that image on this engine before verify reports, so a failed re-verification
   always revokes an earlier pass. When the engine or the image ID is unknown,
   no receipt can be found to revoke, and the result also carries
   `receipt.revoke-impossible`; a revocation that fails adds
   `receipt.revoke-failed`.

A failure inside verify itself is `invalid` with a fixed finding, never a
usage error: `engine.unavailable`, `engine.image-inspect`, `engine.changed`,
`receipt.root`, `receipt.lock`, `receipt.read`, `receipt.key` and
`receipt.write`. Verify runs of one engine are serialised by a lock on that
engine's receipt directory, held from the receipt read to the receipt write.

Exit codes: `0` for `current`; `1` for `stale`, `missing` or `invalid`; `2` for
usage.

The checks, in order:

1. **Static, from `docker image inspect`:** REQ: contract-linux-platform,
   REQ: contract-no-volume, and the configuration part of
   REQ: credential-scan.
2. **Static, from every layer tar of `docker image save`:** the layer part of
   REQ: credential-scan; ownership and modes for REQ: contract-paths;
   presence of `/opt/wb-image/manifest.json` and that its pins equal this
   binary's recipe; and the `/opt` inventory digest.
3. **One probe**, only after both static stages pass: a throwaway container,
   under WB's PID1 watchdog with a lifetime of 2 minutes, run with
   `--network none`, `--read-only` with a private exec-enabled `/tmp` tmpfs,
   `--cap-drop ALL`, `--security-opt no-new-privileges`, `--pull=never`,
   `--no-healthcheck`, no mounts, memory and swap of 1 GiB, 1 CPU, 64 PIDs and
   no credential. It runs one exec as a UID:GID with no passwd entry. That exec
   runs WB's own prepare script, then `dsh --version`, `node --version` and
   `git --version`, and compares each with the pins.

Probe output is never printed; a failed probe is reported by its fixed step
identifier only. The probe container is created under a reserved name carrying
a random nonce label. It is removed on every path, including cancellation and a
`create` whose outcome was lost (then it is found by name, removed only when
its label matches, and proven absent), and verify confirms it is absent before
it returns (`probe.cleanup` otherwise). Cleanup acts only on the engine the
probe was created on: the engine ID is read right before the remove, and
another ID issues no remove at all (the other engine may hold a container or
image with the same ID); it is read again once the container is seen absent,
and another ID makes the cleanup a failure. Removing a rejected image follows
the same rule against the engine ID the build read before it started, and a
build passes its engine ID into verification, which reads the engine again
and reports `engine.changed`, writing no receipt, when the ID differs, so a
switch between the build and verification never verifies on the other engine.
A known engine ID is compared before any other engine error (an unsupported
replacement still reports its ID), and a build-triggered failure revokes the
building engine's receipt for the image, never the replacement's.

The probe does not repeat contained preflight's model and provider proof; that
still runs on every contained run.

#### REQ: credential-scan
The credential check is a closed, mechanical list:

1. **Exact values.** The value of every credential configured on the host
   (each provider's `credential_env` or `credential_file`) MUST NOT appear:
   - in the image configuration JSON or any history entry, compared both
     against the raw bytes and against every JSON object key and every JSON
     string value after decoding its escapes (so `\u0041`-style or `\/`
     escaping cannot hide a value, in a label name or anywhere else). This
     covers all fields, including `Env`, `Cmd`, `Entrypoint`, `Healthcheck` and
     `Labels`;
   - in any layer tar, compared against each entry's **name** (its path and
     any link target) as well as each file's **content**.

   Values are resolved and compared in memory only. Verify resolves the
   credential set **once** per run into a single in-memory snapshot, and both
   this scan and the receipt's credential fingerprint use that snapshot, so a
   credential rotated during verify can never yield a passing receipt for
   values the scan did not check.
2. **Configuration names.** No `Env` entry whose name is a configured
   credential name, or ends in `_KEY`, `_TOKEN`, `_SECRET` or `_PASSWORD`, may
   have a non-empty value.
3. **Forbidden paths,** in **every layer tar**, each scanned on its own, so a
   whiteout (including an opaque whiteout) in a later layer hides nothing:
   - `.dsh/.credentials*`, `.git-credentials`, `.netrc`;
   - `.npmrc` containing `_authToken` or `_auth`;
   - `.ssh/id_*` private keys;
   - `.config/gh/hosts.yml`;
   - `.docker/config.json` with a non-empty `auths`;
   - anything under `.config/secrets/`;
   - any `*.env` file under a home or configuration directory.

The scan **fails closed.** Verification is `invalid`, with no receipt, when the
credential a contained run needs cannot be resolved (the finding
`credential.unresolved provider=<name>` names that provider, never a value, and
`credential.undeclared provider=<name>` says the provider is not declared), when the `docker image save` stream
is truncated, malformed or missing a layer the configuration lists, or when any
layer cannot be read to its end.

#### REQ: safe-diagnostics
No output, log, JSON field, error message, run record or receipt of this
feature may contain a credential value or a fragment of one:

**No string the image controls is ever printed or stored**, whatever it looks
like: no label, environment name or value, path, file name, manifest field,
version string or probe output. A diagnostic may contain only:

- fixed rule and step identifiers defined by WB (for example
  `credential.exact-value`, `path.git-credentials`, `pin.dsh-version`);
- credential variable names and provider names that WB itself configured;
- layer digests and image IDs as reported by the engine;
- SHA-256 values that WB computes (of a path, a variable name or the manifest),
  so the operator can locate the item without WB printing it.

So a credential found by the exact-value check is reported by its configured
variable name (or provider name) and the layer digest or the fixed field
identifier. A forbidden-path hit is reported by its rule, the layer digest and
the SHA-256 of the path. An unexpected container variable is reported by the
SHA-256 of its name.

#### REQ: command-surface
Both leaves MUST have a row in `ai/capabilities.json` whose flags exactly match
the implementation, a line in `docs/cli-flag-matrix.md`, and help text that
matches observed behaviour. Neither leaf accepts `--to`.

### Receipts and admission

#### REQ: verification-receipt
A `current` verification writes one receipt, `0600`, into a `0700` directory
under WB's existing container state directory:
`~/.config/wb/linux-execution/image-receipts/<engine-id>/<image-hex>.json`.
The engine ID is the Docker Engine's own ID, the identity the runtime already
captures before every run.

A receipt records:

- the image ID;
- the engine ID;
- the real `Os` and `Architecture` from `docker image inspect`;
- the recipe digest and contract revision of the verifying binary;
- the `/opt` inventory digest;
- the verifying binary's sneat-dev/wb revision;
- the result (`pass`) and the time.

- the **credential fingerprint**: HMAC-SHA-256, keyed with a random 32-byte
  per-host key, over the canonical sorted list of every configured credential
  name and its value. The key lives at
  `~/.config/wb/linux-execution/image-receipts/fingerprint.key`, mode `0600`,
  created on first use. A plain hash of a secret is never stored. The key is
  published with a hard link, which never replaces an existing file, so
  concurrent first uses all end with the one stored key; an existing key that
  is unreadable or not 32 bytes is refused, never regenerated, and admission
  never creates one.

The credential set is the providers `LoadConfigFile` merges: the built-in
registry overlaid with `wb.yaml`. Every provider whose credential resolves is
scanned for and fingerprinted. Only a provider a contained run can use MUST
resolve, or the scan fails closed: the provider a `dsh` profile resolves to,
found through the same profile resolution a run uses (so a padded reference is
read exactly as a run reads it). Any other provider, such as the one a `codex`
profile names, is skipped when its credential cannot be resolved; it never
blocks contained `dsh` runs.

Receipt state is refused, never repaired, when the receipt root, the engine
directory, a receipt or the key is a symlink, of the wrong type, accessible to
group or others, or owned by another user. Receipts are written through a
uniquely named temporary file and an atomic rename.

The architecture is stored only after it equals the engine's, as one of the
fixed values `arm64` or `amd64`. The receipt holds no credential value and no
image-controlled string.

**Founder approval of the receipt path, 2026-12-17.** Asked whether to approve
`~/.config/wb/linux-execution/image-receipts/<engine-id>/<image-hex>.json`
(mode `0600`), one per verified image, private to the user and never shared,
the founder answered: "Approve (Recommended)". The fingerprint field and the
key file beside the receipts belong to that same approved location.

A receipt is host-local state written only by WB. It protects against running
an image that was never verified or that a later recipe replaced. It does not
protect against the host's own user, who can edit the file.

#### REQ: admission-requires-receipt
Before it writes a container reservation or creates a container, contained
admission MUST
find a receipt for **this engine's ID** and **the resolved image ID**, and
check that:

- it is complete (every field set) and records exactly this engine ID, this
  image ID and `Os` `linux`, whatever file name it was found under;
- its result is `pass`;
- its recipe digest and contract revision equal this binary's;
- its architecture equals the engine's architecture, and also the image's real
  `Architecture` as inspected now;
- its credential fingerprint equals the fingerprint of the credentials
  configured now. A mismatch is refused with "stale: credentials changed, run
  verify". When the credential a contained run needs cannot be resolved, the
  refusal names that provider: an unset credential variable gives "the
  credential for provider <name> cannot be resolved; export it, then run: wb
  agent image verify", and a provider that `agents.providers` does not declare
  at all (for example a legacy `dsh` profile with no `provider:`, which
  resolves to `deepseek-official`) gives "provider <name> is not declared under
  agents.providers; declare it (setup step 3 in docs/agent-container-image.md),
  then run: wb agent image verify".

Any failure is a preflight refusal that names the expected and found digests
(per REQ: safe-diagnostics) and the next command:
`wb agent image verify` when there is no receipt or the credentials changed,
`wb agent image build` when the recipe is stale. Admission reads no label and does not repeat the layer
scan.

#### REQ: per-host-id
Each host MUST run `wb agent image build` itself and put the printed ID into its
own `~/.config/wb/wb.yaml` under `agents.execution.image`. An ID is never copied
between hosts. An arm64 Mac ID does not exist on an amd64 host and is refused
there as `missing`.

Hosts can be linux/arm64 (for example an Apple silicon Mac) or linux/amd64.

#### REQ: recipe-change-flow
When a sneat-dev/wb release changes the recipe, the new binary's recipe digest
changes. Existing receipts then name the old digest, so on every host that
upgrades, contained runs are refused as stale until the operator runs:

1. `wb agent image build`;
2. pastes the new ID into `agents.execution.image`;
3. `wb agent image verify` (status `current`).

A release that changes the recipe MUST say so in its release notes. The operator
tells that a host is stale from `wb agent image verify` (status `stale`, exit
`1`) or from the preflight refusal of a contained run.

### Host `dsh` collisions

#### REQ: image-dsh-only
On Debian, `/usr/bin/dsh` is the unrelated "Distributed Shell" (package
`dsh`), which runs commands on remote machines. On the Mac, `~/.local/bin/dsh`
is a refusal shim that exits `126`.

Contained preflight, the build command and the verify command MUST invoke only
the image's `dsh`, inside the container, on the fixed worker `PATH`. They MUST
NEVER resolve `dsh` on the host `PATH`. *Today:* contained preflight already
runs no host `dsh` probe.

A test MUST put a fake `dsh` first on the host `PATH` and show that it is never
executed.

A native, uncontained `dsh` profile on such a Debian host would resolve Debian's `dsh`.
That hazard belongs to the native `dsh` adapter, not to the image, and is out of
scope here.

### Docs and website

#### REQ: docs-page
`docs/agent-container-image.md` MUST explain:

- why lanes run in a container, and its two limits (REQ: why-is-documented);
- the image contract;
- the recipe location and what is pinned;
- `wb agent image build` and `wb agent image verify`, with real output;
- the receipt, and why a hand-built image needs `wb agent image verify` before
  it can run;
- what the credential scan does and does not prove
  (REQ: contract-no-known-credential);
- setting up a host, with a complete configuration example: the provider under
  `agents.providers`, the `dsh` profile under `agents.profiles`, the task type
  routing under `agents.task_types`, and `agents.execution` with the image ID
  from that host's own build;
- the setup order: Docker and BuildKit as prerequisites, the credential
  exported before build and verify, `agents.execution` added after the first
  build (`--apply` only replaces an existing key), and session registration
  before `wb agent run --new-worktree` from a non-interactive shell;
- what happens when the recipe changes, and how to spot a stale image;
- troubleshooting:
  - Docker unavailable;
  - BuildKit missing (Debian `docker-buildx`);
  - `missing`, `stale` and `invalid` results;
  - a credential finding;
  - an unexpected container variable from engine proxy settings;
  - the host `dsh` collision;
  - the prepare step failing because the profile tree or `dsh` is missing.

The README's "Mandatory Linux-container execution" section MUST link to it. Its
one statement that WB has no image-build steps ("there are no image-build steps
or registry credentials in WB") MUST be replaced, because this feature adds
them. Its statements that WB ships, pulls and publishes no image stay correct.

#### REQ: website-page
The WB website, built from sneat-dev/workbench-web, MUST gain a page at the
`agent-containers/` route. The site's canonical base is
`https://sneat.dev/workbench/`, and `sneat.work/bench/` redirects to it through
`redirect.mjs`. The new route MUST be added to that file's directory-page set,
so both addresses resolve to the page. Links MUST use the site's base variable,
not a hard-coded host.

The page MUST explain:

- why agent lanes run in a container, including the anonymised example host and
  both limits, with no real hostname, username or secret path;
- setup in four steps, in this order: install `wb`, Docker and BuildKit;
  configure the provider, profile and task type and export the provider's
  credential (build and verify fail closed without it); `wb agent image build`
  and add `agents.execution` with the printed ID (`--apply` only replaces an
  existing `agents.execution.image` value); `wb agent image verify`, then, from
  a non-interactive shell, `wb session register --pid $PPID` before
  `wb agent run --new-worktree`;
- that a contained lane writes only to its worktree, with the Git common
  directory and the scoped input mounted read-only;
- a link to the wb `docs/` page.

The site's docs page MUST link to the new page, and the wb `docs/` page MUST
link back to it. The page MUST be deployed with #1122's release, so every
command on it is a real command of that release.

## Dependencies

- [agent-execution](../agent-execution/README.md): the `dsh` adapter, preflight
  and run record.
- [linux-container-execution-policy](../../plans/linux-container-execution-policy/README.md):
  the `agents.execution` policy, the container runtime and the image contract
  this feature makes buildable.

## Acceptance Criteria

The two real-host criteria use this configuration, in the host's
`~/.config/wb/wb.yaml`:

```yaml
agents:
  execution:
    mode: linux-container
    image: sha256:<ID printed by this host's wb agent image build>
    memory_bytes: 8589934592
    memory_swap_bytes: 8589934592
    cpu_count: 2
    pids_limit: 128
    max_parallel: 1
  providers:
    deepseek-official:
      base_url: https://api.deepseek.com
      credential_env: DEEPSEEK_API_KEY
      wire_api: chat
  profiles:
    dsh-flash:
      provider: deepseek-official
      harness: dsh
      model: deepseek-flash
  task_types:
    coding:
      profile: dsh-flash
```

and this run, from a clean checkout of a small repository:

```sh
wb agent run --task-type coding --task "<a small real change>" --wait
wb agent status <run-id> --json
```

### AC: mac-rebuild-runs-a-real-task

**Requirements:** agent-container-image#req:build-command, agent-container-image#req:recipe-multi-arch, agent-container-image#req:per-host-id, agent-container-image#req:existing-image-retired, agent-container-image#req:verification-receipt

**Given** the founder's Mac (linux/arm64 Docker Engine, containerd image store) with a sneat-dev/wb binary that embeds the recipe, and the configuration above
**When** the operator runs `wb agent image build`, sets the printed ID, and runs the task with `--wait`
**Then**:
- the build exits `0`, prints a `sha256:` ID whose real architecture is `arm64`, and writes a receipt;
- the run reaches a terminal `completed` state, contained, with the `dsh-flash` profile;
- `wb agent status <run-id> --json` shows the new image ID (not `sha256:84aa8f9b…`), the verified memory, swap, CPU and PID limits, and the container proven absent after cleanup;
- the image ID, the output of `wb agent image verify --json` and the status JSON are attached to #1122; the receipt file itself never leaves the host (REQ: verification-receipt).

### AC: amd64-build-runs-a-real-task

**Requirements:** agent-container-image#req:build-command, agent-container-image#req:recipe-multi-arch, agent-container-image#req:per-host-id, agent-container-image#req:recipe-location, agent-container-image#req:image-dsh-only, agent-container-image#req:verification-receipt

**Given** the amd64 operator test host, a Linux engine with BuildKit, with an installed `wb` binary, with an unrelated program named `dsh` on its `PATH`, with `DEEPSEEK_API_KEY` exported in the operator's shell, and with the configuration above
**When** the operator runs `wb agent image build`, sets the printed ID in that host's own `wb.yaml`, and runs the task with `--wait`
**Then**:
- the image's real architecture is `amd64` and its ID differs from the Mac's;
- the run reaches a terminal `completed` state, contained, with `DEEPSEEK_API_KEY` passed by name only;
- the host's own `dsh` is never executed;
- the pinned versions in `/opt/wb-image/manifest.json` equal the Mac's, apart from the platform;
- the image ID, the output of `wb agent image verify --json` and the status JSON (verified limits and cleanup) are attached to #1122; the receipt file itself never leaves the host.

### AC: unverified-image-is-refused-at-admission

**Requirements:** agent-container-image#req:admission-requires-receipt, agent-container-image#req:contract-labels, agent-container-image#req:existing-image-retired

**Given** an image that holds a test credential and carries every recipe label with the current recipe digest, but has no receipt; and separately the hand-built `sha256:84aa8f9b…`
**When** each is configured as `agents.execution.image` and a contained `wb agent run` is attempted
**Then** each run is refused at preflight before a container reservation is written or a container is created, naming `wb agent image verify`, and no worker starts.

### AC: credential-in-image-is-refused

**Requirements:** agent-container-image#req:credential-scan, agent-container-image#req:contract-no-known-credential, agent-container-image#req:verify-command, agent-container-image#req:safe-diagnostics, agent-container-image#req:build-command

**Given** a test-only provider credential configured in the test host's `wb.yaml` (one `credential_env` and one `credential_file` variant), and test images derived from a recipe-built image, each adding one of:
- that credential's value in a file, in `Cmd`, and in a label;
- that credential's value in a label, written with JSON `\u` escapes so the raw configuration bytes never contain it;
- a `.dsh/.credentials.yaml` that a later layer deletes, once by a plain whiteout and once by an opaque whiteout;
- an `ENV DEEPSEEK_API_KEY=…`;
- an `.npmrc` with `_authToken`;
- a file whose **name** is the test credential value, and a symlink whose target is;
- a label, an environment name and a file name that each look like a valid digest or version string;

**When** `wb agent image verify <id>` runs on each
**Then**:
- each reports `invalid`, exits `1` and writes no receipt;
- each finding names the variable or rule, and the layer digest or field;
- no output, JSON field, log or record contains the credential value or any fragment of it, nor any label, environment name or file name from the image, including the ones shaped like a digest or version;
- verifying with the credential file removed, or with a truncated `docker image save` stream, reports `invalid`;
- a build whose result fails verification prints no usable ID and removes the rejected image, when the build created it;
- a build with an unresolvable credential reports the credential finding, builds nothing and removes nothing;
- when an image of this recipe (tagged or untagged, carrying the recipe and contract labels) already exists, a build builds and removes nothing and reports `build.exists` with its ID; an image of another recipe does not stop it; an unreadable list reports `build.list-failed` and builds nothing; a rejected build whose ID was already on the engine (hidden from the label filter) is kept and reported as `build.kept-preexisting`;
- `--apply` with exactly one existing image verifies it and, if `current`, applies it without a build and reports it as reused; if it does not verify, or more than one exists, nothing is applied;
- a build that cannot take the engine's build lock builds and removes nothing and reports `build.lock-unavailable`; a second build waits for the first.

### AC: credential-change-revokes-a-receipt

**Requirements:** agent-container-image#req:verification-receipt, agent-container-image#req:admission-requires-receipt, agent-container-image#req:verify-command

**Given** a recipe-built image with a file holding a test value, verified `current` while no configured credential has that value
**When** a provider whose test credential has that value is added to `wb.yaml`, and then a contained `wb agent run` is attempted, and then `wb agent image verify` runs
**Then**:
- the run is refused at preflight with "stale: credentials changed, run verify", before a container reservation is written;
- verify reports `invalid` and the earlier passing receipt for that image no longer exists;
- the receipt file and the key file contain no credential value, and the key file is mode `0600`.

### AC: stale-missing-and-mismatched-images-are-refused

**Requirements:** agent-container-image#req:admission-requires-receipt, agent-container-image#req:recipe-change-flow, agent-container-image#req:contract-immutable-id, agent-container-image#req:contract-linux-platform, agent-container-image#req:verify-command

**Given**:
- a recipe-built image with a passing receipt written for a previous recipe digest;
- an ID copied from another host that this engine does not have;
- an amd64 image carrying an `arm64` platform label, on an arm64 engine;
- an image built from a previous recipe's pins, with no receipt;

**When** `wb agent image verify` runs, and a contained `wb agent run` is attempted, for each
**Then**:
- verify reports `stale`, `missing`, `invalid` and `invalid` respectively, each exiting `1`;
- every run is refused at preflight before a container is created, naming the next command;
- no worker starts.

### AC: isolated-client-blocks-docker-injection

**Requirements:** agent-container-image#req:isolated-docker-client, agent-container-image#req:safe-diagnostics

**Given** a user Docker configuration with an authenticated proxy (`http://user:<test secret>@proxy.invalid:3128`) and a `credHelpers` entry, and a test engine wrapper that adds an `HTTP_PROXY` variable to every created container
**When** `wb agent image build`, `wb agent image verify` and a contained `wb agent run` execute
**Then**:
- no build argument, image `Config.Env` entry or container variable carries the proxy from the client configuration;
- no credential helper is invoked;
- the variable the engine wrapper adds is detected after `create`, and the probe or run is refused, reporting the SHA-256 of the variable name and not the name, before any probe or worker command starts;
- the test secret appears in no output;
- given an image whose configuration defines a `HEALTHCHECK` that writes a marker file, the contained run's container has healthchecks disabled (`docker inspect` shows `Healthcheck.Test` of `["NONE"]`) and the marker is never written.

### AC: recipe-is-pinned-keyless-and-reproducible

**Requirements:** agent-container-image#req:recipe-pinned-inputs, agent-container-image#req:recipe-keyless-inputs, agent-container-image#req:recipe-digest, agent-container-image#req:recipe-reproducible, agent-container-image#req:contract-pinned-versions, agent-container-image#req:no-registry

**Given** the embedded recipe
**When** the unit tests run, and when the recipe is built twice on one host with the build cache pruned before each build
**Then**:
- the tests find the base image pinned by digest, the lockfile used with `--frozen-lockfile`, no credential-carrying `ARG`, `ENV`, secret or ssh mount, a build context of embedded files only, and no push or registry reference other than the base image digest;
- the recipe digest changes when any recipe file's path or content changes, including a rename that keeps the content;
- the two builds report the same recipe digest and the same `/opt` inventory digest in their receipts, even though their image IDs differ.

The unit tests prove the inventory calculation only (files outside `/opt` do
not move its digest). The real two-build comparison, on the final recipe with
the build cache pruned before each build, is recorded on
[#1122](https://github.com/sneat-dev/wb/issues/1122) with the recipe digest,
both image IDs, the inventory and manifest digests, the host architecture and
the date.

### AC: image-meets-the-runtime-contract

**Requirements:** agent-container-image#req:contract-pid1-watchdog, agent-container-image#req:contract-worker-identity, agent-container-image#req:contract-paths, agent-container-image#req:contract-path, agent-container-image#req:contract-no-volume, agent-container-image#req:verify-command

**Given** a recipe-built image, and test images that each break one rule:
- no `timeout -k`;
- an unreadable `/opt/agent/node_modules`;
- a worker-writable `/opt/wb-dsh-profile`;
- `dsh` off the fixed `PATH`, or at another version;
- a declared `VOLUME`;
- a `dsh --version` that never exits;

**When** `wb agent image verify` runs on each
**Then**:
- the recipe-built image is `current`, with the probe run as a UID that has no passwd entry, under `--network none` and a read-only root;
- each broken image is `invalid`, with a finding naming the rule;
- the hanging probe ends when the watchdog's lifetime expires, and the probe container also ends when verify is cancelled and its stdin closes;
- no probe container remains on any path.

### AC: docs-and-website-match-the-release

**Requirements:** agent-container-image#req:docs-page, agent-container-image#req:website-page, agent-container-image#req:why-is-documented, agent-container-image#req:command-surface

**Given** the release that ships #1122, with the website deployed
**When** a reader opens `https://sneat.dev/workbench/agent-containers/` and `https://sneat.work/bench/agent-containers/`, and follows the page and the `docs/` page on a clean host
**Then**:
- both addresses serve the page; the site's docs page links to it, and it and the wb `docs/` page link to each other;
- the four setup steps produce a `current` image and a completed contained run;
- every `wb` command on both pages parses against that release's command tree;
- both pages state the four differences, the anonymised example host and both limits, name no real fleet host, address, user or secret path, and neither claims the worker sees only one credential or that the scan proves an image secret-free;
- the README no longer says WB has no image-build steps;
- both leaves have capability rows and flag-matrix lines.

## Verification

The opt-in e2e `TestE2EVerifiedImageJourneyNeverRunsTheHostsDshNorTheImageHealthcheck`
(`WB_E2E_AGENT_IMAGE_JOURNEY=1`; it builds the full image, so the default e2e
tier skips it) runs a real build, verify, contained admission of an image whose
`HEALTHCHECK` writes a marker, and the contained run's setup probes: worker
home preparation, `dsh --version` (must report the pinned version) and the
composed `dsh --dump-config` with the run's own patch, checked by the same
verifier a run uses. A `dsh` sentinel first on the host `PATH` records nothing
throughout, and its positive control fires. The test stops before the model
call: that call needs a live `DEEPSEEK_API_KEY` and is a paid request, which
automated verification does not make; it is covered by the
`amd64-build-runs-a-real-task` criterion, run by the operator. The fixture
never tags, untags or removes an image it did not create: the healthcheck
child is committed from a container of the built image's ID under a unique
tag, so the built image itself is never tagged; cleanup removes only image IDs
that did not exist before the build, by ID, without `--force` and with
`--no-prune`, and removes the child with `--no-prune`, so no untagged parent
the user held is pruned with it. A cached
build that returns an image the engine already held leaves it in place: a
subtest exercises that case and the test asserts the image survives, and
`TestE2EBuiltImageCleanupLeavesAPreExistingImageAndRemovesOnlyANewOne` checks
the exact docker calls with a recording client in the default e2e tier. All
directories passed to the contained launch are canonical, so the test also
passes when the temporary directory resolves through a link (`/tmp` and
`/var` on macOS).

## Non-goals

- **A registry.** No image is published, pushed or pulled. No registry
  credential exists anywhere.
- **Other harnesses inside the container.** `codex`, `opencode` and
  `antigravity` stay host-only; the policy keeps refusing them when it is set.
- **Windows,** as a host or as a container platform. Also macOS containers and
  emulated cross-architecture builds.
- **Network isolation** of the container, and **sanitizing mounted content**
  (see the two limits above).
- **Byte-identical images** across builds or hosts.

## Open Questions

None open. Each question below was resolved by its recommended answer, under
the founder's standing pre-approval of recommended, reversible options
(recorded in this session on 2026-12-17). The founder may overturn any of them.

1. **Toolchains beyond the contract minimum:** Node.js, pnpm, Git and a pinned
   Go toolchain. No requirement needs a browser, so Playwright and its
   Chromium are not in the image (see Implementation Decision 8). *Example:* a
   contained `go test ./...` works; an Angular e2e check runs outside the
   container.
2. **Source of the `@deepseek-ai` packages:** the public npm registry, with no
   token. If the build shows a token is required, the build stops and the
   question goes back to the founder: a token is a new secret, and the
   BuildKit secret-mount fallback would amend REQ: recipe-keyless-inputs.
   Neither is pre-approved here.
3. **Writing the ID into `wb.yaml`:** `wb agent image build --apply` is added.
   After verification passes and the receipt is written, it rewrites only
   `agents.execution.image` in the user's `wb.yaml` and keeps a timestamped
   backup. Without the flag, the build only prints the line.

## Implementation Decisions

Choices made while building #1122, where the requirements left a detail open.
Each is reversible and covered by a test.

1. **`dsh` dependency overrides.** The recipe's `pnpm-workspace.yaml` pins the
   `@deepseek-ai/cordis*` packages to the versions the hand-built image ran
   (`cordis` 4.0.1, `cordis-plugin-hmr` 1.0.16, `-loader` 1.0.2, `-include` 1.0.6,
   `-group` 1.0.5) and sets `autoInstallPeers: true` and an `allowBuilds` list.
   Without them, `dsh` 0.1.1-rc.2 resolves newer `cordis` packages and exits with
   "user patch-layer watching requires the Cordis HMR service". The profile
   template also carries the hand-built image's `cordis.patch.yml`.
2. **One work directory per build.** The build context and the `--iidfile` live
   in one private directory removed after the build.
3. **Probe limits and identity.** The probe container runs with 1 GiB of memory
   and swap, one CPU, 64 PIDs, no network, a read-only root, a `/tmp` tmpfs and
   as UID:GID `61234:61234`, which has no `passwd` entry.
4. **`--apply` needs the key.** It rewrites `agents.execution.image` at its exact
   position in the file and refuses when the key is absent, rather than adding
   an `agents.execution` block with limits WB would have to choose.
5. **Receipt layout.** `~/.config/wb/linux-execution/image-receipts/<engine-id>/<image-hex>.json`
   (mode `0600`, directory `0700`), with `fingerprint.key` in
   `image-receipts/` (mode `0600`).
6. **Contained runs disable healthchecks.** `docker create` gets
   `--no-healthcheck`, and the container's inspected `Config.Healthcheck` must be
   `["NONE"]`. The container's real `Config.Env` is inspected after `create` and
   before any command starts, so an engine-injected variable refuses the run.
7. **Scan scope.** The scan reads every layer of `docker image save`, in order,
   decompressing gzip layers, and merges the `/opt` inventory with whiteout
   handling. A layer link that cannot be made in the private Docker
   configuration only leaves `buildx` unavailable, which build reports as
   `engine.buildkit-missing`.
8. **No Playwright.** The first recipe downloaded Playwright's Chromium during
   the build: an unpinned network fetch that no REQ requires and the largest
   layer. It was removed in the #1122 review round rather than pinned. Adding a
   browser back is a recipe change that needs a requirement first.
9. **Locks use existing paths.** Verify locks the engine's receipt directory
   and `--apply` locks `wb.yaml` itself (`flock`), so no new lock file or path
   is added to the approved layout.

---
*This document follows the https://specscore.org/feature-specification*
