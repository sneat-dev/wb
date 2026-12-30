import { DOCUMENT } from '@angular/common'
import { DestroyRef, Injectable, computed, effect, inject, signal } from '@angular/core'
import { FETCH, FleetStore } from '@sneat/cockpit-fleet-data'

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
/** The wait before the next read while a job is queued or running. */
const ACTIVE_INTERVAL_MS = 2_000
/** The wait otherwise, that of a complete fleet document: work started elsewhere still shows. */
const IDLE_INTERVAL_MS = 15_000

interface Poll {
  pending: boolean
  /** A refresh was asked for while a read was out: that read may be older than what the caller changed, so another follows at once. */
  again: boolean
  timer?: ReturnType<typeof setTimeout>
}

/**
 * The task list and any open panels share one owner-only polling loop. It reads when the first of them opens and
 * when the browser tab becomes visible, quickly while a job is active and slowly otherwise, and never in a hidden tab.
 */
@Injectable({ providedIn: 'root' })
export class ReviewProgress {
  private readonly fetch = inject(FETCH)
  private readonly store = inject(FleetStore)
  private readonly doc = inject(DOCUMENT)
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
    const changed = (): void => {
      if (this.hidden()) clearTimeout(this.poll?.timer)
      else void this.refresh()
    }
    this.doc.addEventListener('visibilitychange', changed)
    inject(DestroyRef).onDestroy(() => this.doc.removeEventListener('visibilitychange', changed))
    effect((onCleanup) => {
      if (!this.enabled()) return
      const poll: Poll = { pending: false, again: false }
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

  /** Reads the queue now; in a hidden tab the read waits until the tab is visible. */
  async refresh(): Promise<void> {
    const poll = this.poll
    if (!poll || !this.enabled() || this.hidden()) return
    if (poll.pending) {
      poll.again = true
      return
    }
    clearTimeout(poll.timer)
    poll.pending = true
    poll.again = false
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
      if (this.poll === poll && !this.hidden()) poll.timer = setTimeout(() => void this.refresh(), poll.again ? 0 : this.interval())
    }
  }

  private hidden(): boolean {
    return this.doc.visibilityState === 'hidden'
  }

  private interval(): number {
    const active = this.snapshot().jobs.some((job) => job.items.some((item) => item.state === 'queued' || item.state === 'running'))
    return active ? ACTIVE_INTERVAL_MS : IDLE_INTERVAL_MS
  }
}
