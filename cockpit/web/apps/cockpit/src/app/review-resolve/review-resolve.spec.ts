import { signal } from '@angular/core'
import { TestBed } from '@angular/core/testing'
import { FETCH, FleetStore } from '@sneat/dev-desk-fleet-data'
import { ReviewResolve } from './review-resolve'

const target = { kind: 'worktree', id: 'w1', repository: 'r1' }
const jobs = [{ id: 'durable-job', authority:'review.run', status: 'running', items: [{ label: 'Exact task', state: 'running', progress: 'Checking remote evidence', operation_id: 'op1' }] }]
async function setup(owner = true, responder?: (path: string, init?: RequestInit) => Response) {
  const fetcher = vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => responder?.(String(path), init) ?? Response.json({ jobs, workers: [{ id: 'native-codex', build: 'current', busy: false }] }))
  const store = { session: signal({ principal: owner ? 'owner' : 'anonymous-local' }), document: signal({ worktrees: [{ id: 'w1', repository: 'r1', task: 'Exact task', branch: 'fix/one', route: 'local' }, { id: 'remote', repository: 'r1', task: 'Exact task', branch: 'remote', route: 'ssh' }], repositories: [], pull_requests: [] }), repositoryName: () => 'org/repo' }
  TestBed.configureTestingModule({ providers: [{ provide: FETCH, useValue: fetcher }, { provide: FleetStore, useValue: store }] })
  const fixture = TestBed.createComponent(ReviewResolve)
  await fixture.whenStable()
  return { fixture, root: fixture.nativeElement as HTMLElement, fetcher }
}
const button = (root: HTMLElement, label: string) => [...root.querySelectorAll('button')].find((b) => b.textContent?.trim() === label) as HTMLButtonElement
const change = (element: HTMLInputElement | HTMLSelectElement, value: string) => { element.value = value; element.dispatchEvent(new Event('change')) }

