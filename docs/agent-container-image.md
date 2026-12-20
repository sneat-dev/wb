# The agent container image

`wb agent image build` builds the container image that contained agent lanes run
in, and `wb agent image verify` checks it. Each host builds its own image from a
recipe embedded in the `wb` binary. Nothing is pushed, nothing is pulled from a
registry other than the pinned public base image, and no registry credential
exists anywhere.

The website has the short version of this page:
[sneat.dev/workbench/agent-containers](https://sneat.dev/workbench/agent-containers/).

## Why a lane runs in a container

A native `codex` or `opencode` lane is a host process. It runs as your user and
inherits everything that user can reach. Take, for example, a shared build host
where the agent user is in the `docker` group and keeps provider key files in its
home directory. A native lane started there can read every one of those keys, read the `gh` and `ssh` credentials in that home, start a privileged
container through the Docker socket (equivalent to root on the host), and write
anywhere the user can write. A prompt-injected task, or a model that misreads its
brief, has all of that within reach.

A `dsh` lane under `agents.execution` differs from a native lane in four ways:

| | Native `codex`/`opencode` lane | Contained `dsh` lane |
|---|---|---|
| Credentials | Every variable and file the host user can read | WB injects exactly one provider credential, by variable name. The worker can also read whatever the mounted worktree, Git common directory and scoped input directory contain |
| Host home and the key files in it, `gh`/`ssh` credentials, Docker socket | Reachable | Not mounted |
| Where it can write on the host | Anywhere the user can write | Only the worktree. The Git common directory and the scoped input directory are read-only |
| Resource limits | None beyond the operating system's | Memory, swap, CPUs and PIDs are kernel cgroup limits, and WB reads them back and checks them before the worker starts |

Two limits are stated, not hidden:

- **Mounted content is readable.** WB does not sanitize the worktree or the Git
  common directory. A credential committed to the worktree, or one embedded in
  `.git/config` (for example a token in a remote URL), is visible to the worker.
- **The container is not network-isolated**, because the harness must reach its
  model provider. Anything the worker can read can therefore be sent elsewhere.

What containment protects is everything not mounted: the other keys, the host
home and identity, the Docker socket, and every path outside the worktree.

## The image contract

An image is admitted only if it meets all of these. `wb agent image verify`
checks each one.

- **Platform.** `linux/arm64` or `linux/amd64`, and the image's real architecture
  (not a label) equals the engine's.
- **Identity.** The image is named by its immutable `sha256:` ID, never a tag.
- **PID 1.** WB overrides the entrypoint, user and command on every run. The
  container's PID 1 is a watchdog that ends the container when its lifetime
  expires or its stdin closes. The image therefore needs `/bin/sh` and a
  `timeout` that supports `-k`.
- **Worker identity.** The worker runs as an unprivileged UID:GID with no
  `passwd` entry. `/tmp` is mode `1777`.
- **Paths.** `/opt/wb-dsh-profile` (the composed `dsh` profile: `package.json`,
  `pnpm-workspace.yaml`, `cordis.yml` and a `node_modules` link to
  `/opt/agent/node_modules`) and `/opt/agent/node_modules` exist, are owned by
  root, are not writable by group or others and are readable by the worker.
- **`PATH`.** `dsh`, Node and coreutils resolve on the fixed worker `PATH`
  (`/tmp/wb-bin:/opt/agent:/opt/agent/node_modules/.bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`).
  WB never resolves `dsh` from the host `PATH`.
- **No `VOLUME`.** Anonymous volumes are refused.
- **No known credential.** See [what the scan proves](#what-the-credential-scan-does-and-does-not-prove).
- **Labels.** `dev.wb.agents.image.contract`, `dev.wb.agents.image.recipe`,
  `org.opencontainers.image.source` and `org.opencontainers.image.revision`.
  Labels are informative only: admission decides on the receipt, never on a
  label.
- **Pinned versions.** The manifest at `/opt/wb-image/manifest.json` records the
  recipe digest and the base image, Debian snapshot, Node.js, pnpm, `dsh`, Git
  and Go versions; verify compares each with the pins in this binary.

## The recipe

The recipe lives in [`images/agent/`](../images/agent) and is embedded in the
`wb` binary (`images/agent/embed.go`), so a host with only an installed `wb` can
build the image and the image always matches the binary that will admit it. The
build context is materialized from the embedded files into a fresh private
directory and contains nothing else.

Everything is pinned:

- the base image `node:24.22.1-bookworm-slim` by its multi-platform index digest;
- Debian packages from the `snapshot.debian.org` snapshot `20261027T000000Z`,
  with `git`, `ca-certificates` and `curl` at exact versions;
- Go 1.27.3 from go.dev, checked against `images/agent/go.sha256`;
- pnpm 12.29.0 from its registry tarball, checked against a pinned SHA-256;
- `dsh` 0.1.1-rc.2 installed with `pnpm install --frozen-lockfile` from a
  committed lockfile, with copy import (so `/opt` holds no hard links) and the
  package store removed afterwards.

The image carries no browser: no requirement needs one, so Playwright is not in
the recipe.

The recipe is keyless: no `ARG`, no secret or ssh mount, no `--build-arg`, and no
token. The `@deepseek-ai` packages come from the public npm registry. The
recipe digest is the SHA-256 of every recipe file (path and content), and a unit
test fails if a recipe file changes without the digest constant changing.

Builds are reproducible in their `/opt` inventory: two builds of one recipe
digest on the same platform report the same recipe digest and inventory digest
(the inventory records the architecture). The image ID is not
guaranteed: with a warm cache a rebuild of the same recipe at the same WB
revision typically gives the same ID, but a different revision (recorded in a
label), an empty cache or another image store can give another one.

## Build and verify

```sh
wb agent image build            # build for this engine's native platform, verify, print the ID
wb agent image build --apply    # also write the ID to agents.execution.image in wb.yaml
wb agent image verify           # verify the image wb.yaml names
wb agent image verify sha256:<64 hex>
```

`build` accepts `--apply`, `--format text|json` and `--json`; `verify` accepts
`--format` and `--json`. Neither takes any other flag.

Real output of `wb agent image build --apply` on a linux/arm64 Docker Engine:

```text
image: sha256:c2ce62d68c2b9bf2980c0aa20374d37fd26897dcb25f0a3c6973d527aadf86ce
platform: linux/arm64
recipe: e082785c0fd8ab77732937da4cf0df400ebb74a68e0d9f960d74fea26a314bd9
contract: 1
applied: agents.execution.image updated (backup <wb.yaml>.bak-20261218T140102Z-3668107782)
```

There is one image per recipe per engine, counting the images that carry the
recipe's `dev.wb.agents.image.recipe` and contract labels; an image built by
hand without them is not discovered. The credential and BuildKit checks run
first, so a missing credential stops the build before any reuse: it neither
verifies nor revokes an existing image. When a labelled image is already on the
engine, `build` builds nothing and removes nothing: it reports `build.exists`
with the ID and exits 1.

```text
not built: build.exists
existing image: sha256:c2ce62d6…
to rebuild, remove it first: docker image rm sha256:c2ce62d6…
```

To rebuild, remove the image first. A tagged image needs `docker image rm` once
per tag, or `-f`; a `docker commit` child inherits the label and shows as a
second image, and removing its parent needs the child removed first.
`build --apply` with exactly one existing image does not rebuild: it verifies
that image and, if it passes, writes its ID to `wb.yaml` (`reused: …` in the
output, exit 0). If it does not verify, nothing is applied and the findings and
the remove hint are printed; the failed verification revokes its receipt, so
admission refuses it until `wb agent image verify` passes. With two or more
existing images `--apply` applies nothing and lists them. If an image list cannot
be read the build stops with `build.list-failed`.

Before it builds, the build also records every image ID on the engine, because
the label filter can skip an image the engine failed to read. A build that fails
verification removes the image it built, by ID, only when that ID was not in the
record; otherwise it keeps it (`build.kept-preexisting`, `rejected image
removed: false`, with the remove hint) and the failed verification still
revokes its receipt. A build whose provider credential cannot be resolved stops
before building and prints only the credential finding:

```text
not built: credential.unresolved provider=deepseek-official
```

and a rejected image the build created is removed:

```text
not built: verify.invalid, container.healthcheck-enabled
rejected image removed: true
```

Builds by one WB home on one engine run one at a time; a build that cannot take
that lock builds and removes nothing (`build.lock-unavailable`). The lock lives
under the WB home, so two WB homes (HOME directories, for example another user,
sudo, or a sandboxed harness) building the same recipe at the same moment on one
engine are not serialized; a collision also needs the same WB revision. Image
discovery is engine-wide, so an image another home built gives `build.exists`
and `--apply` reuses it; only the lock and the receipts are per home. The
consequence of a collision: one home's rejected build can remove an
identical-ID image the other home built and applied at the same moment, leaving
that home's `wb.yaml` pointing at a missing image (`wb agent image build
--apply` repairs it; the rebuilt ID may differ).

Progress goes to stderr, one line per recipe step; the raw build log, which can
include text from package install scripts, is never printed. `--apply` rewrites
only the `agents.execution.image` value, after copying `wb.yaml` to a uniquely
named, timestamped backup beside it. It needs an existing
`agents.execution.image` key, holds a lock on `wb.yaml` while it applies, and
refuses (changing nothing) if `wb.yaml` was edited in the meantime.

`wb agent image verify --json` reports one of four statuses and exits `0` only
for `current`:

| Status | Meaning | Exit |
|---|---|---|
| `current` | Every check passed; the receipt is written or refreshed | 0 |
| `stale` | A passing receipt exists for another recipe; run `wb agent image build` | 1 |
| `missing` | This host's engine does not have the image | 1 |
| `invalid` | A check failed, or verify could not finish; any earlier receipt is revoked | 1 |

A failure inside verify itself, such as an unreadable receipt directory, is
`invalid` with a fixed finding, never a usage error.

```json
{
  "status": "current",
  "image_id": "sha256:189b80e7fd3e47c8b1d761989d5d573af0e9d24e1b9d5267e7d112cf6d620654",
  "platform": "linux/arm64",
  "recipe_digest": "e082785c0fd8ab77732937da4cf0df400ebb74a68e0d9f960d74fea26a314bd9",
  "contract": "1",
  "inventory_digest": "bef51a214afe3fe3d48040b5124f3be00cb4e9c32dd19dbee01713ebe7c07b35",
  "manifest_sha256": "a940dc13da6d6b19cd00ceaed81957dbb7eb949e05f7621f18330b53a3e4f590",
  "findings": []
}
```

A second build of the same recipe with an empty cache got another image ID
(`sha256:84dc1e5f…`) and the same `inventory_digest` and `manifest_sha256`.

Verify runs the checks on the image configuration, scans the saved layers, and
then starts one probe container: no network, a read-only root, `/tmp` as a tmpfs,
all capabilities dropped, no healthcheck, and a UID with no `passwd` entry. The
probe runs the prepare step and `dsh --version`, `node --version` and `git
--version`. It always ends with the watchdog or when verify is cancelled, and no
probe container is left behind.

### The isolated Docker client

Your Docker client configuration can add proxies and registry credentials to
builds and containers. Every Docker command `build`, `verify` and a contained
run issue therefore uses a private `DOCKER_CONFIG` with no `config.json` (only a
link to the `docker-buildx` plugin and the endpoint material below), an empty
private `HOME`, and a `PATH` that holds only the `docker` client, so no
credential helper (`osxkeychain`, `desktop`, `pass`, `secretservice`) can be
found or run. Which engine to use is asked of your own Docker client once
(`docker context inspect` with your environment), so Docker's own precedence
between `DOCKER_HOST` and `DOCKER_CONTEXT` decides. WB does not rebuild your TLS
settings: for a named context exactly its `meta.json` and its docker
`ca.pem`, `cert.pem` and `key.pem` are copied into the private configuration
and the context is selected by name (any other file in the context store is
left behind and named in a notice), and the default context keeps your
`DOCKER_HOST` endpoint and your `DOCKER_TLS`, `DOCKER_TLS_VERIFY` and
`DOCKER_CERT_PATH` unchanged, with your default `ca.pem`, `cert.pem` and
`key.pem` copied only when TLS is on and `DOCKER_CERT_PATH` is unset. Docker itself then applies TLS and
`SkipTLSVerify`. Builds use the default builder only, with no `--build-arg`,
`--secret` or `--ssh`.

After `create` and before PID 1 starts, WB re-reads the engine ID and inspects
the created container: it must be the engine admission checked
(`engine.changed`), the container must run the admitted image ID
(`container.image-mismatch`), its healthcheck must be disabled
(`container.healthcheck-enabled`), and its real `Config.Env` must hold only the
recipe's declared names (`container.env-unexpected`, reported by the SHA-256 of
the name, for example one an engine proxy added). A refusal starts nothing.

## The receipt

A passing verify writes a host-local receipt under
`~/.config/wb/linux-execution/image-receipts/<engine-id>/<image-hex>.json`
(mode `0600`, in a `0700` directory). It records the engine ID, the image ID,
the recipe digest and contract, the inventory digest, the WB revision and an
HMAC of the configured credentials keyed by a per-host `fingerprint.key`. It
holds no credential value.

The receipt directory, each receipt and the key must be yours, private (no group
or other access) and not symlinks; anything else is refused, never repaired.
The key is created once, on first use, and never overwritten.

A contained run is admitted only if the receipt is complete and records exactly
this engine's ID, the image ID and `Os` `linux`, its recipe digest and contract
equal this binary's, the architecture matches both the
engine's and the image's real architecture, and the credential fingerprint
matches the current credentials. Otherwise the run is refused at preflight,
before a container is created, and the message names the next command. If you
change a configured credential, the receipt goes stale ("stale: credentials
changed, run verify"), because the scan compared the old values.

That is why a hand-built image, such as one made with `docker commit`, cannot
run: it has no receipt. Run `wb agent image verify <image>` to give it one. It
must pass every check above; an image whose contents cannot be vouched for is
better rebuilt with `wb agent image build`.

## What the credential scan does and does not prove

Verify resolves the credential of every provider WB knows: the built-in
providers overlaid with `agents.providers`. Every credential that resolves is
looked for. Only the provider a contained `dsh` run uses must resolve, or
verify fails closed with `credential.unresolved provider=<name>`; any other
provider, for example the one a `codex` profile uses, is skipped when its
credential is not available, so it never blocks contained runs. It looks for each
exact value in the image
configuration JSON (including `\u`-escaped forms), in every layer's file names,
link targets and file contents, including layers whose content a later layer
deleted. It also refuses forbidden paths in any layer (`~/.dsh/.credentials*`,
`.git-credentials`, `.netrc`, `.ssh/id_*`, `.config/gh/hosts.yml`,
`.config/secrets/`, `.env` files in home-like directories, `.npmrc` with an
auth token and a Docker `config.json` with `auths`) and `ENV` names that look
like credentials. It fails closed: the contained run's credential that cannot be
resolved, or a save stream that cannot be read, is `invalid`.

This is a check for **known** values and **known** paths. It does not prove an
image is secret-free: a credential WB does not know about, a transformed value
(encoded, split or encrypted), or an unknown path is not found. The recipe, built
from pinned public inputs on your own host, is what keeps the image keyless.

Nothing the image controls is ever printed. Findings are fixed rule identifiers,
WB-configured credential names, layer digests and SHA-256 values WB computed.

## Setting up a host

1. **Prerequisites.** Install `wb`, a Docker Engine for `linux/arm64` or
   `linux/amd64`, and BuildKit (on Debian, the `docker-buildx` package; on macOS
   the `docker-buildx` plugin in `~/.docker/cli-plugins`). `docker info` must
   work for your user.
2. **Export the provider credential** in the shell you will build, verify and
   run from, for example `export DEEPSEEK_API_KEY=…`. Build and verify fail
   closed without the credential a contained `dsh` run uses (the build then
   reports `credential.unresolved provider=deepseek-official` before it builds
   anything, so no image is built or removed), and admission refuses a run with the same provider named.
3. **Configure the provider, profile and task type** in
   `~/.config/wb/wb.yaml`:

   ```yaml
   agents:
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

4. **Build:** `wb agent image build`. It prints the `image:` line.
5. **Add `agents.execution`** with that ID:

   ```yaml
     execution:
       mode: linux-container
       image: sha256:<ID printed by this host's wb agent image build>
       memory_bytes: 8589934592
       memory_swap_bytes: 8589934592
       cpu_count: 2
       pids_limit: 128
       max_parallel: 1
   ```

   Later builds can write the ID for you with `wb agent image build --apply`,
   which only replaces an existing `agents.execution.image` value; it never adds
   the block.
6. **Verify:** `wb agent image verify` (expect `status: current`).
7. **Run a task.** From an agent harness or any other non-interactive shell,
   register the session first: creating a worktree for a run needs a live
   registered session.

   ```sh
   wb session register --pid $PPID --runtime <harness> --model <model>
   wb agent run --task-type coding --new-worktree <name> --task "<a small real change>" --wait
   wb agent status <run-id> --json
   ```

   The worker can write only to its worktree; the Git common directory and the
   scoped input directory are mounted read-only.

An image ID is meaningful only on the host that built it; run these steps on
every host. If you later change a credential, run `wb agent image verify` again
before the next contained run.

## When the recipe changes

A new `wb` release can carry a new recipe. The old image and its receipt then no
longer match: `wb agent image verify` reports `stale` and a contained run is
refused with the message `run: wb agent image build`. Run `wb agent image build
--apply`, then `wb agent image verify`. An image of the old recipe does not
block the new build, and it is not removed for you; remove it with `docker image rm <id>` when you no longer need it.

## Troubleshooting

- **Docker unavailable.** `engine.unavailable`: the Docker CLI is not on `PATH`,
  the daemon is down or the selected context uses an endpoint other than `unix://`
  or `tcp://`. Start the engine or select a usable context.
- **BuildKit missing.** `engine.buildkit-missing`: install Debian's
  `docker-buildx` package (or place the `docker-buildx` plugin in
  `~/.docker/cli-plugins`).
- **`missing`.** The engine does not have the ID. IDs do not travel between
  hosts; run `wb agent image build` here.
- **`stale`.** See [When the recipe changes](#when-the-recipe-changes).
- **`invalid`.** Read the finding rule IDs: `contract.*` names a contract path or
  platform rule (`contract.tmp`: `/tmp` is not a `1777` directory;
  `contract.paths-hardlink`: a hard link under a contract path), `pin.*` a
  version that differs from this binary's, `probe.*` a probe step, `save.*` an
  unreadable image, `container.*` a created probe container that was refused
  before it started, `engine.*` the engine (`engine.changed`: it changed during
  verify), and `receipt.*` WB's own receipt state (`receipt.root`,
  `receipt.lock`, `receipt.read`, `receipt.key`, `receipt.write`; fix the
  ownership or mode the message names). `receipt.revoke-impossible` and
  `receipt.revoke-failed` mean an earlier receipt could not be removed; run
  verify again once the engine is reachable.
- **A credential finding.** `credential.exact-value`, `path.*` or
  `env.credential-name`. The finding names the configured credential (for
  example `deepseek-official/DEEPSEEK_API_KEY`) and a layer digest, never the
  value. Rebuild with `wb agent image build` from the recipe, and rotate the
  credential if it could have been exposed.
- **A credential that cannot be resolved.** `credential.unresolved
  provider=<name>`: export that provider's credential in the shell you verify
  and run from. `credential.undeclared provider=<name>`: a `dsh` profile uses
  that provider (a profile without `provider:` uses `deepseek-official`), but
  `agents.providers` does not declare it; add it as in setup step 3.
  `credential.config`: `wb.yaml` cannot be read; fix it first.
- **An unexpected container variable.** `container.env-unexpected`: the engine
  or a proxy adds an environment variable to every container. Remove that setting
  from the engine; only the SHA-256 of the name is shown.
- **The host `dsh` collision.** A different program named `dsh` (Debian's
  "Distributed Shell") may be on the host `PATH`. A contained run never resolves
  `dsh` from the host `PATH`, so the collision affects only uncontained use.
- **The prepare step fails.** `probe.prepare`, `probe.tools` or
  `probe.watchdog`: the profile tree or `dsh` is missing from the image, or
  `timeout -k` is unavailable. Use an image built by `wb agent image build`.
