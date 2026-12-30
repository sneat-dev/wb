import { signal } from '@angular/core'
import { TestBed } from '@angular/core/testing'
import { FETCH, FleetStore } from '@sneat/cockpit-fleet-data'
import { ReviewProgress } from './review-progress'
import { ReviewResolve } from './review-resolve'

const open = 'Review and resolve'
const preview = 'Preview selected targets'
const run = 'Confirm and run selected action'
const retry = 'Retry unconfirmed targets'
const worker = 'select[aria-label="Action worker"]'
const repository = 'select[aria-label="Target repository"]'
const kind = 'select[aria-label="Target type"]'
const review = { id: 'review.run', title: 'Review evidence', authorized: true, applicable: true }
const comment = { ...review, id: 'pr.comment', title: 'Comment on PR' }
const target = { kind: 'worktree', id: 'w1', repository: 'r1' }
const workers = [
  { id: 'local', build: 'current', busy: false },
  { id: 'other', build: 'current', busy: false },
  { id: 'occupied', build: 'current', busy: true },
]
const worktree = (id: string, task = id) => ({ id, repository: 'r1', task, branch: `fix/${id}`, route: 'local' })
const doc = {
  worktrees: [worktree('w1', 'Exact task'), { ...worktree('remote'), route: 'cached' }],
  repositories: [{ id: 'r1', route: 'local', name: 'org/repo' }],
  pull_requests: [] as { id: string; number: number; route: string; worktree?: string; repository?: string; branch?: string }[],
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no })
  return { promise, resolve, reject }
}

function required<T>(value: T | null | undefined): T {
  if (value == null) throw new Error('Expected the control or signal to be present')
  return value
}

type Responder = (path: string, init: RequestInit) => Response | Promise<Response> | undefined

async function setup(respond?: Responder, document = doc, owner = true) {
  const fetcher = vi.fn(async (url: string, init: RequestInit) => {
    const path = url.replace('/api/v1/cockpit/', '')
    const response = respond?.(path, init)
    if (response) return response
    if (path === 'review-resolve') return Response.json({ jobs: [], workers })
    if (path.startsWith('actions?')) return Response.json({ actions: [review] })
    if (path.endsWith('/preview')) {
      const { target } = JSON.parse(String(init.body))
      return Response.json({ token: `preview-${target.id}`, summary: `Inspect ${target.id}`, expires_at: 'tomorrow' })
    }
    throw new Error(`Unexpected request ${path}`)
  })
  const store = {
    session: signal({ principal: owner ? 'owner' : 'anonymous-local', capabilities: owner ? ['review.run'] : [] }),
    document: signal(document),
    repositoryName: () => 'org/repo',
  }
  TestBed.configureTestingModule({ providers: [
    { provide: FETCH, useValue: fetcher },
    { provide: FleetStore, useValue: store },
  ] })
  const fixture = TestBed.createComponent(ReviewResolve)
  const root = fixture.nativeElement as HTMLElement
  const settle = () => fixture.whenStable()
  await settle()
  const button = (label: string) => required(Array.from(root.querySelectorAll('button')).find((b) => b.textContent.trim() === label))
  const boxes = () => Array.from(root.querySelectorAll<HTMLInputElement>('[type=checkbox]'))
  const click = async (label: string) => { button(label).click(); await settle() }
  const check = async (i: number) => { boxes()[i].click(); await settle() }
  const change = async (selector: string, value: string) => {
    const element = required(root.querySelector<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>(selector))
    element.value = value
    element.dispatchEvent(new Event(element.tagName === 'SELECT' ? 'change' : 'input'))
    await settle()
  }
  return { root, fixture, fetcher, store, settle, button, click, boxes, check, change }
}

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
})

it('shows the sign-in hint and avoids private progress reads for an anonymous session', async () => {
  const { root, fetcher } = await setup(undefined, doc, false)
  expect(root.textContent).toContain('requires an owner session')
  expect(root.querySelector('button')).toBeNull()
  expect(fetcher).not.toHaveBeenCalled()
})

