import { ChangeDetectionStrategy, Component, computed, effect, inject, signal } from '@angular/core'
import { DiscoveredAgentsResult, FETCH, FleetStore } from '@sneat/dev-desk-fleet-data'

/**
 * Owner-only, opt-in list of independently launched local agent sessions
 * correlated to WB worktrees (Effort 004b). Renders nothing when discovery is
 * disabled or empty so standalone Cockpit remains uncluttered.
 */
@Component({
  selector: 'app-discovered-agents-section',
  templateUrl: './discovered-agents-section.html',
  styleUrl: './discovered-agents-section.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class DiscoveredAgentsSection {
  protected readonly store = inject(FleetStore)
  private readonly fetcher = inject(FETCH)

  protected readonly result = signal<DiscoveredAgentsResult | null>(null)
  protected readonly loading = signal(false)
  protected readonly failed = signal(false)
  protected readonly canRead = computed(() => this.store.canReadContent())
  protected readonly sessions = computed(() => this.result()?.sessions ?? [])
  private requestVersion = 0

  constructor() {
    effect(() => {
      if (this.canRead()) {
        void this.load()
      } else {
        this.requestVersion++
        this.result.set(null)
        this.loading.set(false)
        this.failed.set(false)
      }
    })
  }

  protected refresh(): void {
    void this.load()
  }

  private async load(): Promise<void> {
    const version = ++this.requestVersion
    this.loading.set(true)
    this.failed.set(false)
    try {
      const { readDiscoveredAgents } = await import('@sneat/dev-desk-fleet-data/lazy-client')
      const next = await readDiscoveredAgents(this.fetcher)
      if (version === this.requestVersion) this.result.set(next)
    } catch {
      if (version === this.requestVersion) {
        this.result.set(null)
        this.failed.set(true)
      }
    } finally {
      if (version === this.requestVersion) this.loading.set(false)
    }
  }
}
