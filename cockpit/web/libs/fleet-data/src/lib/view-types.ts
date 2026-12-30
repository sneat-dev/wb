// The shapes the view model derives from the fleet document. Pages build only
// from these (and the list rows), never from the raw collections.

import { Agent, AgentActivity, CodeStatistics, Machine, MetricsRoute, PullRequest, Worktree } from './fleet.types'
import { CopyCommand } from './command-core'
import { MergedRepository } from './repository-identity'
import { AppLink } from './vocabulary'
import { StateSource, TaskStateId, TaskStateInfo } from './task-state'
import { AgeTerm } from './matcher'

/** One task: the worktrees that share a name, with the pull requests and agents that belong to it. */
export interface TaskView {
  name: string
  worktrees: Worktree[]
  pullRequests: PullRequest[]
  agents: Agent[]
  state: TaskStateId
  stateInfo: TaskStateInfo
  /**
   * `local` when the task has any entry of this machine (the state is decided here; a remote entry can only worsen it
   * or add `working`), `remote` when every entry is another machine's: then `state` is as reported by `reportedBy`
   * and the UI says so and offers no land or push action.
   */
  stateSource: StateSource
  /** The machines whose entries make up the task, in order of appearance (what "as reported by" names for a remote task). */
  reportedBy: { id: string; name: string }[]
  /** Distinct `owner/name` of its worktrees' repositories, in order of appearance. */
  repositories: string[]
  machines: { id: string; name: string }[]
  /** The newest worktree activity, in milliseconds. */
  lastActivityAt?: number
  /** Its open pull requests that have been observed. */
  openPullRequests: PullRequest[]
  /** Its pull requests with no `checked_at`: never observed, and not part of its state. */
  unobservedPullRequests: number
}

export type NeedsYouKind = 'work-at-risk' | 'pr-checks-failed' | 'agent-blocked' | 'run-failed' | 'pr-needs-you' | 'agent-finished'

interface NeedsYouBase {
  /** Stable across polls: kind plus the task. */
  id: string
  kind: NeedsYouKind
  task: string
  /** Where the task's state is decided (`TaskView.stateSource`); a `remote` row is shown as that machine's report. */
  stateSource: StateSource
  /** The rank of the kind (REQ:home-needs-you): the order of the rows. */
  rank: number
  lastActivityAt?: number
  /** Where the row's primary action leads inside the application, when it does. */
  link: AppLink
}

/** One Home "Needs you" row: one per task, its worst kind. */
export type NeedsYouItem = NeedsYouBase &
  (
    | {
        kind: 'work-at-risk'
        /** The reason in words. */
        reason: string
        /** The worktrees concerned, one command each. */
        worktrees: { id: string; branch: string; repository: string }[]
      }
    | { kind: 'pr-checks-failed'; pullRequestId: string; repository: string; number: number; failedCheck?: string; url?: string }
    | { kind: 'agent-blocked'; agentId: string; machine: string; repository?: string }
    | { kind: 'run-failed'; agentId: string; machine: string; runState: string; exitCode?: number }
    | { kind: 'pr-needs-you'; pullRequestId: string; repository: string; number: number; reason: string; url?: string }
    | { kind: 'agent-finished'; agentId: string; machine: string }
  )

/** How many "Needs you" rows Home shows. */
export const NEEDS_YOU_VISIBLE = 5

/** The one row for blocked agents that work on no task. */
export interface BlockedWithoutTask {
  count: number
  agentIds: string[]
  /** Agents with chip `blocked`. */
  link: AppLink
}

export interface NeedsYou {
  /** One per task needing the operator, in order; the Home badge is their number. */
  items: NeedsYouItem[]
  /** The first few: at most NEEDS_YOU_VISIBLE. */
  shown: NeedsYouItem[]
  /** The "+n more": the tasks not shown. */
  more: number
  /** Where "+n more" leads: Tasks with chip `needs-you`. */
  moreLink: AppLink
  /** Shown after the task rows; undefined when no blocked agent is without a task. */
  withoutTask?: BlockedWithoutTask
}

export interface ReadyPullRequest {
  id: string
  /** `owner/name`, or undefined when the repository is not in the document. */
  repository?: string
  number: number
  url?: string
  /** The machine that reported this pull request, and whether it is another machine than this one. */
  machine: string
  machineId: string
  remote: boolean
  /** Absent when the daemon did not report them. */
  checksPassed?: number
  checksTotal?: number
  /** When its checks were observed, in milliseconds. */
  checkedAt?: number
  /** `wb pr land '<owner/repository>#<number>'`, absent without a repository. */
  landCommand?: string
  /** "run on <machine>" when the pull request is on another machine without an SSH route. */
  landLabel?: string
}

