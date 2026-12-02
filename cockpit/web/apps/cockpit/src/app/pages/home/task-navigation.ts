import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core'
import { RouterLink } from '@angular/router'
import { AppLink, FleetModel, linkTarget, taskDetailLink } from '@sneat/dev-desk-fleet-data'

@Component({
  selector: 'app-home-task-navigation',
  imports: [RouterLink],
  templateUrl: './task-navigation.html',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class HomeTaskNavigation {
  readonly model = input.required<FleetModel>()
  readonly name = input.required<string>()

  protected readonly task = computed(() => taskDetailLink(this.name()))
  protected readonly target = linkTarget
  protected readonly repositories = computed(() => {
    const model = this.model()
    const task = model.taskNamed(this.name())
    const repositories = new Map<string, { name: string; link: AppLink }>()
    for (const entry of [...(task?.worktrees ?? []), ...(task?.pullRequests ?? []), ...(task?.agents ?? [])]) {
      const repository = entry.repository === undefined ? undefined : model.repositoryNavigation(entry.repository)
      if (repository !== undefined) repositories.set(repository.link.path, repository)
    }
    return [...repositories.values()]
  })
}
