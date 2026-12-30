import { ChangeDetectionStrategy, Component, computed, inject } from '@angular/core'
import { toSignal } from '@angular/core/rxjs-interop'
import { ActivatedRoute, Router, RouterLink } from '@angular/router'
import { FleetStore, MergedRepository } from '@sneat/cockpit-fleet-data'
import { LinkResult, ListRow, buildRepositories, codeBrowserLink, parseListQuery, repositoryAgentsLink, repositoryPullRequestsLink, repositoryWorktreesLink } from '@sneat/cockpit-fleet-data/list'
import { GLYPH_CODE, GLYPH_EXTERNAL_LINK, Glyph, StateBadge, UiClock } from '@sneat/cockpit-ui/control'
import { ADDRESS_KEYS, ALWAYS, AgeText, CopyIcon, FitChips, ListCell, ListColumn, ListPanelTemplate, ListView, CountLink, RepoName, effectiveSort } from '@sneat/cockpit-ui/list'
import { MAX_CHIPS, MachineChipView, machineChips } from './repository-machines'
import { RepositoryPanelView } from './repository-panel'
import { SORT_PRESETS, SortPreset, activePreset } from './repository-sort'

/** A count cell: not reported (a dash), a quiet zero, or a number that links to the list it counted. */
interface CountCell {
  value?: number
  link: LinkResult
  zero: boolean
}

/** What a row's cells show that is worked out once per row. */
interface RowCells {
  worktrees: CountCell
  agents: CountCell
  prs: CountCell
  /** "5 / 12", a dash for the side that is not reported; empty when neither is. */
  branches: string
  branchesTitle: string
  indexTitle: string
}

const countCell = (value: number | undefined, link: LinkResult): CountCell => ({ value, link, zero: value === 0 })

/**
 * Every repository, one row per repository identity across machines (REQ:repositories-list), with a
 * one-click switch between Recent, Most worktrees and Most branches that sets the list's sort, the
 * counts that open the lists they counted, machine chips that open the panel at that machine's
 * checkout, and icon buttons to browse the code and to open the repository on its host.
 */
