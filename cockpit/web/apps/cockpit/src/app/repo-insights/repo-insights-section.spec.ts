import { TestBed } from '@angular/core/testing'
import { FETCH, RepoInsights } from '@sneat/dev-desk-fleet-data'
import { settle } from '../pages/test-harness'
import { RepoInsightsSection } from './repo-insights-section'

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
  const fixture = TestBed.createComponent(RepoInsightsSection)
  fixture.componentRef.setInput('repository', repository)
  fixture.componentRef.setInput('canRead', canRead)
  return fixture
}

const started = (pending: Pending[], count: number) => vi.waitFor(() => expect(pending).toHaveLength(count))
const text = (root: HTMLElement) => (root.textContent ?? '').replace(/\s+/g, ' ').trim()

describe('RepoInsightsSection', () => {
  beforeAll(async () => void (await import('@sneat/dev-desk-fleet-data/lazy-client')))

  it('renders nothing and never queries the daemon without an owner session', async () => {
    const { fetcher, calls } = controlledFetch()
    const fixture = mount(fetcher, 'r1', false)
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
    expect(calls).not.toHaveBeenCalled()
    expect(
      (fixture.componentInstance as unknown as { filteredSymbols: () => unknown[] }).filteredSymbols(),
    ).toEqual([])
  })

  it('degrades quietly when a repository carries neither CodeGrapher nor DataTug metadata', async () => {
    const { fetcher, pending } = controlledFetch()
    const fixture = mount(fetcher, 'repo a', true)
    await fixture.whenStable()
    await started(pending, 1)
    expect(pending[0].url).toBe('/api/v1/cockpit/repo-insights?repository=repo%20a')
    pending[0].resolve(new Response(JSON.stringify({ present: false }), { status: 200 }))
    await fixture.whenStable()
    await new Promise((done) => setTimeout(done, 10))
    await fixture.whenStable()
    expect(fixture.nativeElement.querySelector('section')).toBeNull()
  })

  it('renders CodeGrapher hotspots, live symbol filter, and masked DataTug metadata', async () => {
    const payload: RepoInsights = {
      present: true,
      codegrapher: {
        total_files: 12,
        total_symbols: 48,
        languages: [{ language: 'go', files: 10 }],
        hotspots: [{ path: 'internal/app.go', language: 'go', symbol_count: 14 }],
        symbols: [
          {
            name: 'ServeRepo',
            qualified_name: 'fleet.ServeRepo',
            kind: 'function',
            file_path: 'internal/app.go',
            line: 42,
            exported: true,
          },
          {
            name: 'helper',
            qualified_name: 'fleet.helper',
            kind: 'method',
            file_path: 'internal/util.go',
            line: 0,
            exported: false,
          },
        ],
      },
      datatug: {
        project_path: 'demo/datatug-project.json',
        project_id: 'chinook',
        title: 'Chinook Warehouse',
        access: 'private',
        environments: ['prod', 'staging'],
        db_models: [{ id: 'core', schemas: 2, tables: 14, views: 3 }],
        databases: ['pg-main'],
        masked_field_count: 2,
        security_boundary_note: 'Read-only metadata projection: protected PII/secret fields are masked.',
      },
    }

    const { fetcher, pending } = controlledFetch()
    const fixture = mount(fetcher, 'r1', true)
    await fixture.whenStable()
    await started(pending, 1)
    pending[0].resolve(new Response(JSON.stringify(payload), { status: 200 }))
    await settle(fixture, () => fixture.nativeElement.querySelector('section.repo-insights') !== null)

    const rendered = text(fixture.nativeElement)
    expect(rendered).toContain('12 files')
    expect(rendered).toContain('48 symbols')
    expect(rendered).toContain('go · 10')
    expect(rendered).toContain('internal/app.go')
    expect(rendered).toContain('ServeRepo')
    expect(rendered).toContain('exported')
    expect(rendered).toContain('internal/app.go:42')
    expect(rendered).toContain('showing 2 of 2')
    expect(rendered).toContain('Chinook Warehouse')
    expect(rendered).toContain('2 protected fields masked')
    expect(rendered).toContain('prod')
    expect(rendered).toContain('core')
    expect(rendered).toContain('2 schemas · 14 tables · 3 views')
    expect(rendered).toContain('pg-main')
    expect(rendered).toContain('protected PII/secret fields are masked')

    // Filter live symbols by name, qualified name, path, kind, and non-matching query.
    const input = fixture.nativeElement.querySelector('input.insights-search') as HTMLInputElement
    for (const [query, expectedCount] of [
      ['ServeRepo', 'showing 1 of 2'],
      ['fleet.helper', 'showing 1 of 2'],
      ['util.go', 'showing 1 of 2'],
      ['function', 'showing 1 of 2'],
    ]) {
      input.value = query
      input.dispatchEvent(new Event('input'))
      await fixture.whenStable()
      expect(text(fixture.nativeElement)).toContain(expectedCount)
    }

    input.value = 'does-not-exist'
    input.dispatchEvent(new Event('input'))
    await fixture.whenStable()
    expect(text(fixture.nativeElement)).toContain('No indexed symbols match that filter.')
  })

  it('renders minimal CodeGrapher and DataTug fallbacks when optional lists and title are absent', async () => {
    const { fetcher, pending } = controlledFetch()
    const byIdFixture = mount(fetcher, 'r-min-id', true)
    await byIdFixture.whenStable()
    await started(pending, 1)
    pending[0].resolve(
      new Response(
        JSON.stringify({
          present: true,
          codegrapher: { total_files: 1, total_symbols: 0 },
          datatug: {
            project_path: 'datatug.json',
            project_id: 'fallback-id',
            masked_field_count: 0,
            security_boundary_note: 'Masked boundary',
          },
        } satisfies RepoInsights),
        { status: 200 },
      ),
    )
    await settle(byIdFixture, () => byIdFixture.nativeElement.querySelector('section.repo-insights') !== null)
    const idText = text(byIdFixture.nativeElement)
    expect(idText).toContain('fallback-id')
    expect(idText).not.toContain('Hotspot files')
    expect(idText).not.toContain('protected fields masked')
    expect(
      (byIdFixture.componentInstance as unknown as { filteredSymbols: () => unknown[] }).filteredSymbols(),
    ).toEqual([])

    const { fetcher: fetcher2, pending: pending2 } = controlledFetch()
    const byPathFixture = mount(fetcher2, 'r-min-path', true)
    await byPathFixture.whenStable()
    await started(pending2, 1)
    pending2[0].resolve(
      new Response(
        JSON.stringify({
          present: true,
          datatug: {
            project_path: 'sub/datatug-project.json',
            masked_field_count: 0,
            security_boundary_note: 'Masked boundary',
          },
        } satisfies RepoInsights),
        { status: 200 },
      ),
    )
    await settle(byPathFixture, () => byPathFixture.nativeElement.querySelector('section.repo-insights') !== null)
    expect(text(byPathFixture.nativeElement)).toContain('sub/datatug-project.json')
    expect(
      (byPathFixture.componentInstance as unknown as { filteredSymbols: () => unknown[] }).filteredSymbols(),
    ).toEqual([])
  })

  it('shows a muted note when the request fails and drops stale reads', async () => {
    const { fetcher, pending } = controlledFetch()
    const fixture = mount(fetcher, 'r1', true)
    await fixture.whenStable()
    await started(pending, 1)
    fixture.componentRef.setInput('repository', 'r2')
    await fixture.whenStable()
    await started(pending, 2)
    pending[1].reject(new TypeError('network'))
    pending[0].resolve(
      new Response(
        JSON.stringify({ present: true, codegrapher: { total_files: 99, total_symbols: 99 } }),
        { status: 200 },
      ),
    )
    await settle(fixture, () => text(fixture.nativeElement).includes('could not be read'))
    expect(text(fixture.nativeElement)).toContain('Repository insights could not be read from this machine.')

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
