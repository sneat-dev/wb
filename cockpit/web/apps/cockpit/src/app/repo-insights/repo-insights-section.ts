import { ChangeDetectionStrategy, Component, effect, inject, input, signal } from '@angular/core'
import { CodeGrapherSymbolRef, FETCH, RepoInsights } from '@sneat/dev-desk-fleet-data'

type RepoInsightsState =
  | { kind: 'idle' }
  | { kind: 'loading' }
  | { kind: 'ready'; insights: RepoInsights }
  | { kind: 'failed' }

/** Filters indexed CodeGrapher symbols case-insensitively across names, paths, and kinds. */
export function filterCodeGrapherSymbols(
  symbols: readonly CodeGrapherSymbolRef[],
  query: string,
): readonly CodeGrapherSymbolRef[] {
  const needle = query.trim().toLowerCase()
  return symbols.filter(
    (sym) => !needle || `${sym.name} ${sym.qualified_name} ${sym.file_path} ${sym.kind}`.toLowerCase().includes(needle),
  )
}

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

  constructor() {
    effect((onCleanup) => {
      const repository = this.repository()
      if (this.canRead()) {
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
      } else {
        this.symbolQuery.set('')
        this.state.set({ kind: 'idle' })
      }
    })
  }

  protected filtered(symbols: readonly CodeGrapherSymbolRef[]): readonly CodeGrapherSymbolRef[] {
    return filterCodeGrapherSymbols(symbols, this.symbolQuery())
  }

  protected onSymbolQuery(event: Event): void {
    this.symbolQuery.set((event.target as HTMLInputElement).value)
  }
}