it('recovers the exact receipt after a lost POST and resumes only unacknowledged targets', async () => {
  const firstReply = deferred<Response>()
  const receipts = new Map<string, string>()
  const attempts: { idempotency_key: string; worker_id: string; target: typeof target; preview_token: string }[] = []
  const page = await setup((path, init) => {
    if (path.endsWith('/preview')) {
      const { target } = JSON.parse(String(init.body))
      return Response.json({ token: `preview-${target.id}`, confirmation: target.id, summary: target.id, expires_at: 'tomorrow' })
    }
    if (path !== 'actions/review.run/run') return
    const body = JSON.parse(String(init.body))
    attempts.push(body)
    const previous = receipts.get(body.idempotency_key)
    if (previous) return Response.json({ operation_id: previous })
    const operation = `op-${body.target.id}`
    receipts.set(body.idempotency_key, operation)
    if (body.target.id === 'w1') return firstReply.promise
    if (body.target.id === 'w2') throw new TypeError('Response lost')
    return Response.json({ operation_id: operation })
  }, { ...doc, worktrees: ['w1', 'w2', 'w3'].map((id) => worktree(id)) })
  await page.click(open)
  for (const index of [0, 1, 2]) await page.check(index)
  await page.click(preview)
  await page.change(worker, 'local')
  for (const [i, id] of ['w1', 'w2', 'w3'].entries()) {
    expect(page.button(run).disabled).toBe(true)
    const input = page.root.querySelectorAll<HTMLInputElement>('.assessment input')[i]
    input.value = id
    input.dispatchEvent(new Event('input'))
    await page.settle()
  }
  const submit = page.button(run)
  submit.click()
  submit.click() // A second event before Angular has rendered the disabled button.
  expect(attempts.map((a) => a.target.id)).toEqual(['w1'])
  firstReply.resolve(Response.json({ operation_id: 'op-w1' }))
  await page.settle()
  expect(page.root.textContent).toContain('Response lost')
  expect(page.root.textContent).toContain('1 of 3 submissions confirmed on local')
  expect(page.root.querySelector('.assessment')?.textContent).toContain('Submitted')
  expect(page.root.querySelector<HTMLSelectElement>(worker)?.disabled).toBe(true)
  expect(page.button(preview).disabled).toBe(true)
  expect(page.boxes()[0].matches(':disabled')).toBe(true)
  await page.click(open)
  await page.click(open)
  const clear = page.button('Clear selection and start over')
  page.button(retry).click()
  clear.click() // A stale control cannot clear the batch while a retry is in flight.
  await page.settle()
  expect(attempts.map((a) => a.target.id)).toEqual(['w1', 'w2', 'w2', 'w3'])
  expect(attempts[2]).toEqual(attempts[1])
  const prefix = attempts[0].idempotency_key.split(':')[0]
  expect(prefix).toBeTruthy()
  expect(attempts.map((a) => a.idempotency_key)).toEqual([0, 1, 1, 2].map((i) => `${prefix}:${i}`))
  expect(attempts.every((a) => a.worker_id === 'local')).toBe(true)
  expect(receipts.size).toBe(3)
  expect(page.root.querySelector('.assessment')).toBeNull()
  expect(page.root.textContent).toContain('0 selected')
})

it('keeps a slow preview alive past ten seconds and uses the separate poll deadline', async () => {
  const pending = deferred<Response>()
  const deadlines = new Map<AbortSignal, { budget: number; controller: AbortController }>()
  vi.spyOn(AbortSignal, 'timeout').mockImplementation((budget) => {
    const controller = new AbortController()
    deadlines.set(controller.signal, { budget, controller })
    return controller.signal
  })
  const page = await setup((path, init) => {
    if (path.endsWith('/preview')) {
      required(init.signal).addEventListener('abort', () => pending.reject(new Error('Preview timed out')))
      return pending.promise
    }
    return undefined
  })
  await page.click(open)
  await page.check(0)
  const start = page.button(preview)
  start.click()
  start.click()
  await page.settle()
  // Advance the captured deadlines deterministically while the preview is outstanding.
  for (const { budget, controller } of deadlines.values()) {
    if (budget <= 10_001) controller.abort()
  }
  const signalFor = (suffix: string) => required(page.fetcher.mock.calls.find(([url]) => url.endsWith(suffix))?.[1].signal)
  const pollSignal = signalFor('/review-resolve')
  const previewSignal = signalFor('/preview')
  expect(deadlines.get(pollSignal)?.budget).toBe(10_000)
  expect(pollSignal.aborted).toBe(true)
  expect(deadlines.get(previewSignal)?.budget).toBe(30_000)
  expect(previewSignal.aborted).toBe(false)
  expect(start.disabled).toBe(true)
  expect(page.fetcher.mock.calls.filter(([url]) => url.endsWith('/preview'))).toHaveLength(1)
  pending.resolve(Response.json({ token: 'slow-preview', summary: ['Inspected branch', 'Checked remote'], expires_at: 'tomorrow' }))
  await vi.waitFor(() => {
    page.fixture.detectChanges()
    expect(page.root.querySelector('pre')?.textContent).toBe('Inspected branch\nChecked remote')
  })
})

