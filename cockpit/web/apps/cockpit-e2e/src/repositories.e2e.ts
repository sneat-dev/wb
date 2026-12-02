import { expect, test, type Page } from '@playwright/test'
import { checkedAt, watch } from './support'

// The Repositories page, its panel and its detail route, in the built application against a stubbed
// daemon: one row per repository across machines, the one-click sort presets, the machine chips, the
// panel's lazily read branches and the older repository address.

const hour = 60 * 60 * 1000
const now = new Date().toISOString()
const ago = (milliseconds: number) => new Date(Date.now() - milliseconds).toISOString()
const alpha = { machine: 'alpha', machine_id: 'mach-alpha', route: 'local', observed_at: now }
const beta = { machine: 'beta', machine_id: 'mach-beta', route: 'cached', observed_at: ago(3 * hour) }
const gamma = { machine: 'gamma', machine_id: 'mach-gamma', route: 'cached', observed_at: ago(49 * hour) }

const fleet = {
  schema_version: 2,
  snapshot_at: now,
  warming_up: false,
  repositories_total: 4,
  repositories_scanned: 4,
  diagnostics: 0,
  code_index_provider: 'codegrapher',
  machines: [
    { id: 'mach-alpha', ...alpha, wb_version: '1.0.0', repository_count: 3, worktree_count: 2 },
    { id: 'mach-beta', ...beta, repository_count: 1, worktree_count: 1 },
    { id: 'mach-gamma', ...gamma, repository_count: 1, worktree_count: 0 },
  ],
  repositories: [
    { id: 'go-a', ...alpha, host: 'github.com', name: 'sneat-co/sneat-go', default_branch: 'main', worktree_count: 2, local_branch_count: 5, remote_branch_count: 12, active_agent_count: 0, last_activity_at: ago(2 * hour), remote_url_web: 'https://github.com/sneat-co/sneat-go', code_index: [{ indexer: 'codegrapher', state: 'fresh' }] },
    { id: 'go-b', ...beta, host: 'github.com', name: 'sneat-co/sneat-go', worktree_count: 1, local_branch_count: 3, remote_branch_count: 4 },
    { id: 'go-c', ...gamma, host: 'github.com', name: 'sneat-co/sneat-go', worktree_count: 0 },
    { id: 'wb-a', ...alpha, host: 'github.com', name: 'sneat-dev/wb', default_branch: 'main', worktree_count: 1, local_branch_count: 40, remote_branch_count: 2, active_agent_count: 0, last_activity_at: ago(30 * hour), remote_url_web: 'https://github.com/sneat-dev/wb' },
    { id: 'lone', ...alpha, name: 'acme/lone', default_branch: 'main', worktree_count: 0, local_branch_count: 1, remote_branch_count: 0, active_agent_count: 0, last_activity_at: ago(300 * hour), error: 'scan timed out' },
  ],
  worktrees: [
    { id: 'w1', ...alpha, repository: 'go-a', task: 'fix-ci', branch: 'agent/fix-ci', owner_state: 'active', last_activity_at: ago(2 * hour) },
    { id: 'w2', ...alpha, repository: 'go-a', task: 'add-search', branch: 'add-search', owner_state: 'idle', last_activity_at: ago(20 * hour) },
    { id: 'w3', ...beta, repository: 'go-b', task: 'far-task', branch: 'far-task' },
    { id: 'w4', ...alpha, repository: 'wb-a', task: 'cockpit', branch: 'cockpit', owner_state: 'idle', last_activity_at: ago(30 * hour) },
  ],
  pull_requests: [],
  agents: [],
}

const requests: string[] = []

async function stub(page: Page, options: { codeBrowser?: string; branchesDelayMs?: number } = {}) {
  requests.length = 0
  await page.route('**/api/v1/cockpit/fleet', (route) => route.fulfill({ json: fleet, headers: { ETag: '"repositories"', 'Cache-Control': 'no-cache', ...checkedAt() } }))
  await page.route('**/api/v1/cockpit/session', (route) => route.fulfill({ json: { principal: 'anonymous-local', capabilities: ['fleet.read'], ...(options.codeBrowser ? { code_browser_url: options.codeBrowser } : {}) } }))
  await page.route('**/api/v1/cockpit/machine-metrics?**', (route) => route.fulfill({ json: { machine: 'x', route: 'local', samples: [] } }))
  await page.route('**/api/v1/cockpit/branches?**', async (route) => {
    const id = new URL(route.request().url()).searchParams.get('repository') as string
    requests.push(id)
    if (options.branchesDelayMs) await new Promise((done) => setTimeout(done, options.branchesDelayMs))
    const cached = id !== 'go-a'
    await route.fulfill({
      json: cached
        ? { branches: [], reason: 'This checkout is cached from another machine; its branches are listed on that machine.' }
        : { branches: [{ id: 'b1', ...alpha, repository: id, name: 'main', scope: 'local', upstream: 'origin/main' }, { id: 'b2', ...alpha, repository: id, name: 'agent/fix-ci', scope: 'local', ahead: 2, task: 'fix-ci' }, { id: 'b3', ...alpha, repository: id, name: 'origin/main', scope: 'remote' }] },
    })
  })
}

