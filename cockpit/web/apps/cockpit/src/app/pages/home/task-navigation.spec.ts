import { TestBed } from '@angular/core/testing'
import { provideRouter } from '@angular/router'
import { fleet, modelOf } from './home-testing'
import { HomeTaskNavigation } from './task-navigation'

async function render(name: string, document = fleet()) {
  TestBed.resetTestingModule()
  TestBed.configureTestingModule({ providers: [provideRouter([])] })
  const fixture = TestBed.createComponent(HomeTaskNavigation)
  fixture.componentRef.setInput('model', modelOf(document))
  fixture.componentRef.setInput('name', name)
  await fixture.whenStable()
  return fixture.nativeElement as HTMLElement
}

describe('HomeTaskNavigation', () => {
  it('links the task and lists distinct repositories in order, even when multiple entries report the same repository', async () => {
    const document = fleet()
    const worktree = document.worktrees.find((entry) => entry.task === 'improve-docs')!
    const repository = document.repositories.find((entry) => entry.id === worktree.repository)!
    document.repositories.push({ ...repository, id: 'replica', route: 'cached', host: undefined, name: repository.name.toUpperCase() })
    document.worktrees.push({ ...worktree, id: 'replica-worktree', repository: 'replica' })
    const root = await render('improve-docs', document)
    expect(root.querySelector('.home-task')?.getAttribute('href')).toBe('/tasks/detail?task=improve-docs')
    expect(root.querySelector('.home-task-repositories')?.textContent?.trim()).toBe('sneat-dev/wb, sneat-co/sneat-go')
    expect([...root.querySelectorAll('.home-task-repositories a')].map((link) => link.getAttribute('href'))).toEqual([
      '/repositories/github.com/sneat-dev/wb',
      '/repositories/github.com/sneat-co/sneat-go',
    ])
  })

  it('omits the repository line when the task has no known repository', async () => {
    const root = await render('no repository')
    expect(root.querySelector('.home-task')?.getAttribute('href')).toBe('/tasks/detail?task=no%20repository')
    expect(root.querySelector('.home-task-repositories')).toBeNull()
  })
})