export interface ReadyToLandRow {
  task: string
  /** `remote`: no entry of this task is on this machine, so no pull request here carries a land command. */
  stateSource: StateSource
  /** The machines that reported the task (named when `stateSource` is `remote`). */
  reportedBy: { id: string; name: string }[]
  repositories: string[]
  pullRequests: ReadyPullRequest[]
  checksPassed?: number
  checksTotal?: number
  /** Its pull requests with no observation yet (never more than 0 for a ready task). */
  unobservedPullRequests: number
  /** The oldest observation among its pull requests, in milliseconds. */
  checkedAt?: number
  lastActivityAt?: number
  link: AppLink
}

/** A task whose checks are not all in: shown muted, with how long ago they were read. */
export interface NotReadyRow {
  task: string
  stateSource: StateSource
  /** The oldest observation among its open pull requests. */
  checkedAt?: number
  reasons: string[]
  link: AppLink
}

export interface ReadyToLand {
  ready: ReadyToLandRow[]
  notReady: NotReadyRow[]
}

export interface InFlightAgent {
  agent: Agent
  /** Runtime and model, "agent" for neither. */
  label: string
  task?: string
  repository?: string
  machine: string
  machineId: string
  /** On another machine: shown with the age of its snapshot and no action. */
  remote: boolean
  observedAt?: string
  startedAt?: number
  activity?: AgentActivity
  /** Stop and Log are offered only for a dispatched run on this machine. */
  controllable: boolean
}

/** Whether a machine can take another agent. */
export interface MachineLoad {
  state: 'free' | 'busy' | 'not-reported'
  route: MetricsRoute
  /** The latest sample was too old to say how loaded the machine is now: the state is `not-reported`, and the sample's age is said. */
  stale?: boolean
  sampledAt?: number
  cpuPercent?: number
  memoryPercent?: number
}

export interface CleanupBar {
  term: AgeTerm
  label: string
  count: number
  link: AppLink
}

export interface Cleanup {
  safeCount: number
  lookCount: number
  safeIds: ReadonlySet<string>
  lookIds: ReadonlySet<string>
  /** The counts are indicative: the cleanup operation decides the authoritative set. */
  indicative: true
  reviewLink: AppLink
  /** Worktrees by the age of their last activity. */
  bars: CleanupBar[]
  /** Worktrees with no reported activity time, counted in no bar. */
  unknownAge: number
}

export interface HealthItem {
  machine: string
  machineId: string
  /** What is wrong, in words. */
  text: string
  /** The command to copy to fix it, with its "run on <machine>" label. */
  command: { text: string; label: string; needsEdit: boolean } | { reason: string }
  link: AppLink
}

export interface ScanErrorItem {
  /** `owner/name`. */
  repository: string
  command: { text: string } | { reason: string }
  link: AppLink
}

export interface FleetHealth {
  /** False when something is not OK: the line is shown only then. */
  ok: boolean
  staleMachines: HealthItem[]
  olderWb: HealthItem[]
  remoteErrors: HealthItem[]
  /** Machines whose live export left entries out (`export_dropped` above zero). */
  exportDropped: HealthItem[]
  /** This machine's last failed or degraded periodic publish (`publish_error`), with the fixing guidance in the text. */
  publishErrors: HealthItem[]
  /** This machine's last failed Cockpit Cloud publish or heartbeat (`cockpit_error`), with the fixing guidance in the text; never `rate_limited`, which is a wait and not a problem. */
  cockpitErrors: HealthItem[]
  scanErrors: ScanErrorItem[]
}

export interface ThroughputSeriesDay {
  date: string
  finished: number
  dropped: number
  /** Tasks sealed `landed` that day (a subset of `finished`); 0 when none. */
  landed: number
}

export interface ThroughputSeries {
  windowDays: number
  /** One entry per day of the window (today and the days before), oldest first; days without a sealing are zero. */
  perDay: ThroughputSeriesDay[]
  totalFinished: number
  totalDropped: number
  /** The most tasks sealed on one day (finished plus dropped, the height of the stacked bar); 0 for an empty window. */
  maxPerDay: number
  /** True only when some day has a landed count: the landed series is drawn only then. */
  hasLanded: boolean
  totalLanded: number
  /** Kept from the earlier shape: the most landed on one day. */
  maxLanded: number
  /** The slowest finished tasks, slowest first, at most five; never links. */
  slowest: { task: string; durationSeconds: number; landedAt: string }[]
  /** The caption numbers; absent when no task finished. */
  medianSeconds?: number
  p90Seconds?: number
  /** A safety bound cut the scan, so the numbers may be incomplete. */
  capped: boolean
}