it('requires exact confirmations and sends only the previewed PR comment and target', async () => {
  const page = await setup((path) => {
    if (path.startsWith('actions?')) return Response.json({ actions: [review, comment] })
    if (path.endsWith('/preview')) return Response.json({ token: 'p', confirmation: 'repo#3', summary: 'Check comment', expires_at: 'tomorrow' })
    if (path.endsWith('/run')) return Response.json({ operation_id: 'op3' })
    return undefined
  }, { ...doc, pull_requests: [{ id: 'p3', number: 3, route: 'local', worktree: 'w1', branch: 'fix/one' }] })
  await page.click(open)
  await page.change(kind, 'pull_request')
  await page.check(0)
  await page.change('select:not([aria-label])', 'pr.comment')
  expect(page.root.textContent).toContain('commits arriving after')
  await page.change('textarea', 'Please recheck CI')
  await page.click(preview)
  await page.change('textarea', 'CI is green')
  expect(page.root.querySelector('.assessment')).toBeNull()
  await page.click(preview)
  expect(page.button(run).disabled).toBe(true)
  await page.change(worker, 'local')
  await page.change('.assessment input', 'repo#2')
  expect(page.button(run).disabled).toBe(true)
  await page.change('.assessment input', 'repo#3')
  expect(page.button(run).disabled).toBe(false)
  await page.click(run)
  const [[url, options]] = page.fetcher.mock.calls.filter(([url]) => url.endsWith('/run'))
  expect(url).toBe('/api/v1/cockpit/actions/pr.comment/run')
  expect(JSON.parse(String(options.body))).toEqual({
    parameters: { comment: 'CI is green' }, confirmation: 'repo#3', preview_token: 'p', worker_id: 'local',
    idempotency_key: expect.stringMatching(/:0$/), target: { kind: 'pull_request', id: 'p3' },
  })
})

it('clears a refused batch explicitly before choosing a new worker and key', async () => {
  const page = await setup((path) => {
    if (path.endsWith('/run')) return Response.json({ error: 'preview_expired' }, { status: 409 })
    return undefined
  })
  await page.click(open)
  for (const chosen of ['local', 'other']) {
    await page.check(0)
    await page.click(preview)
    await page.change(worker, chosen)
    await page.click(run)
    expect(page.root.textContent).toContain('Request failed (409). preview expired')
    await page.click('Clear selection and start over')
    expect(page.root.textContent).toContain('0 selected')
  }
  const bodies = page.fetcher.mock.calls.filter(([url]) => url.endsWith('/run')).map(([, init]) => JSON.parse(String(init.body)))
  expect(bodies.map((b) => b.worker_id)).toEqual(['local', 'other'])
  expect(bodies[0].idempotency_key).not.toBe(bodies[1].idempotency_key)
})

it('bounds large-fleet rendering and preserves selection across filters', async () => {
  const page = await setup(undefined, { ...doc, worktrees: Array.from({ length: 250 }, (_, i) => worktree(`w${i}`, `task-${i}`)) })
  await page.click(open)
  expect(page.boxes()).toHaveLength(100)
  expect(page.root.textContent).toContain('250 matching targets')
  await page.check(0)
  await page.change('input[type=search]', ' TASK-249 ')
  expect(page.boxes()).toHaveLength(1)
  expect(page.root.textContent).toContain('1 selected')
  await page.change('input[type=search]', '')
  expect(page.boxes()[0].checked).toBe(true)
  await page.check(0)
  expect(page.button(preview).disabled).toBe(true)
  // The target may disappear between selection and preview.
  await page.check(0)
  page.store.document.set({ ...doc, worktrees: [] })
  await page.settle()
  await page.click(preview)
  expect(page.root.textContent).toContain('Select between 1 and 20 exact targets')
  page.store.document.set({ ...doc, worktrees: Array.from({ length: 21 }, (_, i) => worktree(`w${i}`)) })
  await page.settle()
  for (const box of page.boxes().slice(1)) box.click()
  await page.settle()
  await page.click(preview)
  expect(page.root.textContent).toContain('21 selected')
  expect(page.root.textContent).toContain('Select between 1 and 20 exact targets')
  expect(page.fetcher.mock.calls.some(([, init]) => init.method === 'POST')).toBe(false)
})