const listRows = (page: Page) => page.locator('[role=row][data-index]')
const expectNames = (page: Page, expected: string[]) => expect(listRows(page).locator('app-repo-name')).toHaveText(expected)

// cockpit-views#ac:repositories-merge-across-machines, repositories-quick-filters, repository-detail-loads-branches-lazily
test('filter, chip, select, panel with lazily read branches, detail page, back', async ({ page }) => {
  await stub(page, { codeBrowser: 'https://codegrapher.dev/', branchesDelayMs: 600 })
  const expectClean = await watch(page)
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/cockpit/repositories')
  await expect(listRows(page)).toHaveCount(3)
  // One row for the repository on three machines, with a chip for each.
  const go = listRows(page).filter({ hasText: 'sneat-go' })
  await expect(go.locator('a.machine')).toHaveText(['alpha', /beta\s*3 h/, /gamma\s*2 d · stale/])
  await expect(page.locator('.count')).toHaveText('3 of 3')
  await expect(go).toHaveCSS('cursor', 'pointer')
  const repositoryName = go.locator('app-repo-name strong')
  await repositoryName.hover()
  await expect(repositoryName).toHaveCSS('text-decoration-line', 'underline')
  const machineName = go.locator('a.machine .machine-name').first()
  await machineName.hover()
  await expect(machineName).toHaveCSS('cursor', 'pointer')
  await expect(machineName).toHaveCSS('text-decoration-line', 'underline')

  // A wildcard filter, then a chip.
  await page.getByRole('textbox', { name: 'Filter repositories' }).fill('sneat-*/*')
  await expect(listRows(page)).toHaveCount(2)
  await expect(page).toHaveURL(/q=sneat-/)
  await page.getByRole('button', { name: 'Has worktrees' }).click()
  await expect(page).toHaveURL(/chips=worktrees/)
  await expect(listRows(page)).toHaveCount(2)
  await page.getByRole('textbox', { name: 'Filter repositories' }).fill('sneat-co/*')
  await expect(listRows(page)).toHaveCount(1)

  // Selecting a row opens the panel: nothing is asked of the branches route until the panel is there, and then only for the first machine.
  expect(requests).toEqual([])
  await listRows(page).first().locator('[role=gridcell]').nth(2).click()
  await expect(page).toHaveURL(/sel=go-a/)
  const panel = page.getByRole('complementary')
  await expect(panel.getByRole('heading', { level: 2 })).toHaveText('sneat-co/sneat-go')
  await expect(panel.locator('app-repository-machine-section')).toHaveCount(3)
  await expect(panel.locator('.skeleton')).toHaveCount(3)
  await expect(panel.locator('.branch-name').first()).toHaveText('main')
  await expect(panel.locator('.skeleton')).toHaveCount(0)
  expect(requests).toEqual(['go-a'])
  // The second machine is closed until opened; opening it asks for its own checkout and shows the daemon's reason.
  const beta = panel.locator('app-repository-machine-section').nth(1)
  await expect(beta.locator('details')).not.toHaveAttribute('open', '')
  await beta.locator('summary').click()
  await expect(beta.getByText('its branches are listed on that machine')).toBeVisible()
  expect(requests).toEqual(['go-a', 'go-b'])
  await expect(panel.getByText('Copy template')).toBeVisible()

  // The detail page is the same content.
  const details = panel.getByRole('link', { name: 'Open repository details', exact: true })
  await details.hover()
  await expect(details).toHaveCSS('cursor', 'pointer')
  await expect(details).toHaveCSS('text-decoration-line', 'underline')
  await details.click()
  await expect(page).toHaveURL(/\/cockpit\/repositories\/github\.com\/sneat-co\/sneat-go$/)
  const content = page.locator('app-repository-panel')
  await expect(content.getByRole('heading', { level: 2 })).toHaveText('sneat-co/sneat-go')
  await expect(content.locator('app-repository-machine-section')).toHaveCount(3)
  await expect(content.locator('.branch-name').first()).toHaveText('main')
  await expect(content.locator('section').last()).toHaveAttribute('aria-label', 'Raw data')
  await page.goBack()
  await expect(page).toHaveURL(/q=sneat-co/)
  await expect(page.getByRole('textbox', { name: 'Filter repositories' })).toHaveValue('sneat-co/*')
  await expectClean()
})