describe('ReviewResolve', () => {
  it('does not expose owner actions or read worker history to anonymous readers', async () => {
    const { root, fetcher } = await setup(false)
    expect(root.textContent).toContain('requires an owner session')
    expect(fetcher).not.toHaveBeenCalled()
  })

  it('restores durable per-item worker progress on page load without starting work', async () => {
    const { root, fixture, fetcher } = await setup()
    await vi.waitFor(() => { fixture.detectChanges(); expect(root.textContent).toContain('review.run') })
    expect(root.textContent).toContain('Checking remote evidence')
    expect(fetcher.mock.calls.every(([, init]) => init?.method !== 'POST')).toBe(true)
  })

  it('previews exact local targets, waits for typed confirmation and submits the fixed registry action', async () => {
    const { root, fixture, fetcher } = await setup(true, (path, init) => {
      if (path.includes('/actions?')) return Response.json({ actions: [{ id: 'review.run', title: 'Review evidence', authorized: true, applicable: true }] })
      if (path.endsWith('/preview')) return Response.json({ token: 'preview-1', summary: 'Inspect fix/one', confirmation: 'fix/one', expires_at: 'tomorrow' })
      if (path.endsWith('/run')) return Response.json({ operation_id: 'op1' })
      expect(init?.method).not.toBe('POST')
      return Response.json({ jobs, workers: [{ id: 'native-codex', build: 'current', busy: false }] })
    })
    button(root, 'Review and resolve').click(); await fixture.whenStable()
    expect(root.querySelectorAll('input[type=checkbox]')).toHaveLength(1)
    const checkbox = root.querySelector('input[type=checkbox]') as HTMLInputElement
    checkbox.checked = true; checkbox.dispatchEvent(new Event('change')); await fixture.whenStable()
    button(root, 'Preview selected targets').click(); await fixture.whenStable()
    expect(root.textContent).toContain('Inspect fix/one')
    const run = button(root, 'Confirm and run selected action')
    expect(run.disabled).toBe(true)
    const confirmation = root.querySelector('.assessment input') as HTMLInputElement
    confirmation.value = 'fix/one'; confirmation.dispatchEvent(new Event('input'))
    change(root.querySelector('select[aria-label="Action worker"]') as HTMLSelectElement, 'native-codex'); await fixture.whenStable()
    expect(run.disabled).toBe(false)
    run.click(); await fixture.whenStable()
    const request = fetcher.mock.calls.find(([path]) => String(path).endsWith('/run'))
    expect(JSON.parse(String(request?.[1]?.body))).toEqual(expect.objectContaining({ target, worker_id: 'native-codex', preview_token: 'preview-1', confirmation: 'fix/one', idempotency_key: expect.any(String) }))
    expect(root.textContent).toContain('Checking remote evidence')
  })

  it('shows server refusal and submits nothing when the registry disallows the selected action', async () => {
    const { root, fixture, fetcher } = await setup(true, (path) => path.includes('/actions?') ? Response.json({ actions: [{ id: 'review.run', authorized: true, applicable: false, reason: 'Target has changed' }] }) : Response.json({ jobs: [], workers: [] }))
    button(root, 'Review and resolve').click(); await fixture.whenStable()
    const checkbox = root.querySelector('input[type=checkbox]') as HTMLInputElement
    checkbox.checked = true; checkbox.dispatchEvent(new Event('change')); await fixture.whenStable()
    button(root, 'Preview selected targets').click(); await fixture.whenStable()
    expect(root.querySelector('[role=alert]')?.textContent).toContain('Target has changed')
    expect(fetcher.mock.calls.some(([path]) => String(path).endsWith('/run'))).toBe(false)
  })
  it('keeps the request identity after a lost response and restores job errors after reload', async () => {
    let runs = 0
    const { root, fixture, fetcher } = await setup(true, (path) => {
      if (path.includes('/actions?')) return Response.json({ actions: [{ id: 'review.run', title: 'Review', authorized: true, applicable: true }] })
      if (path.endsWith('/preview')) return Response.json({ token: 'same-preview', summary: 'Check exact target', expires_at: 'tomorrow' })
      if (path.endsWith('/run')) { runs++; return runs === 1 ? new Response('', { status: 503 }) : Response.json({ operation_id: 'op1' }) }
      return Response.json({ jobs: [{ id: 'saved', status: 'failed', items: [{ label: 'Exact task', state: 'failed', error: 'Worker refused changed branch', operation_id: 'op1' }] }], workers: [{ id: 'native-codex', build: 'current', busy: false }] })
    })
    button(root, 'Review and resolve').click(); await fixture.whenStable()
    const checkbox = root.querySelector('input[type=checkbox]') as HTMLInputElement
    checkbox.checked = true; checkbox.dispatchEvent(new Event('change')); await fixture.whenStable()
    button(root, 'Preview selected targets').click(); await fixture.whenStable()
    change(root.querySelector('select[aria-label="Action worker"]') as HTMLSelectElement, 'native-codex'); await fixture.whenStable()
    button(root, 'Confirm and run selected action').click(); await fixture.whenStable()
    expect(root.textContent).toContain('Request failed (503)')
    expect(root.textContent).toContain('Worker refused changed branch')
    button(root, 'Confirm and run selected action').click(); await fixture.whenStable()
    const requests = fetcher.mock.calls.filter(([path]) => String(path).endsWith('/run')).map(([, init]) => JSON.parse(String(init?.body)))
    expect(requests).toHaveLength(2)
    expect(requests[0].idempotency_key).toBe(requests[1].idempotency_key)
    expect(requests[0].target).toEqual(target)
  })

})

it('bounds large-fleet target rendering and filters without discarding selections', async () => {
  const {root,fixture}=await setup()
  const store=TestBed.inject(FleetStore)
  const original=store.document()
  store.document.set({...original,worktrees:Array.from({length:250},(_,index)=>({...original.worktrees[0],id:`w${index}`,task:`task-${index}`}))})
  button(root,'Review and resolve').click();await fixture.whenStable()
  expect(root.querySelectorAll('input[type=checkbox]')).toHaveLength(100)
  expect(root.textContent).toContain('250 matching targets')
  const search=root.querySelector('input[type=search]') as HTMLInputElement
  search.value='task-249';search.dispatchEvent(new Event('input'));await fixture.whenStable()
  expect(root.querySelectorAll('input[type=checkbox]')).toHaveLength(1)
})