it('loads local and legacy branches by repository and retries a failed branch read on reopen', async () => {
  let reads = 0
  const page = await setup((path) => {
    if (!path.startsWith('branches?')) return
    reads++
    if (reads === 1) return Response.json({ reason: 'Branches offline' }, { status: 503 })
    return Response.json({ branches: [
      { id: 'b1', name: 'legacy' }, { id: 'b2', name: 'local', scope: 'local' }, { id: 'b3', name: 'upstream', scope: 'remote' },
    ] })
  }, { ...doc, repositories: [...doc.repositories, { id: 'r2', name: 'another', route: 'local' }], worktrees: [...doc.worktrees, { ...worktree('w2'), repository: 'r2' }] })
  await page.click(open)
  await page.change(repository, 'r1')
  expect(page.root.textContent).toContain('Branches offline')
  await page.click(open)
  await page.click(open)
  await page.change(kind, 'branch')
  expect(page.boxes()).toHaveLength(2)
  expect(page.root.textContent).toContain('branch b1')
  expect(page.root.textContent).toContain('branch b2')
  expect(page.root.textContent).not.toContain('branch b3')
  await page.change(repository, 'r2')
  await page.change(repository, 'r1')
  await page.change(repository, '')
  expect(reads).toBe(3)
})

it.each(['refused', 'missing', 'unauthorized'])('rechecks the registry when a selected target is %s', async (scenario) => {
  const page = await setup((path) => {
    if (!path.startsWith('actions?')) return
    if (path.includes('w1')) return Response.json({ actions: [review] })
    const actions = scenario === 'missing' ? [] : [{ ...review, authorized: scenario !== 'unauthorized', applicable: false, reason: 'Target has changed' }]
    return Response.json({ actions })
  }, { ...doc, worktrees: [worktree('w1'), worktree('w2')] })
  await page.click(open)
  await page.check(0)
  await page.check(1)
  const option = required(page.root.querySelector<HTMLOptionElement>('select:not([aria-label]) option'))
  expect(option.disabled).toBe(true)
  expect(option.textContent).toContain(scenario === 'missing' ? 'Unavailable for one or more' : 'Target has changed')
  await page.click(preview)
  expect(page.root.querySelector('[role=alert]')?.textContent).toContain(scenario === 'missing' ? 'unavailable for this target' : 'Target has changed')
  expect(page.root.querySelector('.assessment')).toBeNull()
  expect(page.fetcher.mock.calls.some(([url]) => url.endsWith('/run'))).toBe(false)
})

it.each(['success', 'failure'])('ignores a late registry %s after the selection changes', async (outcome) => {
  const stale = deferred<Response>()
  let reads = 0
  const page = await setup((path) => {
    if (!path.startsWith('actions?')) return
    if (++reads === 1) return stale.promise
    return Response.json({ actions: [comment] })
  })
  await page.click(open)
  await page.check(0)
  await page.check(0)
  await page.check(0)
  if (outcome === 'success') stale.resolve(Response.json({ actions: [review] }))
  else stale.reject(new Error('Old request failed'))
  await stale.promise.catch(() => undefined)
  await page.settle()
  expect(page.root.querySelector('textarea')).not.toBeNull()
  expect(page.root.querySelector('[role=alert]')).toBeNull()
})

it('reports a registry failure even when its response is not JSON', async () => {
  const page = await setup((path) => path.startsWith('actions?') ? new Response('offline', { status: 502 }) : undefined)
  await page.click(open)
  await page.check(0)
  expect(page.root.querySelector('[role=alert]')?.textContent).toContain('Request failed (502). Refresh the preview')
})

