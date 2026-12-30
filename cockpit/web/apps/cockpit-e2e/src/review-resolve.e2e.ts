import {expect,test} from '@playwright/test'
import {fleet,stub,watch} from './support'

test('Review and resolve submits exact targets and restores queued, running, completed and failed worker results',async({page})=>{
 const clean=await watch(page)
 await stub(page)
 await page.addInitScript(()=>localStorage.setItem('wb-cockpit.session-key','a'.repeat(43)))
 await page.route('**/api/v1/cockpit/session',route=>route.fulfill({json:{principal:'owner',capabilities:['fleet.read','review.run','action.resolve']}}))
 const submitted:{target:{kind:string;id:string};idempotency_key:string}[]=[]
 let stage='queued'
 const jobs=()=>submitted.length===0?[]:[{id:submitted[0].idempotency_key.split(':')[0],authority:'review.run',status:stage==='completed'?'completed':stage==='failed'?'needs_attention':'running',items:submitted.map((request,index)=>({target:request.target,label:`Reviewed target ${request.target.id}`,state:stage,operation_id:`operation-${index}`,progress:stage==='queued'?'review.run is queued for worker local.':stage==='running'?'review.run is running on worker local. The review agent has a read-only sandbox.':undefined,output:stage==='completed'?'Verified review findings: retain the branch until CI passes.':undefined,error:stage==='failed'?'Target changed after preview; no action executed.':undefined}))}]
 await page.route('**/api/v1/cockpit/review-resolve',route=>route.fulfill({json:{jobs:jobs(),workers:[{id:'local',build:'test-build',busy:false}]}}))
 await page.route('**/api/v1/cockpit/actions?**',route=>route.fulfill({json:{actions:[{id:'review.run',title:'Review',applicable:true,authorized:true,capability:'review.run',safety:'safe',parameters:[]}]}}))
 await page.route('**/api/v1/cockpit/actions/review.run/preview',async route=>{
  const body=route.request().postDataJSON()
  expect(Object.keys(body).sort()).toEqual(['parameters','target'])
  await route.fulfill({json:{token:`preview-${body.target.id}`,summary:`Review exact ${body.target.id} without modifying source content.`,confirmation:'',expires_at:new Date(Date.now()+300000).toISOString()}})
 })
 await page.route('**/api/v1/cockpit/actions/review.run/run',async route=>{
  expect(route.request().headers()['x-wb-cockpit-session-key']).toBe('a'.repeat(43))
  const body=route.request().postDataJSON()
  expect(body.worker_id).toBe('local');expect(body.argv).toBeUndefined();expect(body.command).toBeUndefined()
  submitted.push(body)
  await route.fulfill({status:202,json:{operation_id:`operation-${submitted.length}`}})
 })
 await page.goto('/cockpit/tasks')
 await page.getByRole('button',{name:'Review and resolve',exact:true}).click()
 await page.getByLabel(new RegExp(`add-search.*worktree ${fleet.worktrees[0].id}`)).check()
 await page.getByLabel(new RegExp(`fix-index.*worktree ${fleet.worktrees[1].id}`)).check()
 await page.getByRole('button',{name:'Preview selected targets'}).click()
 await expect(page.getByText('Review exact wt-1 without modifying source content.')).toBeVisible()
 await expect(page.getByText('Review exact wt-2 without modifying source content.')).toBeVisible()
 await page.getByRole('combobox',{name:'Action worker'}).selectOption('local')
 await page.getByRole('button',{name:'Confirm and run selected action'}).click()
 await expect(page.getByText('2 items · 2 queued')).toBeVisible()
 expect(submitted.map(item=>item.target.id)).toEqual(['wt-1','wt-2'])
 expect(submitted[0].idempotency_key.split(':')[0]).toBe(submitted[1].idempotency_key.split(':')[0])
 expect(submitted[0].idempotency_key).not.toBe(submitted[1].idempotency_key)
 stage='running'
 await expect(page.getByText('2 items · 0 queued · 2 running')).toBeVisible()
 stage='completed'
 await expect(page.getByText('Verified review findings: retain the branch until CI passes.')).toHaveCount(2)
 await page.reload()
 await expect(page.getByText('Verified review findings: retain the branch until CI passes.')).toHaveCount(2)
 expect(submitted).toHaveLength(2)
 // Nothing is active any more, so the queue is read slowly: opening the page reads it at once.
 stage='failed'
 await page.reload()
 await expect(page.getByText('Target changed after preview; no action executed.')).toHaveCount(2)
 await clean()
})

test('Anonymous readers receive a sign-in hint and never read private worker progress',async({page})=>{
 await stub(page)
 let privateReads=0
 await page.route('**/api/v1/cockpit/review-resolve',route=>{privateReads++;return route.fulfill({status:401,json:{error:'owner_required'}})})
 await page.goto('/cockpit/tasks')
 await expect(page.getByText(/Review and resolve requires an owner session/)).toBeVisible()
 expect(privateReads).toBe(0)
 await expect(page.getByRole('button',{name:'Review and resolve',exact:true})).toHaveCount(0)
})
