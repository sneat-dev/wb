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
inherits everything that user can reach. On cup1ai, for example, the `ai` user is
in the `docker` and `sudo` groups and holds the fleet's provider keys in
`~/.config/secrets`. A native lane started there can read every one of those
keys, read the `gh` and `ssh` credentials in that home, start a privileged
container through the Docker socket (equivalent to root on the host), and write
anywhere the user can write. A prompt-injected task, or a model that misreads its
brief, has all of that within reach.

A `dsh` lane under `agents.execution` differs from a native lane in four ways:

| | Native `codex`/`opencode` lane | Contained `dsh` lane |
|---|---|---|
| Credentials | Every variable and file the host user can read | WB injects exactly one provider credential, by variable name. The worker can also read whatever the mounted worktree, Git common directory and scoped input directory contain |
| Host home, `~/.config/secrets`, `gh`/`ssh` credentials, Docker socket | Reachable | Not mounted |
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
- pnpm 12.29.0, and `dsh` 0.1.1-rc.2 installed with `pnpm install
  --frozen-lockfile` from a committed lockfile;
- Playwright 1.66.0 with Chromium only.

The recipe is keyless: no `ARG`, no secret or ssh mount, no `--build-arg`, and no
token. The `@deepseek-ai` packages come from the public npm registry. The
recipe digest is the SHA-256 of every recipe file (path and content), and a unit
test fails if a recipe file changes without the digest constant changing.