it('restores task progress from durable jobs and excludes unrelated target identities', async () => {
  const items = [
    { task: 'Exact task', state: 'queued', progress: 'Waiting for local' },
    { target, state: 'running', progress: 'Checking remote evidence' },
    { target: { kind: 'pull_request', id: 'p1' }, state: 'completed', output: 'Safe to retain' },
    { task: 'Exact task', state: 'failed', error: 'Worker refused changed branch' },
    { target: { kind: 'branch', id: 'w1' }, state: 'queued' },
    { target: { kind: 'worktree', id: 'other' }, state: 'queued' },
    { state: 'queued' },
  ].map((item, index) => ({ ...item, operation_id: String(index), label: `Item ${index}` }))
  const page = await setup((path) => path === 'review-resolve' ? Response.json({
    jobs: [{ id: 'job', authority: 'review.run', status: 'running', items }, { id: 'empty', items: [] }], workers: [],
  }) : undefined, { ...doc, pull_requests: [
    { id: 'p1', route: 'local', number: 1, worktree: 'w1' },
    { id: 'p2', route: 'local', number: 2 },
    { id: 'cached-pr', route: 'cached', number: 3 },
  ] })
  page.fixture.componentRef.setInput('task', 'Exact task')
  await page.settle()
  expect(page.root.textContent).toContain('4 items · 1 queued · 1 running · 1 finished · 1 need attention')
  expect(page.root.textContent).toContain('Waiting for local')
  expect(page.root.textContent).toContain('Checking remote evidence')
  expect(page.root.textContent).toContain('Safe to retain')
  expect(page.root.querySelector('[role=alert]')?.textContent).toContain('Worker refused changed branch')
  expect(page.root.querySelectorAll('.job')).toHaveLength(1)
  await page.click(open)
  expect(page.root.textContent).toContain('No local worker is registered')
  expect(page.fetcher.mock.calls.every(([, options]) => !options.method)).toBe(true)
})

it('keeps queued progress through a transient poll failure and renders the next worker result', async () => {
  let reads = 0
  const page = await setup(() => {
    if (++reads === 2) return new Response('', { status: 503 })
    const item = reads === 1 ? { state: 'queued', progress: 'Waiting for local' } : { state: 'failed', error: 'Target changed before execution' }
    return Response.json({ jobs: [{ id: 'job', authority: 'review.run', status: item.state, items: [{ ...item, label: 'Task', operation_id: 'op' }] }], workers })
  })
  await vi.waitFor(() => {
    page.fixture.detectChanges()
    expect(page.root.textContent).toContain('Waiting for local')
  })
  vi.useFakeTimers()
  await TestBed.inject(ReviewProgress).refresh()
  page.fixture.detectChanges()
  expect(page.root.textContent).toContain('could not be refreshed (503)')
  expect(page.root.textContent).toContain('1 queued')
  await vi.advanceTimersByTimeAsync(2000)
  page.fixture.detectChanges()
  expect(page.root.textContent).not.toContain('could not be refreshed')
  expect(page.root.textContent).toContain('Target changed before execution')
  expect(page.root.textContent).toContain('1 need attention')
})

it('avoids the review endpoint when an owner lacks the review capability', async () => {
  const page = await setup(undefined, doc, false)
  page.store.session.set({ principal: 'owner', capabilities: ['fleet.read'] })
  await page.settle()
  expect(page.fetcher).not.toHaveBeenCalled()
  expect(page.root.querySelector('button')).toBeNull()
})

it('stops private reads immediately when the owner session ends', async () => {
  const page = await setup()
  const progress = TestBed.inject(ReviewProgress)
  await vi.waitFor(() => expect(progress.snapshot().workers).toEqual(workers))
  page.store.session.set({ principal: 'anonymous-local', capabilities: [] })
  await progress.refresh()
  await page.settle()
  expect(page.fetcher).toHaveBeenCalledTimes(1)
  expect(page.root.textContent).toContain('requires an owner session')
  expect(progress.snapshot()).toEqual({ jobs: [], workers: [] })
})

it.each(['success', 'failure'])('discards late progress %s when its last owner view closes', async (outcome) => {
  const pending = deferred<Response>()
  let reads = 0
  const page = await setup(() => ++reads === 1 ? Response.json({ jobs: [], workers }) : pending.promise)
  const progress = TestBed.inject(ReviewProgress)
  const panel = TestBed.createComponent(ReviewResolve)
  await panel.whenStable()
  await vi.waitFor(() => expect(progress.snapshot().workers).toEqual(workers))
  expect(page.fetcher).toHaveBeenCalledTimes(1)
  const inFlight = progress.refresh()
  await progress.refresh()
  expect(page.fetcher).toHaveBeenCalledTimes(2)
  page.fixture.destroy()
  TestBed.tick()
  panel.destroy()
  TestBed.tick()
  await progress.refresh()
  if (outcome === 'success') pending.resolve(Response.json({ jobs: [{ id: 'old' }], workers }))
  else pending.reject(new Error('Old owner request failed'))
  await inFlight
  expect(progress.snapshot()).toEqual({ jobs: [], workers: [] })
  expect(progress.error()).toBe('')
  expect(page.fetcher).toHaveBeenCalledTimes(2)
})

