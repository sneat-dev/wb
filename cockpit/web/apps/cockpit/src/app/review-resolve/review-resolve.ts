import { ChangeDetectionStrategy, Component, computed, DestroyRef, inject, input, signal } from '@angular/core'
import { FETCH, FleetStore } from '@sneat/dev-desk-fleet-data'
 import { ReviewProgress } from './review-progress'

interface Target { kind: 'worktree' | 'branch' | 'pull_request'; id: string; repository?: string }
interface Choice { target: Target; label: string; task?: string }
interface Action { id: string; title: string; applicable: boolean; authorized: boolean; reason?: string }
interface Preview { token: string; summary: string | string[]; confirmation?: string; expires_at: string }
interface Prepared { choice: Choice; action: Action; preview: Preview; confirmation: string; key: string; submitted?: boolean }
const PATH = '/api/v1/cockpit/'

/** Explicit targets, server previews and durable worker receipts; never a shell-command editor. */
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
  protected readonly owner = computed(() => this.store.session()?.principal === 'owner')
  protected readonly opened = signal(false)
  private readonly progress=inject(ReviewProgress)
 protected readonly snapshot=this.progress.snapshot
 protected readonly progressError=this.progress.error
 protected readonly jobs=computed(()=>this.task()===undefined?this.snapshot().jobs:this.snapshot().jobs.map((job)=>({...job,items:job.items.filter((item)=>item.task===this.task()||this.choices().some((choice)=>choice.target.id===item.target?.id))})).filter((job)=>job.items.length>0))
  protected readonly branches = signal<Choice[]>([])
  protected readonly choices = computed<Choice[]>(() => {
    const doc = this.store.document()
    return [
      ...doc.worktrees.filter((w) => w.route === 'local').map((w) => ({ target: { kind: 'worktree' as const, id: w.id, repository: w.repository }, label: `${w.task} · ${w.branch} · ${this.store.repositoryName(w.repository)} · worktree ${w.id}`, task: w.task })),
      ...this.branches(),
      ...doc.pull_requests.filter((p) => p.route === 'local').map((p) => ({ target: { kind: 'pull_request' as const, id: p.id, repository: p.repository }, label: `${this.store.repositoryName(p.repository)} #${p.number} · ${p.branch ?? ''} · pull request ${p.id}`, task: doc.worktrees.find((w) => w.id === p.worktree)?.task })),
    ].filter((c) => this.task() === undefined || c.task === this.task())
  })
  protected readonly query = signal('')
 protected readonly kind = signal('')
 protected readonly repository = signal('')
 protected readonly visible = computed(() => this.choices().filter((choice) => (!this.kind() || choice.target.kind === this.kind()) && (!this.repository() || choice.target.repository === this.repository()) && choice.label.toLowerCase().includes(this.query().trim().toLowerCase())))
 protected readonly counts = computed(() => {const items=this.jobs().flatMap((job)=>job.items);return {total:items.length, queued:items.filter((item)=>item.state==='queued').length,running:items.filter((item)=>item.state==='running').length,finished:items.filter((item)=>item.state==='completed').length,attention:items.filter((item)=>!['queued','running','completed'].includes(item.state)).length}})
 protected readonly selected = signal<ReadonlySet<string>>(new Set())
  protected readonly authority = signal('review.run')
  protected readonly actions = signal<Action[]>([])
  protected readonly worker = signal('')
  protected readonly comment = signal('')
  protected readonly prepared = signal<Prepared[]>([])
  protected readonly busy = signal(false)
  protected readonly error = signal('')
  constructor() {
    this.progress.retain()
    inject(DestroyRef).onDestroy(()=>this.progress.release())
  }

  protected toggle(choice: Choice, checked: boolean): void {
    const next = new Set(this.selected())
    if (checked) next.add(this.key(choice)); else next.delete(this.key(choice))
    this.selected.set(next)
    this.prepared.set([])
    void this.discover()
  }
  private discovery = 0
  private async discover(): Promise<void> {
    const revision = ++this.discovery
    this.actions.set([])
    try {
      const choices = this.choices().filter((c) => this.selected().has(this.key(c)))
      const registries = await Promise.all(choices.map((choice) => this.request<{ actions: Action[] }>(`actions?target=${encodeURIComponent(this.key(choice))}&repository=${encodeURIComponent(choice.target.repository ?? '')}`)))
      if (revision !== this.discovery) return
      const all = registries[0]?.actions ?? []
      this.actions.set(all.map((action) => {
        const peers = registries.map((r) => r.actions.find((a) => a.id === action.id))
        const refused = peers.find((a) => !a?.authorized || !a.applicable)
        return peers.every((a) => a?.authorized && a.applicable) ? action : { ...action, applicable: false, reason: refused?.reason ?? 'Unavailable for one or more selected targets.' }
      }))
      if (!all.some((a) => a.id === this.authority()) && all[0]) this.authority.set(all[0].id)
    } catch (error) { if (revision === this.discovery) this.error.set(String(error)) }
  }
  protected key(choice: Choice): string { return `${choice.target.kind}:${choice.target.id}` }
  protected text(event: Event): string { return (event.target as HTMLInputElement).value }
  protected checked(event: Event): boolean { return (event.target as HTMLInputElement).checked }
  protected changeAuthority(value: string): void { this.authority.set(value); this.prepared.set([]) }
  protected changeComment(value: string): void { this.comment.set(value); this.prepared.set([]) }
  protected confirm(item: Prepared, value: string): void { this.prepared.update((items) => items.map((p) => p === item ? { ...p, confirmation: value } : p)) }
  protected ready(): boolean { return this.prepared().length > 0 && this.prepared().every((p) => p.submitted || !p.preview.confirmation || p.confirmation === p.preview.confirmation) }

  private async request<T>(path: string, body?: unknown): Promise<T> {
    const response = await this.fetch(PATH + path, { ...(body === undefined ? {} : { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }), signal: AbortSignal.timeout(30_000) })
    if (!response.ok) {
      const failure = await response.json().catch(() => null) as {reason?:unknown;error?:unknown}|null
      const reason = typeof failure?.reason === 'string' ? failure.reason : typeof failure?.error === 'string' ? failure.error.replace(/_/g,' ') : 'Refresh the preview before retrying if the target changed.'
      throw new Error(`Request failed (${response.status}). ${reason}`)
    }
    return response.json() as Promise<T>
  }
  private async refresh(): Promise<void> { await this.progress.refresh() }
  protected async open(): Promise<void> {
    this.opened.set(!this.opened())
    if (!this.opened()) return
    if (this.repository()) await this.loadBranches(this.repository())
  }
  protected async filterRepository(repository: string): Promise<void> {
    this.repository.set(repository)
    if (repository) await this.loadBranches(repository)
  }
  private async loadBranches(repository: string): Promise<void> {
    if (this.branches().some((branch)=>branch.target.repository===repository)) return
    try {
      const result = await this.request<{branches:{id:string;name:string;task?:string;scope?:string}[]}>(`branches?repository=${encodeURIComponent(repository)}`)
      const name=this.store.repositoryName(repository)
      this.branches.update((previous)=>[...previous.filter((branch)=>branch.target.repository!==repository),...result.branches.filter((branch)=>branch.scope===undefined||branch.scope==='local').map((branch)=>({target:{kind:'branch' as const,id:branch.id,repository},label:`${name} · ${branch.name} · branch ${branch.id}`,task:branch.task}))])
    } catch (error) { this.error.set(String(error)) }
  }
  protected async preview(): Promise<void> {
    this.busy.set(true); this.error.set(''); this.prepared.set([])
    try {
      const choices = this.choices().filter((c) => this.selected().has(this.key(c)))
      if (choices.length === 0 || choices.length > 20) throw new Error('Select between 1 and 20 exact targets.')
      const prepared: Prepared[] = []
      const batch = crypto.randomUUID()
      for (const choice of choices) {
        const target = choice.target
        const registry = await this.request<{ actions: Action[] }>(`actions?target=${encodeURIComponent(this.key(choice))}&repository=${encodeURIComponent(target.repository ?? '')}`)
        const action = registry.actions.find((a) => a.id === this.authority())
        if (!action?.authorized || !action.applicable) throw new Error(`${choice.label}: ${action?.reason ?? 'This action is unavailable for this target.'}`)
        const preview = await this.request<Preview>(`actions/${action.id}/preview`, { target, parameters: this.parameters() })
        prepared.push({ choice, action, preview, confirmation: '', key: `${batch}:${prepared.length}` })
      }
      this.prepared.set(prepared)
    } catch (error) { this.error.set(String(error)) }
    finally { this.busy.set(false) }
  }
  private parameters(): object { return this.authority() === 'pr.comment' ? { comment: this.comment() } : {} }
  protected async run(): Promise<void> {
    if (!this.ready() || !this.worker()) return
    this.busy.set(true); this.error.set('')
    try {
      for (const item of this.prepared()) {
        if (item.submitted) continue
        await this.request(`actions/${item.action.id}/run`, { target: item.choice.target, parameters: this.parameters(), worker_id: this.worker(), idempotency_key: item.key, preview_token: item.preview.token, confirmation: item.confirmation })
        item.submitted = true
      }
      this.prepared.set([]); this.selected.set(new Set()); await this.refresh()
    } catch (error) { this.error.set(String(error)); await this.refresh() }
    finally { this.busy.set(false) }
  }
}