// cockpit-views#ac:repository-detail-loads-branches-lazily: the older repository id still opens the page
test('the older repository id and the address by name both open the merged repository', async ({ page }) => {
  await stub(page)
  const expectClean = await watch(page)
  for (const address of ['/cockpit/repositories/go-b', '/cockpit/repositories/github.com/SNEAT-co/sneat-go', '/cockpit/repositories/-/acme/lone']) {
    await page.goto(address)
    await expect(page.locator('app-repository-panel h2')).toHaveText(address.endsWith('lone') ? 'acme/lone' : 'sneat-co/sneat-go')
  }
  await expect(page.locator('app-repository-panel')).toContainText('scan timed out')
  await page.goto('/cockpit/repositories/github.com/nobody/nothing')
  await expect(page.getByText('This repository is not in the fleet document')).toBeVisible()
  await expectClean()
})

// cockpit-views#ac:repositories-sort-presets
test('Recent, Most worktrees and Most branches switch the order in one click and survive a reload', async ({ page }) => {
  await stub(page)
  const expectClean = await watch(page)
  await page.goto('/cockpit/repositories')
  const group = page.getByRole('group', { name: 'Show' })
  await expect(group.getByRole('radio', { name: 'Recent' })).toBeChecked()
  await expectNames(page, ['sneat-co/sneat-go', 'sneat-dev/wb', 'acme/lone'])

  await group.getByText('Most branches').click()
  await expect(page).toHaveURL(/sort=branches&dir=desc/)
  await expectNames(page, ['sneat-dev/wb', 'sneat-co/sneat-go', 'acme/lone'])

  await group.getByText('Most worktrees').click()
  await expect(page).toHaveURL(/sort=worktrees&dir=desc/)
  await expectNames(page, ['sneat-co/sneat-go', 'sneat-dev/wb', 'acme/lone'])

  await page.reload()
  await expect(group.getByRole('radio', { name: 'Most worktrees' })).toBeChecked()
  await expectNames(page, ['sneat-co/sneat-go', 'sneat-dev/wb', 'acme/lone'])

  // The radio group is a keyboard control, and a header click is reflected in it.
  await group.getByRole('radio', { name: 'Most worktrees' }).focus()
  await page.keyboard.press('ArrowRight')
  await expect(page).toHaveURL(/sort=branches&dir=desc/)
  const entries = await page.evaluate(() => history.length)
  await page.getByRole('button', { name: 'Repository', exact: true }).click()
  await expect(page).toHaveURL(/sort=repository/)
  await expect(group.getByRole('radio', { checked: true })).toHaveCount(0)
  // A sort replaces the history entry: it adds none for back to walk through.
  expect(await page.evaluate(() => history.length)).toBe(entries)
  await expectClean()
})

// cockpit-views#ac:repository-actions-follow-configuration
test('the browse-code button needs a code browser, and the host button an address', async ({ page }) => {
  await stub(page)
  await page.goto('/cockpit/repositories')
  await expect(listRows(page)).toHaveCount(3)
  await expect(page.getByRole('link', { name: /Browse the code/ })).toHaveCount(0)
  const host = page.getByRole('link', { name: 'Open sneat-co/sneat-go on github.com' })
  await expect(host).toHaveAttribute('href', 'https://github.com/sneat-co/sneat-go')
  await expect(host).toHaveAttribute('rel', 'noopener noreferrer')
  await expect(host).toHaveAttribute('title', 'Open on github.com')
  await expect(listRows(page).filter({ hasText: 'acme/lone' }).locator('a.icon')).toHaveCount(0)
  await page.unrouteAll()
  await stub(page, { codeBrowser: 'https://code.example.test/' })
  await page.goto('/cockpit/repositories')
  await expect(page.getByRole('link', { name: 'Browse the code of sneat-dev/wb' })).toHaveAttribute('href', 'https://code.example.test/github.com/sneat-dev/wb')
})

