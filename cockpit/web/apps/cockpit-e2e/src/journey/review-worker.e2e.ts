import { execFileSync, spawn, type ChildProcess } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { once } from 'node:events'
import { join, resolve } from 'node:path'
import { expect, test, type Page, type Request } from '@playwright/test'
import { freePort, isolatedEnv } from './isolation'

const workerId = 'disposable-review-worker'

// No installed service participates. The foreground daemon and worker run as
// direct children with a temporary home, projects root, socket and loopback port.
async function stopChild(child?: ChildProcess): Promise<void> {
  if (!child || child.exitCode !== null || child.signalCode !== null) return
  const exit = once(child, 'exit')
  child.kill('SIGTERM')
  const timer = setTimeout(() => child.kill('SIGKILL'), 5000)
  try { await exit } finally { clearTimeout(timer) }
}

async function repeatSubmission(page: Page, request: Request) {
  const headers = await request.allHeaders()
  const key = headers['x-wb-cockpit-session-key']
  const body = request.postData()
  if (!key || !body) throw new Error('Review submission lacks the owner header or body')
  return page.evaluate(async ({ path, key, body }) => {
    const response = await fetch(path, {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Wb-Cockpit-Session-Key': key }, body,
    })
    return { status: response.status, receipt: await response.json() as { operation_id: string } }
  }, { path: new URL(request.url()).pathname, key, body })
}

