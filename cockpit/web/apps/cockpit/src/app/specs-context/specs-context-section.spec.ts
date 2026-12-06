import { TestBed } from '@angular/core/testing'
import { FETCH, SpecsContext } from '@sneat/dev-desk-fleet-data'
import { settle } from '../pages/test-harness'
import { SpecsContextSection } from './specs-context-section'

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

function mount(fetcher: typeof fetch, repository: string, canRead: boolean) {
  TestBed.resetTestingModule()
  TestBed.configureTestingModule({
    providers: [{ provide: FETCH, useValue: fetcher }],
  })
  const fixture = TestBed.createComponent(SpecsContextSection)
  fixture.componentRef.setInput('repository', repository)
  fixture.componentRef.setInput('canRead', canRead)
  return fixture
}

const started = (pending: Pending[], count: number) => vi.waitFor(() => expect(pending).toHaveLength(count))
const text = (root: HTMLElement) => (root.textContent ?? '').replace(/\s+/g, ' ').trim()

describe('SpecsContextSection', () => {
  beforeAll(async () => void (await import('@sneat/dev-desk-fleet-data/lazy-client')))

  it('renders nothing and never queries the daemon without an owner session', async () => {
    const { fetcher, calls } = controlledFetch()
    const fixture = mount(fetcher, 'r1', false)
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
    expect(calls).not.toHaveBeenCalled()
  })

  it('degrades quietly when a repository carries no SpecsCore metadata', async () => {
    const { fetcher, pending } = controlledFetch()
    const fixture = mount(fetcher, 'repo a', true)
    await fixture.whenStable()
    await started(pending, 1)
    expect(pending[0].url).toBe('/api/v1/cockpit/specs-context?repository=repo%20a')
    pending[0].resolve(new Response(JSON.stringify({ present: false }), { status: 200 }))
    await fixture.whenStable()
    await new Promise((done) => setTimeout(done, 10))
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
  })

  it('renders logical project, separated effort dimensions, E15 completion hint, and decisions', async () => {
    const payload: SpecsContext = {
      present: true,
      project: {
        id: 'sneat-dev',
        name: 'Sneat Dev',
        projects: ['workbench', 'specscore'],
        repositories: [{ repo: 'sneat-dev/wb', role: 'orchestrator' }, { repo: 'specscore/specscore' }],
      },
      efforts: [
        {
          slug: '003b-cockpit',
          title: 'Local Cockpit SpecsCore',
          type: 'Delivery',
          lifecycle: 'Active',
          execution: 'In Progress',
          readiness: 'Ready',
          attention: 'Needs Review',
          child_total: 2,
          child_completed: 2,
          active_blockers: ['003a-schema'],
          completion_suggested: true,
        },
        {
          slug: '004a-adapter',
          title: '',
          lifecycle: 'Planned',
          child_total: 0,
          child_completed: 0,
          completion_suggested: false,
        },
      ],
      decisions: [
        { id: '0001-read-only', title: 'Read-only API projection', status: 'Confirmed', date: '2026-12-06' },
      ],
      rehearse: {
        report_path: '.specscore/rehearse-report.json',
        git_sha: 'deadbeef1234',
        environment: 'ci',
        staleness: 'stale',
        staleness_reason: 'head_advanced',
        total_scenarios: 4,
        passed: 1,
        failed: 1,
        skipped: 1,
        inconclusive: 1,
        verified_criteria: ['effort#ac:acyclic', 'effort#ac:explicit-close'],
      },
    }
    const { fetcher, pending } = controlledFetch()
    const fixture = mount(fetcher, 'r1', true)
    await fixture.whenStable()
    await started(pending, 1)
    pending[0].resolve(new Response(JSON.stringify(payload), { status: 200 }))
    await settle(fixture, () => fixture.nativeElement.querySelector('section.specs-context') !== null)
    const rendered = text(fixture.nativeElement)
    expect(rendered).toContain('Sneat Dev')
    expect(rendered).toContain('(sneat-dev)')
    expect(rendered).toContain('workbench, specscore')
    expect(rendered).toContain('sneat-dev/wb')
    expect(rendered).toContain('orchestrator')
    expect(rendered).toContain('Lifecycle: Active')
    expect(rendered).toContain('Execution: In Progress')
    expect(rendered).toContain('Readiness: Ready')
    expect(rendered).toContain('Attention: Needs Review')
    expect(rendered).toContain('Sub-efforts: 2/2 completed')
    expect(rendered).toContain('Blocked by: 003a-schema')
    expect(rendered).toContain('Ready for completion decision')
    expect(rendered).toContain('004a-adapter')
    expect(rendered).toContain('0001-read-only')
    expect(rendered).toContain('Read-only API projection')
    expect(rendered).toContain('Confirmed')
    expect(rendered).toContain('Rehearse evidence')
    expect(rendered).toContain('stale (head_advanced)')
    expect(rendered).toContain('1/4 passed')
    expect(rendered).toContain('1 failed')
    expect(rendered).toContain('1 skipped')
    expect(rendered).toContain('1 inconclusive')
    expect(rendered).toContain('effort#ac:acyclic, effort#ac:explicit-close')
    expect(rendered).toContain('.specscore/rehearse-report.json')
    expect(rendered).toContain('deadbee')
    expect(rendered).toContain('ci')
  })

  it('renders fresh Rehearse evidence cleanly when optional failure/reason/provenance fields are absent', async () => {
    const payload: SpecsContext = {
      present: true,
      rehearse: {
        report_path: 'spec/reports/rehearse-report.json',
        staleness: 'fresh',
        total_scenarios: 2,
        passed: 2,
        failed: 0,
        skipped: 0,
        inconclusive: 0,
      },
    }
    const { fetcher, pending } = controlledFetch()
    const fixture = mount(fetcher, 'r-fresh', true)
    await fixture.whenStable()
    await started(pending, 1)
    pending[0].resolve(new Response(JSON.stringify(payload), { status: 200 }))
    await settle(fixture, () => fixture.nativeElement.querySelector('.specs-rehearse') !== null)
    const rendered = text(fixture.nativeElement)
    expect(rendered).toContain('fresh')
    expect(rendered).toContain('2/2 passed')
    expect(rendered).not.toContain('failed')
    expect(rendered).not.toContain('Verifies:')
  })

  it('shows a muted note when the SpecsCore request fails and drops stale reads', async () => {
    const { fetcher, pending } = controlledFetch()
    const fixture = mount(fetcher, 'r1', true)
    await fixture.whenStable()
    await started(pending, 1)
    fixture.componentRef.setInput('repository', 'r2')
    await fixture.whenStable()
    await started(pending, 2)
    pending[1].reject(new TypeError('network'))
    pending[0].resolve(new Response(JSON.stringify({ present: true, project: { id: 'old' } }), { status: 200 }))
    await settle(fixture, () => text(fixture.nativeElement).includes('could not be read'))
    expect(text(fixture.nativeElement)).toContain('SpecsCore context could not be read.')

    fixture.componentRef.setInput('repository', 'r3')
    await fixture.whenStable()
    await started(pending, 3)
    fixture.componentRef.setInput('canRead', false)
    await fixture.whenStable()
    pending[2].reject(new TypeError('late'))
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
  })
})