export type MachineStateId = 'live' | 'cached' | 'stale'

export interface MachineView {
  machine: Machine
  local: boolean
  state: MachineStateId
  /** The age of the snapshot in milliseconds; undefined when not reported. */
  ageMs?: number
  /** Running an older WB than the newest in the fleet. */
  outdated: boolean
  runningAgents: number
  /** Time since `boot_time`, in milliseconds. */
  uptimeMs?: number
}

/** One "Copy command" entry of a panel. */
export interface PanelCommand {
  title: string
  command: CopyCommand
}

/** What every panel carries beside its own facts. */
export interface PanelBase {
  commands: PanelCommand[]
  /** The entries exactly as the read model sent them, for the "Raw data" block. */
  raw: readonly unknown[]
}

export interface WorktreePanel extends PanelBase {
  summary: {
    id: string
    task: string
    repository: string
    branch: string
    machine: string
    route: string
    ownerState?: string
    lifecycle?: string
    lastActivityAt?: number
    ahead?: number
    behind?: number
    upstreamGone?: boolean
    hasUpstream?: boolean
  }
  related: { task?: TaskView; repository?: MergedRepository; pullRequests: PullRequest[]; agents: Agent[] }
}

export interface TaskPanel extends PanelBase {
  summary: {
    name: string
    state: string
    label: string
    repositories: string[]
    machines: { id: string; name: string }[]
    lastActivityAt?: number
    /** Pull requests never observed, which take no part in the state. */
    unobservedPullRequests: number
    /** Why its open pull requests are not ready, in words. */
    notReadyReasons: string[]
  }
  related: { worktrees: Worktree[]; pullRequests: PullRequest[]; agents: Agent[] }
}

export interface RepositoryPanel extends PanelBase {
  summary: MergedRepository
  related: { worktrees: Worktree[]; pullRequests: PullRequest[]; agents: Agent[] }
}

export interface AgentPanel extends PanelBase {
  summary: {
    id: string
    kind: string
    label: string
    state: string
    activity?: string
    machine: string
    machineId: string
    remote: boolean
    startedAt?: number
    finishedAt?: number
    exitCode?: number
    task?: string
    repository?: string
    /** A session that cannot be controlled says so plainly: it offers no command. */
    controllable: boolean
    /** For a session that waits for input: what to do next, and where. */
    nextStep?: string
  }
  related: { task?: TaskView; worktrees: Worktree[]; pullRequests: PullRequest[] }
}

export interface MachinePanel extends PanelBase {
  summary: MachineView
  related: { runningAgents: Agent[]; recentWorktrees: Worktree[] }
}

export interface PullRequestPanel extends PanelBase {
  summary: {
    id: string
    repository?: string
    number: number
    /** Only a checked web address (https, plain host); never the raw value. */
    url?: string
    state?: string
    mergeable?: string
    observed: boolean
    checksTotal?: number
    checksPassed?: number
    checksFailed?: number
    checksSkipped?: number
    checksPending?: number
    checksGreen?: boolean
    failedCheck?: string
    checkedAt?: number
    notReadyReasons: string[]
  }
  related: { worktree?: Worktree; task?: TaskView }
}

export interface Subject {
  /** The values a bare term searches (the page's default fields). */
  bare: readonly string[]
  /** The values of each declared field, by name. */
  fields: Readonly<Record<string, readonly string[]>>
  /** The last activity, for `age:` terms; undefined when unknown. */
  activityAt?: number
}

export type SortKey = string | number | undefined

export interface ListRow<T> {
  /** The row's `sel` value on its page. */
  id: string
  item: T
  subject: Subject
  /** The machine ids the row belongs to, for the machine chips. */
  machineIds: readonly string[]
  /** The chips that hold for the row, except `idle30`, which depends on the clock. */
  chips: ReadonlySet<string>
  /**
   * A task at risk whose last activity is outside the Needs you window: the list leaves it out unless the `older`
   * chip is on or the filter asks for `state:at-risk`, as Home leaves it to Cleanup (`includesOlder`).
   */
  windowed?: boolean
  sortKeys: Readonly<Record<string, SortKey>>
}

export interface ListResult<T> {
  rows: ListRow<T>[]
  /** The number of rows before filtering: the "of 438". */
  total: number
  /** The older at-risk tasks (`windowed` rows) the page leaves out although the filters match them. */
  hidden: number
}

export interface RepositoryOption {
  id: string
  label: string
}

export type CodeIndexView =
  | { kind: 'unknown' }
  | { kind: 'none' }
  | { kind: 'not-indexed' }
  | { kind: 'failed'; code: string }
  | { kind: 'indexed'; statistics: CodeStatistics }