test('disposable branches reach a named worker and a changed target cannot be deleted', async ({ page }) => {
  test.skip(process.platform !== 'linux', 'The foreground worker journey is isolated on Linux.')
  test.setTimeout(300_000)
  page.setDefaultTimeout(20_000)
  const dir = mkdtempSync('/tmp/wbr-')
  const projects = join(dir, 'projects')
  const repo = join(projects, 'github.com', 'journey', 'review')
  const bare = join(dir, 'origin.git')
  const env = isolatedEnv(dir, process.env)
  const bin = join(dir, 'bin')
  const wb = join(bin, 'wb')
  const port = await freePort()
  const origin = `http://127.0.0.1:${port}`
  const run = (cwd: string, cmd: string, args: string[]) => execFileSync(cmd, args, { cwd, env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], timeout: 45_000 })
  const git = (...args: string[]) => run(repo, 'git', args).trim()
  const wbArgs = (...args: string[]) => ['--projects-root', projects, ...args]
  const evidence: Record<string, unknown> = { worker: workerId, repository: 'journey/review', forge: 'read-only fixture for matching refs and pull-request lists' }
  const receiptsPath = test.info().outputPath('disposable-worker-receipts.json')
  const checkpoint = () => writeFileSync(receiptsPath, JSON.stringify(evidence, null, 2))
  let daemon: ChildProcess | undefined
  let worker: ChildProcess | undefined
  try {
    for (const path of [join(dir, 'home'), join(dir, 'tmp'), bin, repo]) mkdirSync(path, { recursive: true })
    execFileSync('go', ['build', '-o', wb, './cmd/wb'], { cwd: resolve(process.cwd(), '../..'), timeout: 240_000 })
    // The forge double serves read-only refs and pull-request evidence for the disposable bare
    // remote. Unknown endpoints, including every provider write, fail closed.
    writeFileSync(join(bin, 'gh'), `#!/bin/sh
case "$1:$2:$3" in
  api:repos/journey/review/git/matching-refs/heads/*:--include)
    branch=$(basename "$2")
    if sha=$(git --git-dir="${bare}" rev-parse --verify "refs/heads/$branch" 2>/dev/null); then
      printf 'HTTP/2 200 OK\\r\\n\\r\\n[{"ref":"refs/heads/%s","object":{"sha":"%s"}}]\\n' "$branch" "$sha"
    else
      printf 'HTTP/2 200 OK\\r\\n\\r\\n[]\\n'
    fi ;;
  api:--paginate:repos/journey/review/pulls?head=journey%3Acandidate-*|api:--paginate:repos/journey/review/pulls?base=candidate-*)
    # Only the lifecycle command on the worker asks for open pull requests.
    # Hold the first command here so the browser can observe both queue states.
    i=0
    while [ ! -f "${dir}/continue-worker" ] && [ "$i" -lt 250 ]; do
      sleep 0.1
      i=$((i + 1))
    done
    printf '[]\\n' ;;
  *) exit 1 ;;
esac
`, { mode: 0o700 })
    env['PATH'] = `${bin}:${env['PATH']}`
    git('init', '--bare', '-b', 'main', bare)
    git('init', '-b', 'main')
    git('remote', 'add', 'origin', bare)
    writeFileSync(join(repo, 'README.md'), '# Disposable review fixture\n')
    writeFileSync(join(repo, 'duration.js'), 'export function minutesFromHours(hours) { return hours * 60 }\n')
    git('add', 'README.md', 'duration.js')
    git('commit', '-m', 'Initial fixture')
    git('push', '-u', 'origin', 'main')
    git('remote', 'set-head', 'origin', 'main')
    for (const branch of ['candidate-a', 'candidate-b', 'candidate-stale']) {
      git('branch', branch)
      git('push', '-u', 'origin', branch)
    }
    evidence['initialHead'] = git('rev-parse', 'HEAD')
    const modelURL = process.env['WB_REVIEW_JOURNEY_URL']
    if (modelURL) {
      const endpoint = new URL(modelURL)
      if (endpoint.protocol !== 'https:' || endpoint.hostname !== '127.0.0.1') throw new Error('Review journey requires local TLS inference')
      const config = join(dir, 'home', 'config', 'wb')
      mkdirSync(config, { recursive: true })
      const credential = join(dir, 'fixture.key')
      writeFileSync(credential, 'disposable-local-inference-token', { mode: 0o600 })
      writeFileSync(join(config, 'wb.yaml'), JSON.stringify({ agents: {
        providers: { journey: { base_url: endpoint.href, credential_file: credential, wire_api: 'responses' } },
        profiles: { 'fixture-review': { harness: 'codex', provider: 'journey', model: process.env['WB_REVIEW_JOURNEY_MODEL'] } },
        task_types: { 'cockpit-review': { profile: 'fixture-review', worktree: 'current' } },
      } }))
      const cert = process.env['WB_REVIEW_JOURNEY_CA']
      if (!cert) throw new Error('Provide the certificate for the loopback inference server')
      env['SSL_CERT_FILE'] = cert
    }
    daemon = spawn(wb, wbArgs('daemon', 'serve', '--listen', `127.0.0.1:${port}`), { cwd: dir, env, stdio: ['ignore', 'ignore', 'pipe'] })
    let startupError = ''
    daemon.stderr?.on('data', chunk => { startupError += String(chunk).slice(0, 2048) })
    await expect.poll(async () => {
      if (daemon?.exitCode != null) throw new Error(`Foreground daemon exited: ${startupError}`)
      return page.request.get(origin + '/cockpit/').then(r => String(r.status())).catch(e => String(e))
    }, { timeout: 20_000 }).toBe('200')
    const printed = JSON.parse(run(dir, wb, wbArgs('cockpit', '--listen', `127.0.0.1:${port}`, '--print-url', '--format', 'json'))) as { login_url: string }
    await page.goto(printed.login_url)
    await page.waitForURL(`${origin}/cockpit/`)
    worker = spawn(wb, wbArgs('worker', 'connect', '--id', workerId, '--root', projects, '--cpu-capacity', '1'), { cwd: dir, env, stdio: ['ignore', 'ignore', 'pipe'] })
    await page.goto(origin + '/cockpit/tasks')
    const panel = page.getByRole('region', { name: 'Review and resolve' })
    await panel.getByRole('button', { name: 'Review and resolve', exact: true }).click()
    await panel.getByLabel('Target repository').selectOption({ label: 'journey/review' })
    if (modelURL) {
      // The daemon grants a read-only review 30 minutes. Include browser startup,
      // polling and the guarded follow-up after the worker finishes.
      test.setTimeout(35 * 60_000)
      writeFileSync(join(repo, 'duration.js'), 'export function minutesFromHours(hours) { return hours * 17 }\n')
      await panel.getByRole('checkbox', { name: /candidate-a/ }).check()
      await panel.getByLabel('Allowed action').selectOption('review.run')
      await panel.getByRole('button', { name: 'Preview selected targets' }).click()
      await panel.getByLabel('Action worker').selectOption(workerId)
      const reviewed = page.waitForResponse(r => r.url().endsWith('/actions/review.run/run') && r.request().method() === 'POST')
      await panel.getByRole('button', { name: 'Confirm and run selected action' }).click()
      const admission = await reviewed
      expect(admission.status()).toBe(202)
      const reviewReceipt = await admission.json() as { operation_id: string }
      const review = panel.locator('.job').filter({ hasText: 'review.run' })
      await expect(review).toContainText('candidate-a')
      await expect(review).toContainText(/review\.run · (completed|needs_attention)/, { timeout: 32 * 60_000 })
      await expect(review).toContainText('review.run · completed')
      const recommendation = await review.locator('pre').innerText()
      evidence['review'] = { ...reviewReceipt, model: process.env['WB_REVIEW_JOURNEY_MODEL'], recommendation }
      checkpoint()
      // The submitted prompt contains the name of the changed file, not its contents.
      // Only a review that inspected the disposable checkout can diagnose the multiplier.
      expect(recommendation).toMatch(/\b17\b/)
      expect(recommendation).toMatch(/\b60\b/)
      await page.reload()
      await expect(review.locator('pre')).toHaveText(recommendation)
      git('restore', '--', 'duration.js')
      await panel.getByRole('button', { name: 'Review and resolve', exact: true }).click()
      await panel.getByLabel('Target repository').selectOption({ label: 'journey/review' })
    }
    for (const branch of ['candidate-a', 'candidate-b']) await panel.getByRole('checkbox', { name: new RegExp(branch) }).check()
    await panel.getByLabel('Allowed action').selectOption('branch.delete')
    await panel.getByRole('button', { name: 'Preview selected targets' }).click()
    for (const branch of ['candidate-a', 'candidate-b']) await panel.getByLabel(`Type ${branch} to confirm`).fill(branch)
    await panel.getByLabel('Action worker').selectOption(workerId)
    const submissions: Request[] = []
    page.on('request', request => {
      if (new URL(request.url()).pathname.endsWith('/actions/branch.delete/run')) submissions.push(request)
    })
    await panel.getByRole('button', { name: 'Confirm and run selected action' }).click()
    await expect.poll(() => submissions.length).toBe(2)
    const original = submissions[0]
    if (!original) throw new Error('Missing first submission')
    const accepted = await original.response()
    if (!accepted) throw new Error('Missing submission receipt')
    const first = await accepted.json() as { operation_id: string }
    const ops = await Promise.all(submissions.map(async request => {
      const response = await request.response()
      if (!response) throw new Error('Second target receipt missing')
      expect(response.status()).toBe(202)
      return (await response.json() as { operation_id: string }).operation_id
    }))
    expect(new Set(ops).size).toBe(2)
    const retry = await repeatSubmission(page, original)
    expect(accepted.status()).toBe(202)
    expect(retry).toEqual({ status: 200, receipt: first })
    evidence['retriedOperation'] = { original: first.operation_id, retry: retry.receipt.operation_id, retryStatus: retry.status }
    await expect(panel.locator('.job').filter({hasText: 'branch.delete'})).toContainText('2 targets')
    const progress = panel.locator('.job').filter({ hasText: 'branch.delete' })
    await expect(progress.locator('li')).toHaveCount(2)
    await expect(progress).toContainText('running')
    await expect(progress).toContainText('queued')
    await page.reload()
    await expect(progress.locator('li')).toHaveCount(2)
    await expect(progress).toContainText('running')
    await expect(progress).toContainText('queued')
    evidence['reloadedProgress'] = await progress.locator('li').allInnerTexts()
    writeFileSync(join(dir, 'continue-worker'), 'release')
    await expect(progress).toContainText(/branch\.delete · (completed|needs_attention)/, { timeout: 60_000 })
    await expect(progress).toContainText('branch.delete · completed')
    evidence['dispositions'] = { operationIds: ops, terminal: await progress.locator('li').allInnerTexts() }
    for (const branch of ['candidate-a', 'candidate-b']) {
      await expect(progress.locator('li').filter({ hasText: branch })).toContainText('Guarded command completed')
      expect(git('branch', '--list', branch)).toBe('')
      expect(git('--git-dir', bare, 'branch', '--list', branch)).toBe('')
    }

    await panel.getByRole('button', { name: 'Review and resolve', exact: true }).click()
    await panel.getByLabel('Target repository').selectOption({ label: 'journey/review' })
    await panel.getByRole('checkbox', { name: /candidate-stale/ }).check()
    await panel.getByLabel('Allowed action').selectOption('branch.delete')
    await panel.getByRole('button', { name: 'Preview selected targets' }).click()
    await panel.getByLabel('Type candidate-stale to confirm').fill('candidate-stale')
    // Advance the disposable branch between preview and confirm.
    const next = git('commit-tree', 'HEAD^{tree}', '-p', 'HEAD', '-m', 'New fixture revision')
    git('update-ref', 'refs/heads/candidate-stale', next)
    await panel.getByLabel('Action worker').selectOption(workerId)
    await panel.getByRole('button', { name: 'Confirm and run selected action' }).click()
    await expect(panel.getByRole('alert')).toContainText('409')
    evidence['staleTarget'] = { branch: 'candidate-stale', changedHead: next, message: await panel.getByRole('alert').innerText() }
    expect(git('rev-parse', 'refs/heads/candidate-stale')).toBe(next)
    await expect(progress.locator('li')).toHaveCount(2)
    evidence['removedLocalAndBareRefs'] = ['candidate-a', 'candidate-b']
    checkpoint()
    await test.info().attach('Disposable worker receipts', { path: receiptsPath, contentType: 'application/json' })
  } finally {
    await stopChild(worker)
    await stopChild(daemon)
    rmSync(dir, { recursive: true, force: true })
  }
})