Builds are reproducible in their inputs, not byte for byte: two builds report the
same recipe digest and the same `/opt` inventory digest while their image IDs
differ.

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
image: sha256:f6b878dfdf10d80ddf842c6e1a4b168bda893a7f163c32e2b8a00fed1d4f4409
platform: linux/arm64
recipe: 76d324a5b507501f05180dbd7123118d9c609d193b45b40bb65b7139840baefd
contract: 1
applied: agents.execution.image updated (backup <wb.yaml>.bak-20261217T193142Z)
```

Progress goes to stderr, one line per recipe step; the raw build log, which can
include text from package install scripts, is never printed. `--apply` rewrites
only the `agents.execution.image` value, after copying `wb.yaml` to a
timestamped backup beside it; it needs an existing `agents.execution.image` key.

`wb agent image verify --json` reports one of four statuses and exits `0` only
for `current`:

| Status | Meaning | Exit |
|---|---|---|
| `current` | Every check passed; the receipt is written or refreshed | 0 |
| `stale` | A passing receipt exists for another recipe; run `wb agent image build` | 1 |
| `missing` | This host's engine does not have the image | 1 |
| `invalid` | A check failed; any earlier receipt is revoked | 1 |

```json
{
  "status": "current",
  "image_id": "sha256:f6b878dfdf10d80ddf842c6e1a4b168bda893a7f163c32e2b8a00fed1d4f4409",
  "platform": "linux/arm64",
  "recipe_digest": "76d324a5b507501f05180dbd7123118d9c609d193b45b40bb65b7139840baefd",
  "contract": "1",
  "inventory_digest": "29916fbd3b2bd113ce31c44b631d126069f1f9bad31f976c190c1ca5a30c81c0",
  "manifest_sha256": "f8b1afb6737f8ed4c4b9fbcd35ad91b6d81beb66e4cab26b37263ce7fada9293",
  "findings": []
}
```

Verify runs the checks on the image configuration, scans the saved layers, and
then starts one probe container: no network, a read-only root, `/tmp` as a tmpfs,
all capabilities dropped, no healthcheck, and a UID with no `passwd` entry. The
probe runs the prepare step and `dsh --version`, `node --version` and `git
--version`. It always ends with the watchdog or when verify is cancelled, and no
probe container is left behind.

### The isolated Docker client

Your Docker client configuration can add proxies and registry credentials to
builds and containers. Every Docker command `build` and `verify` run therefore
uses a private `DOCKER_CONFIG` whose only content is a link to the
`docker-buildx` plugin. The endpoint is resolved once from your Docker context.
Builds use the default builder only, with no `--build-arg`, `--secret` or
`--ssh`. After `create` and before any command starts in the container, WB
inspects the container's real `Config.Env`; a variable outside the recipe's
declared set (for example one an engine proxy added) refuses the probe or run,
and only the SHA-256 of the variable name is reported.

## The receipt

A passing verify writes a host-local receipt under
`~/.config/wb/linux-execution/image-receipts/<engine-id>/<image-hex>.json`
(mode `0600`, in a `0700` directory). It records the engine ID, the image ID,
the recipe digest and contract, the inventory digest, the WB revision and an
HMAC of the configured credentials keyed by a per-host `fingerprint.key`. It
holds no credential value.

A contained run is admitted only if the receipt's engine ID, image ID, recipe
digest and contract equal this binary's, the architecture matches both the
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

Verify resolves every provider credential named in `agents.providers`
(`credential_env`, `credential_file`) and looks for each exact value in the image
configuration JSON (including `\u`-escaped forms), in every layer's file names,
link targets and file contents, including layers whose content a later layer
deleted. It also refuses forbidden paths in any layer (`~/.dsh/.credentials*`,
`.git-credentials`, `.netrc`, `.ssh/id_*`, `.config/gh/hosts.yml`,
`.config/secrets/`, `.env` files in home-like directories, `.npmrc` with an
auth token and a Docker `config.json` with `auths`) and `ENV` names that look
like credentials. It fails closed: a configured credential that cannot be
resolved, or a save stream that cannot be read, is `invalid`.

This is a check for **known** values and **known** paths. It does not prove an
image is secret-free: a credential WB does not know about, a transformed value
(encoded, split or encrypted), or an unknown path is not found. The recipe, built
from pinned public inputs on your own host, is what keeps the image keyless.

Nothing the image controls is ever printed. Findings are fixed rule identifiers,
WB-configured credential names, layer digests and SHA-256 values WB computed.

## Setting up a host

1. Install `wb` and Docker with BuildKit (on Debian, the `docker-buildx`
   package).
2. Build the image: `wb agent image build`.
3. Configure `~/.config/wb/wb.yaml` (replace the image with the ID printed in
   step 2, or use `--apply` on a file that already has the `image` key):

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

4. Verify: `wb agent image verify` (expect `current`), then run a task:

   ```sh
   wb agent run --task-type coding --task "<a small real change>" --wait
   wb agent status <run-id> --json
   ```

An image ID is meaningful only on the host that built it; run these steps on
every host.

## When the recipe changes

A new `wb` release can carry a new recipe. The old image and its receipt then no
longer match: `wb agent image verify` reports `stale` and a contained run is
refused with the message `run: wb agent image build`. Run `wb agent image build
--apply`, then `wb agent image verify`. Old images are not removed for you;
remove them with `docker image rm <id>` when you no longer need them.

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
  platform rule, `pin.*` a version that differs from this binary's, `probe.*` a
  probe step, `save.*` an unreadable image.
- **A credential finding.** `credential.exact-value`, `path.*` or
  `env.credential-name`. The finding names the configured credential (for
  example `deepseek-official/DEEPSEEK_API_KEY`) and a layer digest, never the
  value. Rebuild with `wb agent image build` from the recipe, and rotate the
  credential if it could have been exposed.
- **An unexpected container variable.** `container.env-unexpected`: the engine
  or a proxy adds an environment variable to every container. Remove that setting
  from the engine; only the SHA-256 of the name is shown.
- **The host `dsh` collision.** A different program named `dsh` (Debian's
  "Distributed Shell") may be on the host `PATH`. A contained run never resolves
  `dsh` from the host `PATH`, so the collision affects only uncontained use.
- **The prepare step fails.** `probe.prepare`, `probe.tools` or
  `probe.watchdog`: the profile tree or `dsh` is missing from the image, or
  `timeout -k` is unavailable. Use an image built by `wb agent image build`.
