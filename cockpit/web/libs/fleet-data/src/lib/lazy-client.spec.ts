import { FleetFormatError, FleetRequestError, REQUEST_TIMEOUT_MS, ReadmeRequestError } from './fleet-client'
import { readAgentSessionStats, readBranches, readDiscoveredAgents, readMachineMetrics, readReadme, readRepoInsights, readSpecsContext } from './lazy-client'

function respond(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status })
}

describe('the lazy reads', () => {
  it('reads owner-only session and repository totals from the local daemon', async () => {
    const bucket = { session_id: 'thread-one', session_name: 'builder', repository: 'acme/app', runs: 2,
      completed: 1, failed: 1, pending: 0, duration_ms: 1500, usage_runs: 1,
      input_tokens: 120, output_tokens: 30, cost_runs: 1, estimated_usd: 0.25 }
    const report = { window_days: 30, total: { ...bucket, session_id: '', repository: '' }, by_session_repository: [bucket] }
    const fetcher = vi.fn(async () => respond(200, report))
    expect(await readAgentSessionStats(fetcher)).toEqual(report)
    expect(fetcher).toHaveBeenCalledWith('/api/v1/cockpit/agent-session-stats?days=30', {
      headers: { Accept: 'application/json' }, credentials: 'same-origin', signal: expect.any(AbortSignal),
    })
    await expect(readAgentSessionStats(async () => respond(401, {}))).rejects.toBeInstanceOf(FleetRequestError)
    await expect(readAgentSessionStats(async () => respond(200, { total: bucket, by_session_repository: [{ ...bucket, runs: 'two' }] }))).rejects.toThrow('Invalid session usage report')
    const weekFetcher = vi.fn(async () => respond(200, { ...report, window_days: 7 }))
    await readAgentSessionStats(weekFetcher, 7)
    expect(weekFetcher).toHaveBeenCalledWith('/api/v1/cockpit/agent-session-stats?days=7', expect.anything())
    await expect(readAgentSessionStats(fetcher, 7)).rejects.toThrow('Invalid session usage report')
  })

  it('rejects malformed or incomplete session usage without rendering its fields', async () => {
    const bucket = { session_id: '', repository: 'acme/app', runs: 1, completed: 1, failed: 0, pending: 0,
      duration_ms: 1000, usage_runs: 1, input_tokens: 2, output_tokens: 3, cost_runs: 0, estimated_usd: 0 }
    const valid = { window_days: 30, total: bucket, by_session_repository: [bucket] }
    for (const body of [null, 'text', 3, { ...valid, window_days: '30' }, { ...valid, window_days: 0 }, { ...valid, total: null }, { ...valid, total: 'bad' },
      { ...valid, total: { ...bucket, session_id: 7 } }, { ...valid, total: { ...bucket, repository: null } },
      { ...valid, total: { ...bucket, session_name: 5 } }, { ...valid, total: { ...bucket, session_name: 'named', runs: -1 } },
      { ...valid, total: { ...bucket, runs: 'one' } }, { ...valid, total: { ...bucket, runs: Number.POSITIVE_INFINITY } },
      { ...valid, by_session_repository: null }, { ...valid, by_session_repository: [null] },
    ]) {
      await expect(readAgentSessionStats(async () => respond(200, body))).rejects.toThrow('Invalid session usage report')
    }
    await expect(readAgentSessionStats(async () => new Response('not-json', { status: 200 }))).rejects.toThrow('Invalid session usage report')
    expect(await readAgentSessionStats(async () => respond(200, valid))).toEqual(valid)
  })

  it('reads the branches of one repository from the lazy route, naming it in the query', async () => {
    const fetcher = vi.fn(async () => respond(200, { branches: [], reason: 'cached repository' }))
    expect(await readBranches(fetcher, 'repo/a b')).toEqual({ branches: [], reason: 'cached repository' })
    expect(fetcher).toHaveBeenCalledWith('/api/v1/cockpit/branches?repository=repo%2Fa%20b', {
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
      signal: expect.any(AbortSignal),
    })
  })

  it('fails a branches read on an error status or a body with no list', async () => {
    await expect(readBranches(async () => respond(404, {}), 'x')).rejects.toBeInstanceOf(FleetRequestError)
    await expect(readBranches(async () => respond(200, {}), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readBranches(async () => respond(200, null), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readBranches(async () => new Response('nope', { status: 200 }), 'x')).rejects.toBeInstanceOf(FleetFormatError)
  })

  it('reads a machine\'s metrics, naming its id in the query, in every route', async () => {
    const body = { machine: 'mach-vm', route: 'none', samples: [], reason: 'no source' }
    const fetcher = vi.fn(async () => respond(200, body))
    expect(await readMachineMetrics(fetcher, 'mach vm')).toEqual(body)
    expect(fetcher).toHaveBeenCalledWith('/api/v1/cockpit/machine-metrics?machine=mach%20vm', {
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
      signal: expect.any(AbortSignal),
    })
  })

  // cockpit-views#ac:metrics-poll-only-while-visible
  it('cancels a metrics read when the caller\'s signal aborts, and still times out without one', async () => {
    // The request timeouts are stand-ins this test fires itself. A real AbortSignal.timeout would stay armed
    // after the test and, ten seconds later, reject the read left pending below with nothing to handle it:
    // Vitest's vmThreads pool runs later spec files on the same worker, so that rejection fails whichever file
    // is running then.
    const timeouts: AbortController[] = []
    const timeout = vi.spyOn(AbortSignal, 'timeout').mockImplementation(() => {
      const deadline = new AbortController()
      timeouts.push(deadline)
      return deadline.signal
    })
    try {
      const seen: AbortSignal[] = []
      const fetcher = vi.fn((_url: unknown, init?: RequestInit) => {
        seen.push(init?.signal as AbortSignal)
        return new Promise<Response>((_resolve, reject) => {
          if (init?.signal?.aborted) reject(init.signal.reason)
          else init?.signal?.addEventListener('abort', () => reject(init.signal?.reason))
        })
      })
      const controller = new AbortController()
      const read = readMachineMetrics(fetcher as unknown as typeof fetch, 'm1', controller.signal)
      await vi.waitFor(() => expect(seen).toHaveLength(1))
      expect(seen[0].aborted).toBe(false)
      controller.abort(new DOMException('stopped', 'AbortError'))
      await expect(read).rejects.toMatchObject({ name: 'AbortError' })
      expect(seen[0].aborted).toBe(true)
      // Already aborted before the call: nothing is sent to a live connection.
      const already = AbortSignal.abort()
      await expect(readMachineMetrics(fetcher as unknown as typeof fetch, 'm1', already)).rejects.toMatchObject({ name: 'AbortError' })
      // Without a signal the request still carries its own timeout signal, and fails when that timeout fires.
      const timed = readMachineMetrics(fetcher as unknown as typeof fetch, 'm1')
      await vi.waitFor(() => expect(seen).toHaveLength(3))
      expect(timeout).toHaveBeenCalledTimes(3)
      expect(timeout).toHaveBeenLastCalledWith(REQUEST_TIMEOUT_MS)
      expect(seen[2]).toBe(timeouts[2].signal)
      expect(seen[2].aborted).toBe(false)
      timeouts[2].abort(new DOMException('The operation was aborted due to timeout', 'TimeoutError'))
      await expect(timed).rejects.toMatchObject({ name: 'TimeoutError' })
    } finally {
      timeout.mockRestore()
    }
  })

  it('fails a metrics read on an error status or a body with no samples', async () => {
    await expect(readMachineMetrics(async () => respond(404, {}), 'x')).rejects.toBeInstanceOf(FleetRequestError)
    await expect(readMachineMetrics(async () => respond(200, { machine: 'x' }), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readMachineMetrics(async () => respond(200, null), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readMachineMetrics(async () => new Response('nope', { status: 200 }), 'x')).rejects.toBeInstanceOf(FleetFormatError)
  })


  // cockpit#ac:readme-needs-owner
  it('reads a README as text from the owner route, naming the repository in the query', async () => {
    const fetcher = vi.fn(async () => new Response('# Title\n', { status: 200, headers: { 'Content-Type': 'text/markdown' } }))
    expect(await readReadme(fetcher, 'repo/a b')).toBe('# Title\n')
    expect(fetcher).toHaveBeenCalledWith('/api/v1/cockpit/readme?repository=repo%2Fa%20b', {
      headers: { Accept: 'text/markdown' },
      credentials: 'same-origin',
      signal: expect.any(AbortSignal),
    })
  })

  it('fails a README read with the status and the daemon short code, or none when it sent none', async () => {
    const failure = async (response: Response) => (await readReadme(async () => response, 'r').catch((error: unknown) => error)) as ReadmeRequestError
    const refused = await failure(new Response(JSON.stringify({ error: 'readme_not_found' }), { status: 404 }))
    expect(refused).toBeInstanceOf(ReadmeRequestError)
    expect([refused.status, refused.code]).toEqual([404, 'readme_not_found'])
    expect(refused.message).toContain('404')
    for (const body of ['not json', '"text"', 'null', JSON.stringify({ error: 5 }), JSON.stringify({})]) {
      const other = await failure(new Response(body, { status: 500 }))
      expect([other.status, other.code]).toEqual([500, ''])
    }
  })

  it('reads a repository\'s optional SpecsCore context from the owner route', async () => {
    const context = {
      present: true,
      project: { id: 'sneat-dev', name: 'Sneat Dev' },
      efforts: [{ slug: '003b', title: 'SpecsContext', lifecycle: 'Active', child_total: 0, child_completed: 0, completion_suggested: false }],
      decisions: [{ id: '0001-arch', title: 'Read-only API', status: 'Confirmed' }],
    }
    const fetcher = vi.fn(async () => respond(200, context))
    expect(await readSpecsContext(fetcher, 'repo/a b')).toEqual(context)
    expect(fetcher).toHaveBeenCalledWith('/api/v1/cockpit/specs-context?repository=repo%2Fa%20b', {
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
      signal: expect.any(AbortSignal),
    })
  })

  it('fails a SpecsCore context read on an error status or a malformed payload', async () => {
    await expect(readSpecsContext(async () => respond(404, {}), 'x')).rejects.toBeInstanceOf(FleetRequestError)
    await expect(readSpecsContext(async () => respond(200, {}), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readSpecsContext(async () => respond(200, null), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readSpecsContext(async () => new Response('nope', { status: 200 }), 'x')).rejects.toBeInstanceOf(FleetFormatError)
  })

  it('reads opt-in discovered unregistered local agent sessions from the owner route', async () => {
    const result = {
      enabled: true,
      sessions: [{ runtime: 'claude-code', provenance: 'discovered (inferred)', pid: 410, worktree_id: 'wt-1', repository: 'sneat-dev/wb', task: 'effort-004b' }],
    }
    const fetcher = vi.fn(async () => respond(200, result))
    expect(await readDiscoveredAgents(fetcher)).toEqual(result)
    expect(fetcher).toHaveBeenCalledWith('/api/v1/cockpit/discovered-agents', {
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
      signal: expect.any(AbortSignal),
    })
  })

  it('fails a discovered-agents read on an error status or a malformed payload', async () => {
    await expect(readDiscoveredAgents(async () => respond(401, {}))).rejects.toBeInstanceOf(FleetRequestError)
    await expect(readDiscoveredAgents(async () => respond(200, {}))).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readDiscoveredAgents(async () => respond(200, null))).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readDiscoveredAgents(async () => new Response('nope', { status: 200 }))).rejects.toBeInstanceOf(FleetFormatError)
  })

  it('reads a repository\'s optional CodeGrapher and DataTug insights from the owner route', async () => {
    const insights = {
      present: true,
      codegrapher: { total_files: 4, total_symbols: 12 },
      datatug: {
        project_path: 'datatug-project.json',
        masked_field_count: 1,
        security_boundary_note: 'Read-only metadata projection',
      },
    }
    const fetcher = vi.fn(async () => respond(200, insights))
    expect(await readRepoInsights(fetcher, 'repo/a b')).toEqual(insights)
    expect(fetcher).toHaveBeenCalledWith('/api/v1/cockpit/repo-insights?repository=repo%2Fa%20b', {
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
      signal: expect.any(AbortSignal),
    })
  })

  it('fails a repo-insights read on an error status or a malformed payload', async () => {
    await expect(readRepoInsights(async () => respond(404, {}), 'x')).rejects.toBeInstanceOf(FleetRequestError)
    await expect(readRepoInsights(async () => respond(200, {}), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readRepoInsights(async () => respond(200, null), 'x')).rejects.toBeInstanceOf(FleetFormatError)
    await expect(readRepoInsights(async () => new Response('nope', { status: 200 }), 'x')).rejects.toBeInstanceOf(FleetFormatError)
  })
})
