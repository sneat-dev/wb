import { ChangeDetectionStrategy, Component, effect, inject, input, signal } from '@angular/core'
import { FETCH, SpecsContext } from '@sneat/dev-desk-fleet-data'

type SpecsContextState =
  | { kind: 'idle' }
  | { kind: 'loading' }
  | { kind: 'ready'; context: SpecsContext }
  | { kind: 'failed' }

/**
 * Optional read-only SpecsCore context for a repository on this machine (Effort 003b).
 * Only a caller holding an owner session reads it; when the repository carries no
 * SpecsCore metadata (`present === false`), the component renders nothing so standalone
 * Workbench stays uncluttered (I3).
 */
@Component({
  selector: 'app-specs-context-section',
  templateUrl: './specs-context-section.html',
  styleUrl: './specs-context-section.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class SpecsContextSection {
  /** The repository's id in the fleet document. */
  readonly repository = input.required<string>()
  /** Whether the session holds the content capability. */
  readonly canRead = input.required<boolean>()

  private readonly fetcher = inject(FETCH)
  protected readonly state = signal<SpecsContextState>({ kind: 'idle' })

  constructor() {
    effect((onCleanup) => {
      const repository = this.repository()
      if (!this.canRead()) {
        this.state.set({ kind: 'idle' })
        return
      }
      let stale = false
      onCleanup(() => (stale = true))
      this.state.set({ kind: 'loading' })
      import('@sneat/dev-desk-fleet-data/lazy-client')
        .then(({ readSpecsContext }) => readSpecsContext(this.fetcher, repository))
        .then(
          (context) => !stale && this.state.set({ kind: 'ready', context }),
          () => !stale && this.state.set({ kind: 'failed' }),
        )
    })
  }
}