describe('how often the queue is read', () => {
  const FAST = 2_000
  const SLOW = 15_000
  const jobsIn = (state: string) => [{ id: 'job', authority: 'review.run', status: state, items: [{ state, label: 'Task', operation_id: 'op' }] }]
  const show = (visibility: 'visible' | 'hidden') => {
    Object.defineProperty(document, 'visibilityState', { value: visibility, configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
  }
  const advance = (ms: number) => vi.advanceTimersByTimeAsync(ms)

  /** The Tasks page of an owner, opened with a clock that only the test moves: the page renders on that clock too. */
  async function openedWith(respond: Responder) {
    vi.useFakeTimers()
    const [page] = await Promise.all([setup(respond), advance(0)])
    return { ...page, progress: TestBed.inject(ReviewProgress) }
  }

  /** The same over a queue whose jobs `queue.jobs` holds, after its first read. */
  async function opened(jobs: unknown[]) {
    const queue = { jobs }
    return { ...(await openedWith(() => Response.json({ jobs: queue.jobs, workers }))), queue }
  }

  it.each(['queued', 'running'])('reads every two seconds while a job is %s, and slowly once it has ended', async (state) => {
    const { fetcher, queue } = await opened(jobsIn(state))
    expect(fetcher).toHaveBeenCalledTimes(1)
    await advance(FAST)
    expect(fetcher).toHaveBeenCalledTimes(2)
    queue.jobs = jobsIn('completed')
    await advance(FAST)
    expect(fetcher).toHaveBeenCalledTimes(3)
    await advance(SLOW - 1)
    expect(fetcher).toHaveBeenCalledTimes(3)
    await advance(1)
    expect(fetcher).toHaveBeenCalledTimes(4)
  })

  it('reads an idle queue slowly, and quickly again as soon as work started elsewhere shows', async () => {
    const { fetcher, queue, progress } = await opened([])
    queue.jobs = jobsIn('queued')
    await advance(SLOW - 1)
    expect(fetcher).toHaveBeenCalledTimes(1)
    await advance(1)
    expect(fetcher).toHaveBeenCalledTimes(2)
    expect(progress.snapshot().jobs).toHaveLength(1)
    await advance(FAST)
    expect(fetcher).toHaveBeenCalledTimes(3)
  })

  it('reads nothing in a hidden tab, keeps what it showed, and reads once at once when the tab is visible again', async () => {
    const { fetcher, progress } = await opened(jobsIn('running'))
    show('hidden')
    await advance(10 * SLOW)
    await progress.refresh()
    expect(fetcher).toHaveBeenCalledTimes(1)
    expect(progress.snapshot().jobs).toHaveLength(1)
    show('visible')
    await advance(0)
    expect(fetcher).toHaveBeenCalledTimes(2)
    await advance(FAST)
    expect(fetcher).toHaveBeenCalledTimes(3)
  })

  it('schedules no further read when the tab is hidden while one is out', async () => {
    const pending = deferred<Response>()
    const { fetcher, progress } = await openedWith(() => pending.promise)
    show('hidden')
    pending.resolve(Response.json({ jobs: jobsIn('running'), workers }))
    await advance(10 * SLOW)
    expect(fetcher).toHaveBeenCalledTimes(1)
    expect(progress.snapshot().jobs).toHaveLength(1)
  })

  it('waits for a page that was opened in a hidden tab to be seen before the first read', async () => {
    show('hidden')
    const { fetcher } = await opened([])
    await advance(10 * SLOW)
    expect(fetcher).not.toHaveBeenCalled()
    show('visible')
    await advance(0)
    expect(fetcher).toHaveBeenCalledTimes(1)
  })

  it('reads again at once after a read that was out when a refresh was asked for, so a job just submitted shows', async () => {
    const early = deferred<Response>()
    let reads = 0
    const { fetcher, progress } = await openedWith(() => (++reads === 1 ? early.promise : Response.json({ jobs: jobsIn('queued'), workers })))
    await progress.refresh()
    expect(fetcher).toHaveBeenCalledTimes(1)
    early.resolve(Response.json({ jobs: [], workers }))
    await advance(1)
    expect(fetcher).toHaveBeenCalledTimes(2)
    expect(progress.snapshot().jobs).toHaveLength(1)
  })

  it('stops listening for the tab once the application is gone', async () => {
    const { fetcher } = await opened([])
    const removed = vi.spyOn(document, 'removeEventListener')
    TestBed.resetTestingModule()
    expect(removed.mock.calls.map(([type]) => type)).toContain('visibilitychange')
    show('visible')
    await advance(SLOW)
    expect(fetcher).toHaveBeenCalledTimes(1)
  })
})
