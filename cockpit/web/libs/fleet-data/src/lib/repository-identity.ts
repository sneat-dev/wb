// Repository identity (REQ:repository-identity): the lower-cased `owner/name`;
// the host is a tie-breaker only when both rows carry one. Rows are merged
// across machines into one MergedRepository (`repository-merge.ts`, which only the
// lists and panels need, so the first page does not carry it).

import { CodeIndexState, Repository, Route } from './fleet.types'

/** A repository's `owner/name` and host as the read model gives them, tolerating a host left in the name. */
export function splitRepositoryName(repository: Pick<Repository, 'name' | 'host'>): { host?: string; slug: string } {
  const segments = repository.name.split('/')
  // A cached entry of an older publisher can still carry `github.com/Owner/name`.
  if (segments.length >= 3 && segments[0].includes('.')) {
    return { host: repository.host ?? segments[0], slug: segments.slice(1).join('/') }
  }
  return { host: repository.host, slug: repository.name }
}

/** The repository's `owner/name` as shown, without the host. */
export function repositorySlug(repository: Pick<Repository, 'name' | 'host'>): string {
  return splitRepositoryName(repository).slug
}

/**
 * Groups repository entries by lower-cased `owner/name`, across machines.
 * Two entries that both carry a host and differ in it stay apart; an entry
 * with no host joins the first host group of its identity.
 */
export function* groupRepositories(rows: readonly Repository[]): IterableIterator<[string, Repository[]]> {
  const byIdentity = new Map<string, Repository[]>()
  for (const row of rows) {
    const identity = repositorySlug(row).toLowerCase()
    byIdentity.set(identity, [...(byIdentity.get(identity) ?? []), row])
  }
  for (const [identity, group] of byIdentity) {
    const byHost = new Map<string, Repository[]>()
    for (const row of group) {
      const host = splitRepositoryName(row).host?.toLowerCase()
      if (host !== undefined) byHost.set(host, [...(byHost.get(host) ?? []), row])
    }
    if (byHost.size <= 1) {
      yield [identity, group]
      continue
    }
    const hostless = group.filter((row) => splitRepositoryName(row).host === undefined)
    let first = true
    for (const [host, hostRows] of byHost) {
      yield [`${host}/${identity}`, first ? [...hostRows, ...hostless] : hostRows]
      first = false
    }
  }
}

/** A cached entry older than this is stale (REQ:home-fleet-health). */
export const STALE_AFTER_MS = 24 * 60 * 60 * 1000

/**
 * Whether a cached entry observed at `observedAt` is stale at `now`. A cached entry with no readable
 * time was observed at an unknown time (the daemon sends none for a snapshot that claims to be from
 * the future), and an unknown time is never shown as fresh, so it is stale.
 */
export function isStale(route: Route, observedAt: string | undefined, now: number): boolean {
  if (route !== 'cached') return false
  const observed = Date.parse(observedAt ?? '')
  return Number.isNaN(observed) || now - observed > STALE_AFTER_MS
}

/** One machine's checkout of a merged repository. */
export interface RepositoryCheckout {
  repository: Repository
  machineId: string
  machine: string
  route: Route
  observedAt?: string
  stale: boolean
}

/** One row per repository identity. */
export interface MergedRepository {
  /** The entry id of the preferred checkout (this machine's first): the row's `sel` value. */
  id: string
  /** The lower-cased `owner/name` (`host/owner/name` when two hosts share it): the row's id in `sel`. */
  key: string
  /** `owner/name` as the preferred checkout spells it. */
  slug: string
  host?: string
  checkouts: RepositoryCheckout[]
  /** Whether this machine has a checkout. */
  local: boolean
  worktreeCount: number
  /** Sums over the checkouts that report them; undefined when none does. */
  localBranchCount?: number
  remoteBranchCount?: number
  openPullRequestCount?: number
  /** This machine has a checkout and could not read all its pull requests: `openPullRequestCount` is what was last seen, on any machine, and one of them may be merged since. */
  pullRequestsStale: boolean
  activeAgentCount?: number
  /** The worst code-index state across checkouts and indexers; undefined when none is reported. */
  codeIndex?: CodeIndexState
  codeIndexStates: CodeIndexState[]
  /** The newest local-branch activity, in milliseconds. */
  lastActivityAt?: number
  errors: string[]
  /** The repository's page on the forge, only when it is a checked web address (`webAddress`). */
  webUrl?: string
}
