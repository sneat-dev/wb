# Sneat Cockpit architecture

Sneat Cockpit is a development control centre. The Workbench daemon serves its owner-capable local edition under `/cockpit/`. It is an Angular
single-page application in `cockpit/web`, embedded in the `wb` binary (`cockpit/web/embed.go`,
from the production build in `cockpit/web/dist`). This page is the durable description of
how it is put together. The behaviour is specified in
[`cockpit`](../spec/features/cockpit/README.md) and
[`cockpit-views`](../spec/features/cockpit-views/README.md); the building blocks have their
own READMEs (`cockpit/web/libs/fleet-data/README.md`, `libs/ui/README.md`,
`libs/ui/README.control.md`).

## Hosted and local Cockpit

[Sneat Cockpit](https://cockpit.sneat.dev/) is the signed-in, hosted application.
It shares the Sneat account system. The application and deployment configuration
live in `sneat-co/desk`. Its marketing site and [connection guide](https://sneat.dev/cockpit/docs/)
are separate from both the app and the daemon.

To connect a machine, install [Sneat Workbench](https://sneat.dev/workbench/),
run `wb cockpit connect`, then sign in and approve the displayed code in the browser.
Run `wb daemon start` if the daemon is stopped. Check the connection with
`wb cockpit status` and publish a snapshot immediately with `wb cockpit push`.
The daemon publishes over outbound HTTPS. The default `repositories` level
keeps task, branch and worktree names private. The CLI's `--detail full` option
changes which metadata the machine shares. For command details, see the
[connection reference](../ai/skills/wb-fleet/references/desk.md).

`wb cockpit --hosted` opens the hosted application without starting the
daemon. `wb cockpit` starts or reuses the local daemon and opens its
`/cockpit/` UI with a single-use login code and session key. Local owner
actions and repository-content reads stay in that session. The routes and
data flow below describe this local application.

### Compatibility

`wb desk` and its five existing command leaves remain available. The wire
protocol (`/v0/desk/*`, JSON property names and protocol versions), `desk:`
section in `wb.yaml`, persisted credentials, task keys and published
`@sneat/dev-desk-*` packages keep their established identifiers. Existing
machines retain their configured server URL, including self-hosted origins.
An existing machine credential with no explicit `desk.url` keeps its original
`https://desk.sneat.dev` origin. New connections default to `https://cockpit.sneat.dev`.
The hosted service must continue accepting machine requests directly at the
old origin during migration. The daemon refuses to forward credentials
through redirects. To explicitly change a connected machine's origin, use
`wb cockpit connect --desk https://cockpit.sneat.dev` and approve it there.

The canonical cloud application receives data through the machine's outbound
connection. Opening it does not grant loopback API access. An operator who
explicitly configures `cockpit.hosted_url` for their own hosted UI retains
the existing anonymous, metadata-only CORS allowance.

## Pages and routes

| Tab (key after `g`) | Route | Detail route |
|---|---|---|
| Home (`h`) | `/` (`/dashboard` is an alias) | none |
| Tasks (`t`) | `/tasks`, `/tasks/new` (the "New task" form) | `/tasks/detail?task=<name>` |
| Repositories (`r`) | `/repositories` | `/repositories/<host>/<owner>/<name>` (`-` for no host), `/repositories/<id>` |
| Worktrees (`w`) | `/worktrees` | `/worktrees/<id>` |
| Agents (`a`) | `/agents` | `/agents/<id>` |
| Machines (`m`) | `/machines` | `/machines/<id>` |

Every list is state in the address: `q` (the filter), `sort` and `dir`, `machine`, `chips`
and `sel` (the row whose side panel is open). A detail route renders the same component as
the panel. The Home tab badge counts the tasks in "Needs you" and links to Tasks with the
chip `needs-you`; the Agents badge counts running agents and links to Agents with the chip
`running`.

The Agents page links to a Session usage table below the live agent list. For an
owner session it groups locally stored WB-dispatched runs by calling session and
repository, with the recorded session name above its ID, outcomes, duration,
observed input/output tokens, and estimated cost. Missing token or cost reports
are shown as unavailable, and older runs without a caller ID remain explicitly
unattributed. The table can be searched by session name, ID, or repository.

## Data flow

```
wb daemon  --GET /api/v1/cockpit/fleet (ETag, gzip)-->  FleetStore  -->  FleetModel  -->  pages
           --GET /api/v1/cockpit/session----------->   (signals)       (memoised          (lists, panels,
           --GET /api/v1/cockpit/agent-session-stats?days=30 (owner only)
           --GET /api/v1/cockpit/branches?repository=   per document)   derivations)       Home sections)
           --GET /api/v1/cockpit/machine-metrics?machine=
```

- The **fleet document** (schema version 2) holds machines, repositories, worktrees, pull
  requests and agents, local and cached or live-remote, and no branches or metrics. The store
  re-reads it with `If-None-Match`; an identical body keeps the document object, so nothing
  downstream recomputes. A document of another schema version is not shown: the page says
  whether to update `wb` or reload.
- **Branches** are read lazily per repository, **machine metrics** every 10 seconds only while
  a page that shows them exists (`MetricsPoller`), a **README** only for an owner session.
- **Session usage** includes only WB-dispatched agent runs recorded by this
  machine. The owner can select the last 7, 30 (default), or 90 days on the
  Agents page; the API applies the window before summarizing. It is not part of
  fleet exports or anonymous metadata, and its response is marked `no-store`.
- `FleetModel` (in `@sneat/dev-desk-fleet-data`) derives merged repositories, tasks with their state,
  "Needs you", "Ready to land", cleanup counts and fleet health once per document. Pages never
  re-derive them.
- Inventory views are read-only. **Copy command** puts the command on the
  clipboard. Owners can submit typed operations from **Review and resolve**.

## Review and resolve selected work

In a local owner session, open Tasks, choose **Review and resolve**, select the
exact local worktrees, branches or pull requests and preview the action. Select
a connected action worker before submitting. Read-only review captures the
current commit at admission. The worker inspects that Git object and any
uncommitted content present in the checkout when it runs. Review findings
and subsequent dispositions are separate decisions. For a guarded disposition,
the server verifies the preview and the worker checks the approved target again.
Refresh an expired preview or a target that has changed.

A worker running a review needs a configured Codex execution profile. Use
`wb agent profiles` on that machine to see the available profiles. Set
`agents.task_types.cockpit-review.profile` in its `wb.yaml` to an existing
Codex profile with a supported provider and its credential configured, or
use the configured default profile. The agent runs with a read-only sandbox.
The browser never receives provider credentials. See the [execution profile
reference](../ai/skills/wb-agent/references/profiles.md).

Each item has an operation ID and a worker. Reopening Tasks shows the durable
queue state, progress, and terminal review or disposition outcome. A refused
admission can be retried after correcting its cause. Retry an unconfirmed
submission in the open panel to reuse the original worker and per-item key.
For a guarded action, replay also needs the original session and preview. If
the preview has been evicted or the daemon has restarted, check the durable
worker progress before preparing another action.

## Trust rule

Anonymous-local readers get only the closed list of metadata in the `cockpit` Feature: no
file content, paths, environment values, command lines or free-text error output, in any
response. An owner session (`wb cockpit` mints a single-use login code and a session key: the cookie the code
is exchanged for, plus the key the page sends in `X-Wb-Cockpit-Session-Key`, because the cookie alone
reaches every server on the loopback host) adds `repo.content.read`
and the session response's `machine_routes` (the `host`, `user` and `wb_path` of
`session_move.targets.<machine>.ssh`, for copied `ssh ...` commands). The application:

- uses `machine_routes` only when the session's principal is `owner` (`ownerRoutes` in
  `fleet-view.ts`), whatever a response carried;
- asks the README route only with `repo.content.read`, and the action registry only with an
  action capability;
- shows no action it cannot run, not even disabled, and offers one affordance: the session chip
  reading "Sign in as owner: run `wb cockpit`".

`owner-gating.spec.ts` (every page) and `anonymous.e2e.ts` (every route, in the built
application) prove it. A new field or route also extends `internal/cockpit/fleet/sentinel_test.go`.

## Transports and cadence

| What | How | Cadence |
|---|---|---|
| This machine's fleet | the daemon's snapshotter | `cockpit.refresh_interval` (default 1 minute) |
| Another machine, live | its daemon's hub export route (HTTP); `wb cockpit export` over SSH is the fallback when HTTP is absent or fails | at each refresh while a reader on this machine read the fleet in the last 5 minutes (over SSH: an owner session only), otherwise a keepalive every max(15 min, interval); never more than one login per 30 s per machine; a failing machine backs off to at most 5 minutes, a refused SSH login to at most 1 hour |
| Another machine, metrics only | the same, metrics only | every 30 seconds while a reader on this machine asked in the last minute (over SSH: an owner session only) |
| Another machine, cached | the snapshot it published to the remote store | `remote.publish.interval` (minimum 5 minutes; unset means by hand only) |
| This machine's metrics | the daemon's sampler (`/proc` on Linux, sysctl and gopsutil on macOS) | every 10 seconds, 360 samples, in memory |
| Pull requests | GitHub, for this machine's open pull requests | `cockpit.pull_request_limit` per pass, `cockpit.pull_request_hourly_budget` per rolling hour |

Who raises the cadence. An SSH export is a login with your own key, so only an owner session
(`wb cockpit`) is demand for it. A reader counts at all only on a loopback `Host` with the Cockpit
page's own origin or none: the hosted page, a foreign origin, a proxied request and the export
verb's own read (`X-Wb-Cockpit-Export`) never do. Connections an hour to one machine at the default
1 minute interval:

| Reader | HTTP requests (HTTP route answers) | SSH logins (machine read over SSH) |
|---|---|---|
| nobody, the hosted page, the export verb | 4 | 4 |
| anonymous reader on this machine, fleet | 60 | 4 |
| the same, with the Machines page's metrics | 120 | 4 |
| owner session, fleet | 60 | 60 |
| owner session, with the Machines page's metrics | 120 | 120 |
| a machine whose SSH login is refused | every 5 minutes | 1 |

A machine with both routes has no SSH login while HTTP answers. Without an owner session a machine
that is read over SSH alone, or whose HTTP route is failing, is shown from its last keepalive read,
up to 15 minutes old, with its age.

A live read replaces the cached entries of a machine while it is fresh; a failed read shows
the typed `remote_error` of that machine (never the remote's text) and the cached entries stay,
marked with their age. A machine's `export_dropped` and `agents_truncated` say what its export
or this daemon's caps left out. This machine's own failed periodic publish is `publish_error`
(`collect_failed`, `store_unavailable`, `publish_failed`, `optional_fields_dropped`), shown in
"Fleet health" and on its Machines row and panel with the command that fixes it.

### Configuration

| Key (`wb.yaml`) | Meaning |
|---|---|
| `cockpit.hosted_url`, `cockpit.code_browser_url` | the hosted Cockpit origin, and the code browser the links point to |
| `cockpit.anonymous_metadata` | `false`: no anonymous reader and no transport gets a machine's metadata |
| `cockpit.refresh_interval` | snapshot refresh interval (default `1m`) |
| `cockpit.pull_request_limit` | most pull requests observed per pass (default 10, at most 200) |
| `cockpit.pull_request_hourly_budget` | most observations per rolling hour (default 120, between 10 and 400) |
| `cockpit.remote_http` | `false`: read no machine over HTTP |
| `cockpit.remote_ssh` | `false`: read no machine over SSH (the fallback for a machine with no HTTP route) |
| `session_move.targets.<machine>.http` | `url` and `token_file` of that machine's hub: its live Cockpit export |
| `session_move.targets.<machine>.ssh` | `host` and `wb_path` of that machine: the SSH route, and the host of copied commands |
| `remote.publish.interval`, `.agents`, `.metrics` | opt-in periodic publish, and whether it carries this machine's agents and latest sample |

`wb cockpit export --format json [--metrics-only]` prints this machine's metadata envelope from
its running daemon as the anonymous-local reader; it never starts a daemon.

## Budgets

The build (`pnpm build` in `cockpit/web`, `tools/finish-build.mjs`) measures the first-page
JavaScript of every lazy page route the same way, raw bytes over JavaScript only: the scripts
the entry document loads with what they import statically, plus the route's own page chunks.
Home may take 350 kB, every other route 500 kB. The table is printed at the end of the build and
the build fails when a route is over. Chart.js and the other lazy chunks are not part of it; nothing
heavy belongs on Home's path. Layout shift from skeleton to data stays under 0.01 on every route.

## Tests

`pnpm test` (component-spec check plus Vitest with thresholds of 100 for statements, branches,
functions and lines), `pnpm lint`, `pnpm test:e2e` (stubbed Playwright: every page's journey,
the anonymous-route and count-link audits, an axe run over every route in both themes, keyboard,
phone and layout-shift checks). `pnpm test:journey` is the real-daemon journey and runs only on
Linux under GitHub Actions (`.github/workflows/cockpit-web.yml`): on macOS the daemon is one
fixed launchd label per user, so a test daemon would stop the developer's own. Its page steps are
in `apps/cockpit-e2e/src/journey/steps.ts`, which the stubbed suite also runs against answers
shaped like the daemon's.

## How to add a page

1. Add the route to `apps/cockpit/src/app/app.routes.ts` as a lazy `page(...)`, and, for a tab,
   to `PAGE_LINKS` in `nav.ts` with its `g` key. The build measures the route's budget from that
   table; nothing else lists routes.
2. Build the page from `@sneat/dev-desk-ui/list` (`<app-list>` with `columns`, `priority` and `value`),
   `<app-panel-content>` for the panel and the detail route, and the cells and badges of
   `@sneat/dev-desk-ui/control`. Rows come from `@sneat/dev-desk-fleet-data/list` (`build*Rows`), panels from
   `/panel`, copy commands from `/commands`, never hand-built text, links from the link helpers.
3. Declare the page in `PAGE_RULES` (`fleet-data/src/lib/vocabulary.ts`): its filter fields, chips and sorts.
4. Write unit specs at 100 percent, a stubbed e2e of the journey (filter, chip, select, panel,
   detail route, Back), and add the route to `BUSY_ROUTES` in `apps/cockpit-e2e/src/support.ts`, so
   the anonymous, axe, phone and layout-shift checks cover it.
5. Check the page at 390 and 360 px and in both themes (`pnpm shots`), and read the budget table.
