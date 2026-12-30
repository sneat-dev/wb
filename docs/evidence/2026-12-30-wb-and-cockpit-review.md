# Review of the wb CLI and Cockpit, 2026-12-30

What to fix first in the `wb` command-line tool, in the Cockpit dashboard that WB's background
process serves (**local**) and in [cockpit.sneat.dev](https://cockpit.sneat.dev) (**hosted**),
and what to do with unmerged work.

- Code read at `sneat-dev/wb` `67d7f07c` (wb 0.238.0) and `sneat-dev/cockpit` `f948bfb`, in the second round `5fc37a52`.
- Measured on one Mac with about 540 clones and 1,380 worktrees, while other work was running.
  Times show the size of a problem. They are not a benchmark.
- **Reproduced** means the behaviour was seen or measured. **Read** means it follows from the code.
- Each issue holds the evidence, the proposed fix and what "done" means.

## Start here

| # | Problem | What it costs | Issue |
|---|---|---|---|
| 1 | On the reviewed Mac, WB's background process could not find Homebrew's `gh`, so local Cockpit shows no pull request state | 0 of 312 pull requests had a state. The page for `sneat-dev/wb` said "Open pull requests: 0" when 6 were open | [#1162](https://github.com/sneat-dev/wb/issues/1162) |
| 2 | Pull request CI also measures coverage of the merge base when the pull request has no uncovered statement. The comparison cannot find a regression then, though that second run can still fail or time out | An estimated 17 to 20 of the 42 minutes a passing pull request waits. **Needs the owner's decision**, because the policy asks for both measurements | [#1166](https://github.com/sneat-dev/wb/issues/1166) |
| 3 | `wb session list` inspects every worktree to fill three columns | 303 seconds for 347 rows, with no output meanwhile | [#1175](https://github.com/sneat-dev/wb/issues/1175) |
| 4 | A mistyped subcommand prints help and exits 0 | `wb pr merge 5 && deploy` runs `deploy`. 37 of 38 command groups do this | [#1168](https://github.com/sneat-dev/wb/issues/1168) |
| 5 | Stopping `wb` leaves its child processes running | A cancelled test run keeps the CPU | [#1176](https://github.com/sneat-dev/wb/issues/1176) |
| 6 | The daemon publishes to hosted Cockpit up to 60 times an hour, and the server accepts 12 | 1,670 refused publishes in one log, and a healthy machine shown as `error` | [#1172](https://github.com/sneat-dev/wb/issues/1172) |
| 7 | Work Log and report folders grow without limit | 202 GB in 1.9 million files on one Mac | [#1185](https://github.com/sneat-dev/wb/issues/1185) |
| 8 | The start command that WB prints is refused twice before it runs | Two extra steps at the start of a task, for every agent that follows the text | [#1195](https://github.com/sneat-dev/wb/issues/1195) |
| 9 | Hosted Cockpit deploys without waiting for its tests, and CI does not run its browser tests | A broken sign-in page can reach production | [cockpit#46](https://github.com/sneat-dev/cockpit/issues/46) |

## wb CLI

### Defects

- **Stopping `wb` leaves children running.** Reproduced with `wb run -- sleep` for SIGINT and SIGTERM. Landing, verify and hooks use the same path, which was read and not run. [#1176](https://github.com/sneat-dev/wb/issues/1176)
- **Exit codes do not follow the contract.** Unknown subcommands exit 0, bad values exit 1 in some commands and 2 in others, and help names three commands that do not exist. Reproduced. [#1168](https://github.com/sneat-dev/wb/issues/1168)
- **`wb clean` can mislead.** It exits 0 with "0 kept" when GitHub cannot be read, and it can call work that was never pushed "unmerged". Reproduced. [#1165](https://github.com/sneat-dev/wb/issues/1165)
- **Some Git network commands and eight GitHub reads have no time limit of their own.** They rely on their caller for one, and some callers have none. Read. [#1177](https://github.com/sneat-dev/wb/issues/1177)
- **An `rm` command with an unquoted path.** The warning about an older `wb` prints one for people to copy, and characters such as `;` are not quoted. Read. [#1173](https://github.com/sneat-dev/wb/issues/1173)

### Speed and disk

- **`wb session list`: 303 seconds.** It runs a full local inspection of every worktree to fill three columns. It contacts the remote for a few of them, those with an old parked journal that have moved off their base. An earlier version of this report said that it contacts every remote and ignores Ctrl-C, which is wrong. `wb worktree list` and `wb branch list --repo <one repository>` had printed nothing after 50 seconds. The daemon serves the same fleet from memory in under 1 ms. [#1175](https://github.com/sneat-dev/wb/issues/1175)
- **`wb clean` on one repository: 11 minutes 22 seconds.** One lock covers the whole inspection, so eight workers do the work of one, and the same questions go to GitHub once per worktree. Asking for all branches in one call took as long as asking for one (1.3 s). Its JSON reported 54.6 s, because the timer covers only the branch pass. [#1164](https://github.com/sneat-dev/wb/issues/1164)
- **The GitHub response cache is never pruned.** 4.5 GB in about 184,000 files after four months. [#1163](https://github.com/sneat-dev/wb/issues/1163)
- **Healthy:** `wb version` and `wb --help` take 20 ms, `wb daemon status` 80 ms, and the agent hook 14 to 17 ms.

### Structure

Not filed as issues, because they are choices and not defects.

- Four functions of 482 to 1,004 lines hold the landing logic: `landWorktreeMerge`, `prepareWorktreeMerge`, `landPullRequest` and `waitForCommitChecksWith`. They could be split into the phases they already have, one per pull request.
- `wb worktree merge` has 11 `acknowledge-*` subcommands, and the caller has to work out which one applies. One `acknowledge <receipt>` could decide from the receipt.

## Tests and CI

Average of 11 recent green pull request runs: tests and coverage 41.6 minutes, end-to-end 15.5, everything else under 3. The repository is public, so the cost is waiting and not runner minutes.

- **About half of the coverage job compares with nothing to find.** When the pull request has zero uncovered statements, the comparison with the merge base cannot find a regression. That second run can still fail or time out by itself. Skipping it would save an estimated 17 to 20 minutes on passing runs, and needs the owner's approval to change the coverage policy. [#1166](https://github.com/sneat-dev/wb/issues/1166)
- **Some repository-wide guards can be missed on pull requests.** [PR #1152](https://github.com/sneat-dev/wb/pull/1152) passed Go CI. After it merged, the same guard failed in nightly coverage and in the race run on `main`. Two quick checks also run after the 40-minute step: one pull request failed on a 23-second check after 42 minutes. [#1170](https://github.com/sneat-dev/wb/issues/1170)
- **Flaky tests.** 8 of the 200 newest runs went green on a rerun of the same commit. Two of those tests had no issue. [#1169](https://github.com/sneat-dev/wb/issues/1169)
- **The Go build cache can come from another workflow.** In one observed save and restore, Go CI used a cache that the Cockpit web workflow had written, which compiles no tests. The time lost was not measured. [#1169](https://github.com/sneat-dev/wb/issues/1169)
- **One likely fix for three open issues.** [#587](https://github.com/sneat-dev/wb/issues/587), [#725](https://github.com/sneat-dev/wb/issues/725) and [#758](https://github.com/sneat-dev/wb/issues/758) describe `internal/worktrees` tests that read the developer's real `~/.wb`. Calling `testenv.IsolateUserState()` in that package's `TestMain` should cover them. [#772](https://github.com/sneat-dev/wb/issues/772) and [#620](https://github.com/sneat-dev/wb/issues/620) have other causes.
- **Next bottleneck.** The end-to-end job takes 15.5 minutes, nearly all of it in `internal/orchestrate` ([#623](https://github.com/sneat-dev/wb/issues/623)).
- **Names.** 215 test files carry campaign names that `AGENTS.md` forbids, and the guard misses most such function names. Rename them as files are touched.

## Local Cockpit

- **No pull request state on a Mac with Homebrew's `gh`.** On the reviewed Mac, the background process runs with `PATH=/usr/bin:/bin:/usr/sbin:/sbin`, which leaves out Homebrew. Reproduced: with that `PATH`, `wb wait pr` for a merged pull request was still waiting after 12 s. With Homebrew's folder added it finished in 2.8 s. The log has 83,088 "is unavailable" lines and never says why. "Ready to land" and failed checks stay empty. [#1162](https://github.com/sneat-dev/wb/issues/1162)
- **"Safe to remove" showed 0, and 1,503 "need a look".** Besides the missing pull request state, it needs to know that the local branch has no commit that its remote branch lacks. All 254 worktrees whose remote branch was gone had no such count, and landing deletes the remote branch. [#1174](https://github.com/sneat-dev/wb/issues/1174)
- **Refreshing costs CPU all the time**, whether or not anyone is looking. Three refreshes, one a minute, used 10 to 13 seconds of CPU each. Over 82 minutes the process used 10 minutes 50 seconds, about 13% of one core. The cause is not known yet. The log has reached 41 MB with no rotation. [#1167](https://github.com/sneat-dev/wb/issues/1167)
- **An owner's Tasks page polls every 2 seconds**, even in a hidden tab, over a job history that is never trimmed. Read. [#1171](https://github.com/sneat-dev/wb/issues/1171)
- **Hard to read.** At phone width a worktree's name is cut to about four letters. A chart in hours shows no unit. A warning stands on every page with nothing to do about it. An unknown filter shows every row. [#1178](https://github.com/sneat-dev/wb/issues/1178)
- **Working well:** the local fleet API answered in under 1 ms, text contrast was measured to be at least 4.75:1 in light and 5.87:1 in dark on the pages checked, search and keyboard focus behave, no unlabelled control was found on the worktrees page, and there were no console errors.

## Hosted Cockpit

- **Deploys do not wait for tests.** For `f948bfb` the deploy finished five seconds before CI did. [cockpit#46](https://github.com/sneat-dev/cockpit/issues/46)
- **Pages load once and then read as current.** The spec asks for a refresh every 30 seconds while the page is visible. Make the read cheaper first: counted from the code, a personal space costs about 5 Firestore reads plus up to 3 per machine, even when nothing changed. [cockpit#47](https://github.com/sneat-dev/cockpit/issues/47)
- **An owner cannot remove a machine that is lost or wiped.** [cockpit#48](https://github.com/sneat-dev/cockpit/issues/48)
- **The first load is 2.8 MB** (618 kB compressed). About a third of the main script is a set of 1,364 icons. [cockpit#52](https://github.com/sneat-dev/cockpit/issues/52)
- **Data that no page reads.** Snapshot history is required by the specs but not shown, and event counters drift. This is a decision and not a defect. [cockpit#53](https://github.com/sneat-dev/cockpit/issues/53)
- **An outage of the GitHub App looks like "no private repositories".** [cockpit#50](https://github.com/sneat-dev/cockpit/issues/50)
- **Sharing a machine with a team leads nowhere.** Teammates cannot see it, a pending share cannot be confirmed, and a share cannot be withdrawn. [cockpit#51](https://github.com/sneat-dev/cockpit/issues/51)
- **Two Cockpits, two fleet models.** The two can disagree about the same agent. Share the fleet model first and leave UI components for later. [cockpit#49](https://github.com/sneat-dev/cockpit/issues/49)

GitHub App links in the hosted Cockpit were tightened separately in [Cockpit PR #45](https://github.com/sneat-dev/cockpit/pull/45).

## Second round: parts that the first one skipped

Five more areas were read on the same day. The main claims were checked again in the code or by running the command, and an independent review corrected the issues before they were filed.

### Landing

No case was found in which clean-up deletes work that did not land. There are cases in which it can run before CI has reported, or in which a merge goes on after its approval was withdrawn.

- **After a direct push, "no CI registered yet" can count as passed** when Actions needs more than 30 seconds to register and nothing else is required. Read, not reproduced. [#835](https://github.com/sneat-dev/wb/issues/835)
- **Receipts and exit codes can record the wrong outcome**: "could not read CI" as "CI failed", a network failure as a merge conflict, and exit 1, "not landed", when the merge may have worked. [#1191](https://github.com/sneat-dev/wb/issues/1191)
- **An approval that is withdrawn during the wait still counts.** [#1190](https://github.com/sneat-dev/wb/issues/1190)
- **Interrupting WB while it rebases onto an updated target**, or before it saves the new commit, can make resuming impossible. The source branches stay intact. [#1189](https://github.com/sneat-dev/wb/issues/1189)
- **Fewer ways to merge may settle several open issues.** [#643](https://github.com/sneat-dev/wb/issues/643) proposes one way to land pull requests, and may cover parts of [#823](https://github.com/sneat-dev/wb/issues/823), [#855](https://github.com/sneat-dev/wb/issues/855) and [#561](https://github.com/sneat-dev/wb/issues/561). Changing when WB turns on GitHub's auto-merge may cover [#1101](https://github.com/sneat-dev/wb/issues/1101), [#1102](https://github.com/sneat-dev/wb/issues/1102), [#1109](https://github.com/sneat-dev/wb/issues/1109) and [#1110](https://github.com/sneat-dev/wb/issues/1110). This grouping comes from the descriptions of the issues.

### Agent guard

20 commands were sent to the guard again as a check, and every answer matched the finding. The guard only decides. None of the commands was run.

- **It does not check several ordinary command forms.** In linked worktrees it also misses some commands that create release tags, for repositories that tag automatically. [#1187](https://github.com/sneat-dev/wb/issues/1187)
- **It refuses ordinary work**: `git commit -m"add one line"` counts as skipping hooks, because the attached message contains an "n". [#1186](https://github.com/sneat-dev/wb/issues/1186)
- **Some refusals suggest the wrong next command**: a refused build for Windows comes back without its target. [#1188](https://github.com/sneat-dev/wb/issues/1188)

### What wb costs its users

- **The start command that WB prints is refused twice before it runs.** Two mandatory flags are missing from it. Reproduced. [#1195](https://github.com/sneat-dev/wb/issues/1195)
- **Skills for one change are 60 kB, about 15,000 tokens**, and a third of that could move out. [#1194](https://github.com/sneat-dev/wb/issues/1194)
- **Help and JSON output are larger than needed.** In wb 0.239.0, trailing spaces are about 38% of the bytes that `wb pr land --help` prints. [#1192](https://github.com/sneat-dev/wb/issues/1192)
- **There is no path from the README to a first landed change.** [#1193](https://github.com/sneat-dev/wb/issues/1193)

### Sessions, records and the daemon

- **Work Log and report folders grow without limit: 202 GB in 1.9 million files on one Mac.** Measured. Two forgotten Go build caches are 115 GB of it. [#1185](https://github.com/sneat-dev/wb/issues/1185)
- **On Linux, a clock change can make live sessions look dead.** Read, not reproduced. [#1184](https://github.com/sneat-dev/wb/issues/1184)
- **Session markers, session records and daemon secrets are written in place**, so a crash can leave a broken file. [#1183](https://github.com/sneat-dev/wb/issues/1183)
- **A large backlog of local requests can stop the background process.** When a sandbox cannot reach the process directly, requests go through a local folder. While that folder holds more than its limit, restarting fails too. [#1182](https://github.com/sneat-dev/wb/issues/1182)
- **The full inbox of a crashed member blocks MessageBoard broadcasts**, and the sender is not told how to go on. [#1181](https://github.com/sneat-dev/wb/issues/1181)

### Hosted Cockpit: the first ten minutes

- **Onboarding counts failed reads as zero**, is empty without a linked GitHub account, and forgets every choice. [cockpit#56](https://github.com/sneat-dev/cockpit/issues/56)
- **Connecting a machine** does not say how to get `wb`, and shows account problems as network problems. [cockpit#55](https://github.com/sneat-dev/cockpit/issues/55)
- **Leaving Portfolio deletes unsaved decisions** without asking. [cockpit#57](https://github.com/sneat-dev/cockpit/issues/57)
- **MessageBoard links are shown when no board is configured.** [cockpit#54](https://github.com/sneat-dev/cockpit/issues/54)

## Unmerged work in sneat-dev/wb

At 12:47 UTC there were 119 local or remote branch names whose last commit is not in the history of `main` at `67d7f07c`. The changes of some may already be on `main` in another form. There were also 23 worktrees with uncommitted changes, and one stash. **Nothing was merged or deleted for this review.** The table with every branch went to the owner, because it names work that was never published.

| Suggestion | Branches | Worktrees with uncommitted changes |
|---|---|---|
| Finish and merge | 4 | 3 |
| Owner decides | 31, and the stash | 13 |
| Keep, in use or parked on purpose | 2 | 0 |
| Looks landed, retire after proof | 82 | 7 |

- **First candidate for review: commit `e65265b7` of [PR #983](https://github.com/sneat-dev/wb/pull/983).** The receipt that lets `main` reuse the checks of a pull request always names `main` as the base (`.github/scripts/ci-reuse-receipt.sh`), also when the pull request targets another branch. Comparing the tested files and the CI policy does not prove that the checks ran against `main`. The change applied cleanly to the reviewed commit: 3 files, +64/-2. Check it against the current `main` and land it through WB after review and CI.
- **[PR #981](https://github.com/sneat-dev/wb/pull/981), [PR #982](https://github.com/sneat-dev/wb/pull/982) and [PR #984](https://github.com/sneat-dev/wb/pull/984) (messages between machines).** `wb msg` replaced their commands. What `main` lacks is delivery between machines over SSH. Compare them with `main`, as the MessageBoard spec asks, and let the owner decide what to keep. Keep that before closing them.
- **[PR #1061](https://github.com/sneat-dev/wb/pull/1061) (product names).** It conflicts with `main`. Suggestion: close it, and make a small new change if the names are still wanted.
- **[PR #1041](https://github.com/sneat-dev/wb/pull/1041) (`retire --keep-remote`).** `wb worktree retire --saved` covers the local part that [#1024](https://github.com/sneat-dev/wb/issues/1024) asks for. Confirm whether a recorded reason is still needed before closing both.
- **Looks landed** means that a pull request or commit on `main` was named for each one. Ten of those commits were checked and are on `main`, and some matches rest on the commit's headline. That is not proof for a deletion. Leave worktrees with uncommitted changes in place until their owners decide. For the rest, preview `wb worktree retire <task> --absorbed-by <commit>`, or `wb worktree retire <branch> --repo <owner/repo> --absorbed-by <commit>` for a branch without a worktree, and apply it only when WB confirms the landing.

## Unmerged work in sneat-dev/cockpit

Nothing here needs merging now. There is no uncommitted work and no stash.

- **Two open proposals, documents only:** [PR #12](https://github.com/sneat-dev/cockpit/pull/12) (event-driven branch reviews, conflicts with `main`) and [PR #14](https://github.com/sneat-dev/cockpit/pull/14) (Blast Radius, a draft). Suggestion: decide on the first together with [issue #11](https://github.com/sneat-dev/cockpit/issues/11), which it belongs to, and leave the second as a draft until someone wants to build it.
- **Already in `main` when this was checked:** the remote branches `claude/stoic-faraday-dk0lp8`, `cockpit-link-access` and `coverage/go-baseline`. Before removing one, refresh the remote state, preview with `wb worktree retire <branch> --repo sneat-dev/cockpit --remote`, and go on only if WB verifies the current remote head and no other work depends on the branch.

## Not covered

- The local Cockpit's pages for a signed-in owner.
- Real Firestore usage, the daemon on Linux, and the live hosted Cockpit after sign-in.
- In `wb`: the merge queue, waivers and promotion gate of landing, most of `internal/hooks` and `internal/gitwrite`, and moving sessions between machines.
- Data races: no race run was made for this review.