test('a machine chip opens the panel at that machine\'s checkout, and a cell too narrow for every chip says how many it left out', async ({ page }) => {
  await stub(page)
  const expectClean = await watch(page)
  await page.goto('/cockpit/repositories')
  const row = listRows(page).first()
  // Three machines do not fit the cell: the chips that do are whole, the others are named in a "+n".
  const note = row.locator('.more.fitted')
  await expect(note).toBeVisible()
  await expect(row.locator('a.machine[hidden]')).toHaveCount(1)
  await expect(note).toHaveText('+1')
  await expect(note).toHaveAttribute('title', 'gamma')
  expect(await row.locator('a.machine:not([hidden]) .machine-name').evaluateAll((names) => names.every((name) => name.scrollWidth <= name.clientWidth))).toBe(true)
  await row.locator('a.machine:not([hidden])').first().click()
  await expect(page).toHaveURL(/sel=go-a#machine-mach-alpha$/)
  const section = page.getByRole('complementary').locator('app-repository-machine-section').nth(0)
  await expect(section.locator('details')).toHaveAttribute('open', '')
  await expect(section).toBeInViewport()
  await expectClean()
})

test('at 360 px the list does not scroll sideways, and the panel is a sheet that Esc closes', async ({ page }) => {
  await stub(page)
  const expectClean = await watch(page)
  await page.setViewportSize({ width: 360, height: 800 })
  await page.goto('/cockpit/repositories')
  await expect(listRows(page).first()).toBeVisible()
  const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
  expect(await fits()).toBe(true)
  await listRows(page).first().locator('[role=gridcell]').first().click()
  const sheet = page.getByRole('dialog')
  await expect(sheet).toBeVisible()
  expect(await fits()).toBe(true)
  await page.keyboard.press('Escape')
  await expect(sheet).toBeHidden()
  await page.goto('/cockpit/repositories/github.com/sneat-co/sneat-go')
  await expect(page.locator('app-repository-panel h2')).toBeVisible()
  expect(await fits()).toBe(true)
  await expectClean()
})

// cockpit-views#ac:columns-are-few-and-uniform-ones-hidden: the seven is a default; the page declares eight columns and an actions cell.
test('a wide list shows all eight columns and the actions cell, with Agents and PRs, and a narrower one drops the quietest first', async ({ page }) => {
  await stub(page)
  const busy = {
    ...fleet,
    // A GitLab group/sub/project has no host/owner/name address: it opens by entry id.
    repositories: [...fleet.repositories.map((repository) => (repository.id === 'go-a' ? { ...repository, active_agent_count: 2 } : repository)), { id: 'gl-1', ...alpha, host: 'gitlab.com', name: 'group/sub/project', default_branch: 'main', worktree_count: 0, last_activity_at: ago(400 * hour) }],
    pull_requests: [{ id: 'p1', ...alpha, repository: 'go-a', worktree: 'w1', number: 7, state: 'open', checks_total: 4, checks_passed: 4, checks_green: true, mergeable: 'mergeable', checked_at: now }],
  }
  await page.route('**/api/v1/cockpit/fleet', (route) => route.fulfill({ json: busy, headers: { ETag: '"busy"', 'Cache-Control': 'no-cache', ...checkedAt() } }))
  const headers = () => page.locator('.head [role=columnheader]:not(.open-cell)').allInnerTexts()
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/cockpit/repositories')
  await expect(listRows(page)).toHaveCount(4)
  expect(await headers()).toEqual(['Repository', 'Machines', 'Worktrees', 'Agents', 'PRs', 'Branches', 'Code index', 'Last activity', 'Links'])
  // The actions header is for assistive technology: it is in the page and is not drawn.
  const links = page.getByRole('columnheader', { name: 'Links' })
  await expect(links).toBeAttached()
  expect(await links.evaluate((header) => header.textContent?.trim() === 'Links' && header.querySelector('.visually-hidden') !== null)).toBe(true)
  expect(await links.locator('.visually-hidden').evaluate((element) => element.getBoundingClientRect().width)).toBeLessThanOrEqual(1)
  // Beside a panel there is less room: Agents and PRs go first.
  await listRows(page).first().click()
  await expect(page.locator('app-side-panel')).toBeVisible()
  const beside = await headers()
  expect(beside).not.toContain('Agents')
  expect(beside).not.toContain('PRs')
  expect(beside.slice(0, 2)).toEqual(['Repository', 'Machines'])
  await page.setViewportSize({ width: 1024, height: 768 })
  await page.goto('/cockpit/repositories')
  await expect(listRows(page)).toHaveCount(4)
  const tablet = await headers()
  expect(tablet).not.toContain('Agents')
  expect(tablet).toContain('Last activity')

  // The three-segment name opens by entry id from the row's page button, and from the palette.
  await page.goto('/cockpit/repositories')
  await listRows(page).filter({ hasText: 'group/sub/' }).getByRole('link', { name: /^Open group\/sub\/project/ }).click()
  await expect(page).toHaveURL(/\/cockpit\/repositories\/gl-1$/)
  await expect(page.getByRole('heading', { level: 2 })).toContainText('group/sub/project')
  await page.goto('/cockpit/')
  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: 'Search' })
  await dialog.getByRole('combobox').fill('sub/project')
  await dialog.getByRole('group', { name: 'Repositories' }).getByRole('option').first().click()
  await expect(page).toHaveURL(/\/cockpit\/repositories\/gl-1$/)
})