@Component({
  selector: 'app-repositories-page',
  imports: [RouterLink, FitChips, ListView, ListCell, ListPanelTemplate, RepoName, CopyIcon, CountLink, StateBadge, AgeText, Glyph, RepositoryPanelView],
  templateUrl: './repositories-page.html',
  styleUrl: './repositories-page.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class RepositoriesPage {
  protected readonly store = inject(FleetStore)
  private readonly router = inject(Router)
  private readonly route = inject(ActivatedRoute)
  private readonly clock = inject(UiClock).now
  private readonly params = toSignal(this.route.queryParamMap, { requireSync: true })

  /**
   * The daemon could not read some pull request: how many are open is not known. One that was last seen open may be merged
   * since, so what is on record is no lower bound either, and only the cell's title says it, as last seen.
   */
  protected readonly partial = computed(() => this.store.document().pull_requests_reason !== undefined)
  protected readonly presets = SORT_PRESETS
  protected readonly codeGlyph = GLYPH_CODE
  protected readonly externalGlyph = GLYPH_EXTERNAL_LINK

  /** The order the list is in, which a header click may have chosen: the address's sort, or the page's default. */
  protected readonly order = computed(() => {
    const params = this.params()
    return effectiveSort('repositories', parseListQuery('repositories', Object.fromEntries(ADDRESS_KEYS.map((key) => [key, params.get(key) ?? undefined]))))
  })
  protected readonly active = computed(() => activePreset(this.order()))

  /** The machine chips of each row, from the clock (a cached snapshot's age) and the machines (a transport). */
  private readonly chipsByKey = computed(() => {
    const now = this.clock()
    const machines = this.store.model().machines
    const rows = new Map<string, { shown: MachineChipView[]; more: number; moreTitle: string }>()
    for (const row of this.rowsOf()) {
      const chips = machineChips(row.checkouts, machines, now)
      rows.set(row.key, { shown: chips.slice(0, MAX_CHIPS), more: Math.max(0, chips.length - MAX_CHIPS), moreTitle: chips.slice(MAX_CHIPS).map((chip) => chip.name).join(', ') })
    }
    return rows
  })

  private readonly cells = new WeakMap<MergedRepository, RowCells>()

  protected readonly panelLabel = (repository: MergedRepository) => `Repository ${repository.slug}`
  /** A `sel` names the entry id of any checkout, not only the one the row is keyed by. */
  protected readonly resolve = (rows: readonly ListRow<MergedRepository>[], sel: string) => rows.find((row) => row.item.checkouts.some((checkout) => checkout.repository.id === sel))

  /**
   * Eight columns and an actions cell: all of them while the list is wide enough, and as it narrows (a panel beside it,
   * a tablet) Agents and PRs go first, then Code index, Worktrees and Branches, Machines and the actions; Repository and
   * Last activity stay (the panel has the rest).
   */
  protected readonly columns: ListColumn<MergedRepository>[] = [
    { id: 'repository', header: 'Repository', sort: 'repository', width: 'fill', grow: 4, min: 260, priority: ALWAYS, value: (r) => r.slug },
    { id: 'machines', header: 'Machines', width: 220, min: 150, priority: 5, value: (r) => r.checkouts.map((checkout) => checkout.machine).join(', '), empty: () => this.store.document().machines.length <= 1 },
    { id: 'worktrees', header: 'Worktrees', sort: 'worktrees', width: 96, min: 88, priority: 4, align: 'end', value: (r) => String(r.worktreeCount) },
    { id: 'agents', header: 'Agents', width: 80, min: 72, priority: 2, align: 'end', hint: 'Running agents', value: (r) => (r.activeAgentCount ? String(r.activeAgentCount) : '') },
    { id: 'prs', header: 'PRs', width: 64, min: 56, priority: 2, align: 'end', hint: 'Open pull requests', value: (r) => (r.openPullRequestCount ? this.partial() ? `last seen: ${r.openPullRequestCount} open` : String(r.openPullRequestCount) : '') },
    { id: 'branches', header: 'Branches', sort: 'branches', width: 110, min: 100, priority: 4, align: 'end', hint: 'Local branches / remote-tracking branches', value: (r) => this.cellsOf(r).branches },
    { id: 'index', header: 'Code index', width: 140, min: 132, priority: 3, hint: 'The worst code-index state across machines', value: (r) => r.codeIndex },
    { id: 'activity', header: 'Last activity', sort: 'activity', width: 104, min: 96, priority: ALWAYS },
    { id: 'links', header: 'Links', width: 84, min: 84, priority: 6, chrome: true, hint: 'Browse the code, open on the host' },
  ]

  private rowsOf() {
    return buildRepositories(this.store.model())
  }

  protected chipsOf(repository: MergedRepository) {
    return this.chipsByKey().get(repository.key)
  }

  protected cellsOf(repository: MergedRepository): RowCells {
    let cells = this.cells.get(repository)
    if (cells === undefined) {
      const { localBranchCount: local, remoteBranchCount: remote } = repository
      const machines = repository.checkouts.length
      const branchBreakdown = repository.checkouts.map(({ machine, route, stale, repository: checkout }) => {
        const source = stale ? ' (stale snapshot)' : route === 'cached' ? ' (cached snapshot)' : ''
        return `${machine}${source} — Local ${checkout.local_branch_count ?? 'not reported'}, remote-tracking ${checkout.remote_branch_count ?? 'not reported'}`
      })
      cells = {
        worktrees: countCell(repository.worktreeCount, repositoryWorktreesLink(repository.slug)),
        agents: countCell(repository.activeAgentCount, repositoryAgentsLink(repository.slug)),
        prs: countCell(this.partial() ? undefined : repository.openPullRequestCount, repositoryPullRequestsLink(repository.slug)),
        branches: local === undefined && remote === undefined ? '' : `${local ?? '—'} / ${remote ?? '—'}`,
        branchesTitle: [
          'Local branches / remote-tracking branches',
          'Totals add the counts reported by each machine. A dash means no machine reported that count.',
          'There is no branches list page.',
          ...branchBreakdown,
        ].join('\n'),
        indexTitle: `The worst code-index state across ${machines} ${machines === 1 ? 'machine' : 'machines'}`,
      }
      this.cells.set(repository, cells)
    }
    return cells
  }

  /** The repository in the code browser, when one is configured; none otherwise (REQ:repositories-list). */
  protected codeLink(repository: MergedRepository): string | null {
    return codeBrowserLink(this.store.codeBrowserUrl(), { ...repository.checkouts[0].repository, host: repository.host, name: repository.slug })
  }

  /** A click on a preset sets the sort (newest or largest first) in the address, where the list reads it and back and forward restore it. */
  protected choose(preset: SortPreset['id']): void {
    void this.router.navigate([], { relativeTo: this.route, queryParams: { sort: preset, dir: 'desc' }, queryParamsHandling: 'merge' })
  }
}
