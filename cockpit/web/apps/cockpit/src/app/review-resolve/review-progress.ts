import { Injectable, computed, effect, inject, signal } from '@angular/core'
import { FETCH, FleetStore } from '@sneat/dev-desk-fleet-data'

export interface ReviewJob {
  id: string
  authority: string
  status: string
  items: {
    target?: { kind: string; id: string }
    task?: string
    label: string
    state: string
    error?: string
    output?: string
    progress?: string
    operation_id: string
  }[]
}

export interface ReviewSnapshot {
  jobs: ReviewJob[]
  workers: { id: string; build: string; busy: boolean }[]
}

// A lightweight snapshot can time out and retry without interrupting an assessment.
const PROGRESS_DEADLINE_MS = 10_000
const POLL_INTERVAL_MS = 2_000

interface Poll {
  pending: boolean
  timer?: ReturnType<typeof setTimeout>
}

/** The task list and any open panels share one owner-only polling loop. */
@Injectable({ providedIn: 'root' })
export class ReviewProgress {
  private readonly fetch = inject(FETCH)
  private readonly store = inject(FleetStore)
  private readonly readers = signal(0)
  readonly canReview = computed(() => {
    const session = this.store.session()
    return session?.principal === 'owner' && session.capabilities.includes('review.run')
  })
  private readonly enabled = computed(() => this.readers() > 0 && this.canReview())
  private poll?: Poll

  readonly snapshot = signal<ReviewSnapshot>({ jobs: [], workers: [] })
  readonly error = signal('')

  constructor() {
    effect((onCleanup) => {
      if (!this.enabled()) return
      const poll: Poll = { pending: false }
      this.poll = poll
      onCleanup(() => {
        clearTimeout(poll.timer)
        this.poll = undefined
        this.snapshot.set({ jobs: [], workers: [] })
        this.error.set('')
      })
      void this.refresh()
    })
  }

  retain(): void {
    this.readers.update((count) => count + 1)
  }

  release(): void {
    this.readers.update((count) => Math.max(0, count - 1))
  }

  async refresh(): Promise<void> {
    const poll = this.poll
    if (!poll || poll.pending || !this.enabled()) return
    clearTimeout(poll.timer)
    poll.pending = true
    try {
      const response = await this.fetch('/api/v1/cockpit/review-resolve', {
        signal: AbortSignal.timeout(PROGRESS_DEADLINE_MS),
      })
      if (!response.ok) throw new Error(`Worker progress could not be refreshed (${response.status}).`)
      const snapshot: ReviewSnapshot = await response.json()
      if (this.poll === poll) {
        this.snapshot.set(snapshot)
        this.error.set('')
      }
    } catch (error) {
      if (this.poll === poll) this.error.set(String(error))
    } finally {
      poll.pending = false
      if (this.poll === poll) poll.timer = setTimeout(() => void this.refresh(), POLL_INTERVAL_MS)
    }
  }
}
