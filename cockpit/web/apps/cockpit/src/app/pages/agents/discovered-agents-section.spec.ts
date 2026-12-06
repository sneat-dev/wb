import { TestBed } from '@angular/core/testing'
import { DiscoveredAgentsResult, FETCH, FleetStore, Session } from '@sneat/dev-desk-fleet-data'
import { settle } from '../test-harness'
import { DiscoveredAgentsSection } from './discovered-agents-section'

const ANONYMOUS: Session = { principal: 'anonymous-local', capabilities: ['fleet.read'], code_browser_url: 'https://codegrapher.dev/' }
const OWNER: Session = { principal: 'owner', capabilities: ['fleet.read', 'repo.content.read'], code_browser_url: 'https://codegrapher.dev/' }

interface Pending {
  resolve: (response: Response) => void
  reject: (error: unknown) => void
  url: string
}

function controlledFetch() {
  const pending: Pending[] = []
  const fetcher = vi.fn(
    (input: RequestInfo | URL) =>
      new Promise<Response>((resolve, reject) => {
        pending.push({ resolve, reject, url: String(input) })
      }),
  )
  return { fetcher: fetcher as unknown as typeof fetch, pending, calls: fetcher }
}

function mount(fetcher: typeof fetch, session: Session) {
  TestBed.resetTestingModule()
  TestBed.configureTestingModule({
    providers: [{ provide: FETCH, useValue: fetcher }],
  })
  const store = TestBed.inject(FleetStore)
  store.session.set(session)
  store.sessionStatus.set('ready')
  const fixture = TestBed.createComponent(DiscoveredAgentsSection)
  return { fixture, store }
}

const started = (pending: Pending[], count: number) => vi.waitFor(() => expect(pending).toHaveLength(count))
const text = (root: HTMLElement) => (root.textContent ?? '').replace(/\s+/g, ' ').trim()

describe('DiscoveredAgentsSection', () => {
  beforeAll(async () => void (await import('@sneat/dev-desk-fleet-data/lazy-client')))

  it('renders nothing and never calls the daemon without an owner session', async () => {
    const { fetcher, calls } = controlledFetch()
    const { fixture } = mount(fetcher, ANONYMOUS)
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
    expect(calls).not.toHaveBeenCalled()
  })

  it('stays hidden when discovery is disabled or finds no unregistered sessions', async () => {
    const { fetcher, pending } = controlledFetch()
    const { fixture } = mount(fetcher, OWNER)
    await fixture.whenStable()
    await started(pending, 1)
    expect(pending[0].url).toBe('/api/v1/cockpit/discovered-agents')
    pending[0].resolve(new Response(JSON.stringify({ enabled: true }), { status: 200 }))
    await fixture.whenStable()
    await new Promise((done) => setTimeout(done, 10))
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
  })

  it('renders inferred sessions with provenance, truncation note, refresh, and error recovery', async () => {
    const payload: DiscoveredAgentsResult = {
      enabled: true,
      truncated: true,
      sessions: [
        {
          runtime: 'claude-code',
          provenance: 'discovered (inferred)',
          pid: 410,
          worktree_id: 'wt-1',
          repository: 'sneat-dev/wb',
          task: 'effort-004b',
          model: 'claude-sonnet-4-6',
        },
        {
          runtime: 'codex',
          provenance: 'discovered (inferred)',
          pid: 411,
          worktree_id: 'wt-2',
          repository: 'sneat-co/desk',
          task: 'effort-008',
        },
      ],
    }
    const { fetcher, pending } = controlledFetch()
    const { fixture, store } = mount(fetcher, OWNER)
    await fixture.whenStable()
    await started(pending, 1)
    pending[0].resolve(new Response(JSON.stringify(payload), { status: 200 }))
    await settle(fixture, () => fixture.nativeElement.querySelector('section.discovered') !== null)

    const rendered = text(fixture.nativeElement)
    expect(rendered).toContain('Unregistered local sessions')
    expect(rendered).toContain('local scan bound')
    expect(rendered).toContain('claude-code')
    expect(rendered).toContain('claude-sonnet-4-6')
    expect(rendered).toContain('discovered (inferred)')
    expect(rendered).toContain('sneat-dev/wb')
    expect(rendered).toContain('410')

    // Manual refresh error state & stale drop when owner session disappears.
    fixture.nativeElement.querySelector<HTMLButtonElement>('button.refresh')?.click()
    await fixture.whenStable()
    await started(pending, 2)
    pending[1].reject(new TypeError('network'))
    await settle(fixture, () => text(fixture.nativeElement).includes('could not be read'))
    expect(text(fixture.nativeElement)).toContain('Discovered local sessions could not be read.')

    // Refresh again, then drop owner session mid-flight: late response and late rejection are both ignored.
    fixture.nativeElement.querySelector<HTMLButtonElement>('button.refresh')?.click()
    await fixture.whenStable()
    await started(pending, 3)
    store.session.set(ANONYMOUS)
    await fixture.whenStable()
    pending[2].resolve(new Response(JSON.stringify(payload), { status: 200 }))
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()

    // Re-authenticate, trigger a load, then drop session before rejection to cover catch guard.
    store.session.set(OWNER)
    await fixture.whenStable()
    await started(pending, 4)
    store.session.set(ANONYMOUS)
    await fixture.whenStable()
    pending[3].reject(new TypeError('late-err'))
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
  })
})
