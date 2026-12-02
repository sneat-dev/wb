import { ChangeDetectionStrategy, Component, computed, DestroyRef, inject, input, signal } from '@angular/core'
import { FETCH, FleetStore } from '@sneat/dev-desk-fleet-data'
import { ReviewProgress } from './review-progress'

interface Target {
  kind: 'worktree' | 'branch' | 'pull_request'
  id: string
  repository?: string
}

interface Choice {
  target: Target
  label: string
  task?: string
}

interface Action {
  id: string
  title: string
  applicable: boolean
  authorized: boolean
  reason?: string
}

interface Preview {
  token: string
  summary: string | string[]
  confirmation?: string
  expires_at: string
}

interface Prepared {
  choice: Choice
  action: Action
  preview: Preview
  parameters: { comment?: string }
  confirmation: string
  key: string
}

interface Submission {
  worker: string
  requests: { path: string; body: object }[]
}

interface Branch {
  id: string
  name: string
  task?: string
  scope?: string
}

const PATH = '/api/v1/cockpit/'
// Preview and run may each spend 20s assessing a target on the daemon.
// Allow another 10s for transport and response handling on each request.
const ACTION_DEADLINE_MS = 30_000
const MAX_TARGETS = 20

@Component({
  selector: 'app-review-resolve',
  templateUrl: './review-resolve.html',
  styleUrl: './review-resolve.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class ReviewResolve {
  readonly task = input<string>()
  protected readonly store = inject(FleetStore)
  private readonly fetch = inject(FETCH)
  private readonly progress = inject(ReviewProgress)
  protected readonly snapshot = this.progress.snapshot
  protected readonly progressError = this.progress.error
  protected readonly owner = computed(() => this.store.session()?.principal === 'owner')
  protected readonly opened = signal(false)
  private readonly branches = signal<Choice[]>([])
  private readonly choices = computed<Choice[]>(() => {
    const doc = this.store.document()
    const worktrees = doc.worktrees.filter((w) => w.route === 'local').map((w): Choice => ({
      target: { kind: 'worktree', id: w.id, repository: w.repository },
      label: `${w.task} · ${w.branch} · ${this.store.repositoryName(w.repository)} · worktree ${w.id}`,
      task: w.task,
    }))
    const pulls = doc.pull_requests.filter((p) => p.route === 'local').map((p): Choice => ({
      target: { kind: 'pull_request', id: p.id, repository: p.repository },
      label: `${this.store.repositoryName(p.repository)} #${p.number} · ${p.branch ?? ''} · pull request ${p.id}`,
      task: doc.worktrees.find((w) => w.id === p.worktree)?.task,
    }))
    const choices = [...worktrees, ...this.branches(), ...pulls]
    const task = this.task()
    return task === undefined ? choices : choices.filter((choice) => choice.task === task)
  })

  protected readonly jobs = computed(() => {
    const task = this.task()
    const jobs = this.snapshot().jobs
    if (task === undefined) return jobs
    return jobs.map((job) => ({
      ...job,
      items: job.items.filter((item) => item.task === task || this.choices().some(({ target }) =>
        target.kind === item.target?.kind && target.id === item.target.id)),
    })).filter((job) => job.items.length > 0)
  })
  protected readonly counts = computed(() => {
    const counts = { total: 0, queued: 0, running: 0, finished: 0, attention: 0 }
    for (const job of this.jobs()) {
      for (const item of job.items) {
        counts.total++
        switch (item.state) {
          case 'queued': counts.queued++; break
          case 'running': counts.running++; break
          case 'completed': counts.finished++; break
          default: counts.attention++
        }
      }
    }
    return counts
  })
  protected readonly query = signal('')
  protected readonly kind = signal('')
  protected readonly repository = signal('')
  protected readonly visible = computed(() => {
    const term = this.query().trim().toLowerCase()
    return this.choices().filter(({ target, label }) =>
      (!this.kind() || target.kind === this.kind()) &&
      (!this.repository() || target.repository === this.repository()) &&
      label.toLowerCase().includes(term))
  })
  protected readonly selected = signal<ReadonlySet<string>>(new Set())
  private readonly selectedChoices = computed(() => this.choices().filter((c) => this.selected().has(this.key(c))))
  protected readonly authority = signal('review.run')
  protected readonly actions = signal<Action[]>([])
  protected readonly worker = signal('')
  protected readonly comment = signal('')
  protected readonly prepared = signal<Prepared[]>([])
  protected readonly busy = signal(false)
  protected readonly error = signal('')
  protected readonly acknowledged = signal(0)
  // Freeze each wire request before sending anything. Replaying the same body
  // lets the daemon recover its receipt when a POST response was lost.
  protected readonly batch = signal<Submission | undefined>(undefined)
  protected readonly locked = computed(() => this.busy() || !!this.batch())
  protected readonly ready = computed(() => this.prepared().length > 0 && this.prepared().every(
    (item) => !item.preview.confirmation || item.confirmation === item.preview.confirmation))
  private discovery = 0

  constructor() {
    this.progress.retain()
    inject(DestroyRef).onDestroy(() => this.progress.release())
  }

  protected key(choice: Choice): string {
    return `${choice.target.kind}:${choice.target.id}`
  }

  protected toggle(choice: Choice, checked: boolean): void {
    const next = new Set(this.selected())
    if (checked) next.add(this.key(choice))
    else next.delete(this.key(choice))
    this.selected.set(next)
    this.prepared.set([])
    void this.discover()
  }

  private registry(choice: Choice): Promise<{ actions: Action[] }> {
    const target = encodeURIComponent(this.key(choice))
    const repository = encodeURIComponent(choice.target.repository ?? '')
    return this.request(`actions?target=${target}&repository=${repository}`)
  }

  private async discover(): Promise<void> {
    const revision = ++this.discovery
    this.actions.set([])
    this.error.set('')
    try {
      const registries = await Promise.all(this.selectedChoices().map((choice) => this.registry(choice)))
      if (revision !== this.discovery) return
      const actions = registries[0]?.actions ?? []
      this.actions.set(actions.map((action) => {
        for (const registry of registries) {
          const peer = registry.actions.find((a) => a.id === action.id)
          if (!peer?.authorized || !peer.applicable) {
            return { ...action, applicable: false, reason: peer?.reason ?? 'Unavailable for one or more selected targets.' }
          }
        }
        return action
      }))
      if (actions.length && !actions.some((a) => a.id === this.authority())) this.authority.set(actions[0].id)
    } catch (error) {
      if (revision === this.discovery) this.error.set(String(error))
    }
  }

  protected changeAuthority(value: string): void {
    this.authority.set(value)
    this.prepared.set([])
  }

  protected changeComment(value: string): void {
    this.comment.set(value)
    this.prepared.set([])
  }

  protected confirm(item: Prepared, value: string): void {
    this.prepared.update((items) => items.map((p) => p === item ? { ...p, confirmation: value } : p))
  }

  private async request<T>(path: string, body?: unknown): Promise<T> {
    const options: RequestInit = { signal: AbortSignal.timeout(ACTION_DEADLINE_MS) }
    if (body !== undefined) {
      options.method = 'POST'
      options.headers = { 'Content-Type': 'application/json' }
      options.body = JSON.stringify(body)
    }
    const response = await this.fetch(PATH + path, options)
    if (!response.ok) {
      const failure = await response.json().catch(() => null)
      let reason = 'Refresh the preview before retrying if the target changed.'
      if (typeof failure?.reason === 'string') reason = failure.reason
      else if (typeof failure?.error === 'string') reason = failure.error.replace(/_/g, ' ')
      throw new Error(`Request failed (${response.status}). ${reason}`)
    }
    return response.json()
  }

  protected open(): void {
    this.opened.update((opened) => !opened)
    if (this.opened() && this.repository()) void this.loadBranches(this.repository())
  }

  protected filterRepository(repository: string): void {
    this.repository.set(repository)
    if (repository) void this.loadBranches(repository)
  }

  private async loadBranches(repository: string): Promise<void> {
    if (this.branches().some((branch) => branch.target.repository === repository)) return
    this.error.set('')
    try {
      const result = await this.request<{ branches: Branch[] }>(`branches?repository=${encodeURIComponent(repository)}`)
      const name = this.store.repositoryName(repository)
      const choices = result.branches.filter((b) => b.scope === undefined || b.scope === 'local').map((b): Choice => ({
        target: { kind: 'branch', id: b.id, repository },
        label: `${name} · ${b.name} · branch ${b.id}`,
        task: b.task,
      }))
      this.branches.update((previous) => [...previous.filter((b) => b.target.repository !== repository), ...choices])
    } catch (error) {
      this.error.set(String(error))
    }
  }

  protected async preview(): Promise<void> {
    if (this.locked()) return
    this.busy.set(true)
    this.error.set('')
    this.prepared.set([])
    try {
      const choices = this.selectedChoices()
      if (!choices.length || choices.length > MAX_TARGETS) throw new Error('Select between 1 and 20 exact targets.')
      const prepared: Prepared[] = []
      const batch = crypto.randomUUID()
      const authority = this.authority()
      const parameters = authority === 'pr.comment' ? { comment: this.comment() } : {}
      for (const choice of choices) {
        const { actions } = await this.registry(choice)
        const action = actions.find((a) => a.id === authority)
        if (!action?.authorized || !action.applicable) {
          throw new Error(`${choice.label}: ${action?.reason ?? 'This action is unavailable for this target.'}`)
        }
        const preview = await this.request<Preview>(`actions/${action.id}/preview`, { target: choice.target, parameters })
        prepared.push({ choice, action, preview, parameters, confirmation: '', key: `${batch}:${prepared.length}` })
      }
      this.prepared.set(prepared)
    } catch (error) {
      this.error.set(String(error))
    } finally {
      this.busy.set(false)
    }
  }

  protected async run(): Promise<void> {
    if (this.busy() || !this.ready() || !this.worker()) return
    this.busy.set(true)
    this.error.set('')
    try {
      let batch = this.batch()
      if (!batch) {
        const worker = this.worker()
        const requests = this.prepared().map((item) => ({
          path: `actions/${item.action.id}/run`,
          body: {
            target: item.choice.target,
            parameters: item.parameters,
            worker_id: worker,
            idempotency_key: item.key,
            preview_token: item.preview.token,
            confirmation: item.confirmation,
          },
        }))
        batch = { worker, requests }
        this.batch.set(batch)
      }
      for (const request of batch.requests.slice(this.acknowledged())) {
        await this.request(request.path, request.body)
        this.acknowledged.update((count) => count + 1)
      }
      this.clearBatch()
    } catch (error) {
      this.error.set(String(error))
    } finally {
      await this.progress.refresh()
      this.busy.set(false)
    }
  }

  protected discard(): void {
    if (!this.busy()) this.clearBatch()
  }

  private clearBatch(): void {
    ++this.discovery
    this.batch.set(undefined)
    this.acknowledged.set(0)
    this.prepared.set([])
    this.selected.set(new Set())
    this.actions.set([])
    this.error.set('')
  }
}
