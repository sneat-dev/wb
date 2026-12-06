import { ChangeDetectionStrategy, Component, computed, effect, inject, input, signal } from '@angular/core'
import { FETCH, RepoInsights } from '@sneat/dev-desk-fleet-data'

type RepoInsightsState =
  | { kind: 'idle' }
  | { kind: 'loading' }
  | { kind: 'ready'; insights: RepoInsights }
  | { kind: 'failed' }

/**
 * Optional read-only CodeGrapher & masked DataTug insights for a repository checkout
 * (Efforts 006 / 008). Loaded lazily only for owner sessions and omitted quietly when
 * `present === false` (I3) to keep standalone Workbench uncluttered and fast.
 */
@Component({
  selector: 'app-repo-insights-section',
  templateUrl: './repo-insights-section.html',
  styleUrl: './repo-insights-section.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class RepoInsightsSection {
  /** The repository's id in the fleet document. */
  readonly repository = input.required<string>()
  /** Whether the session holds the content capability. */
  readonly canRead = input.required<boolean>()

  private readonly fetcher = inject(FETCH)
  protected readonly state = signal<RepoInsightsState>({ kind: 'idle' })
  protected readonly symbolQuery = signal('')

  protected readonly filteredSymbols = computed(() => {
    const current = this.state()
    if (current.kind !== 'ready') return []
    const all = current.insights.codegrapher?.symbols ?? []
    const needle = this.symbolQuery().trim().toLowerCase()
    if (!needle) return all
    return all.filter((sym) =>
      sym.name.toLowerCase().includes(needle) ||
      sym.qualified_name.toLowerCase().includes(needle) ||
      sym.file_path.toLowerCase().includes(needle) ||
      sym.kind.toLowerCase().includes(needle),
    )
  })

  constructor() {
    effect((onCleanup) => {
      const repository = this.repository()
      if (!this.canRead()) {
        this.symbolQuery.set('')
        this.state.set({ kind: 'idle' })
        return
      }
      let stale = false
      onCleanup(() => (stale = true))
      this.symbolQuery.set('')
      this.state.set({ kind: 'loading' })
      import('@sneat/dev-desk-fleet-data/lazy-client')
        .then(({ readRepoInsights }) => readRepoInsights(this.fetcher, repository))
        .then(
          (insights) => !stale && this.state.set({ kind: 'ready', insights }),
          () => !stale && this.state.set({ kind: 'failed' }),
        )
    })
  }

  protected onSymbolQuery(event: Event): void {
    this.symbolQuery.set((event.target as HTMLInputElement).value)
  }
}
