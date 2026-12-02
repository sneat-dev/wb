import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core'
import { FleetModel, TaskView } from '@sneat/dev-desk-fleet-data'
import { GLYPH_CHECK_CIRCLE, Glyph, RelativeTime, StateBadge } from '@sneat/dev-desk-ui/control'
import { counted, isoOf } from './home-format'
import { HomeTaskNavigation } from './task-navigation'

/**
 * Home "Resume" (REQ:home-resume): the last five tasks by activity, each with its state badge and
 * age. The task name and its repositories open their respective detail pages.
 */
@Component({
  selector: 'app-resume',
  imports: [HomeTaskNavigation, Glyph, RelativeTime, StateBadge],
  templateUrl: './resume-section.html',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class ResumeSection {
  readonly model = input.required<FleetModel>()

  protected readonly tasks = computed(() => this.model().resume)
  protected readonly idle = GLYPH_CHECK_CIRCLE
  protected readonly iso = isoOf
  protected readonly where = (task: TaskView) => counted(task.worktrees.length, 'worktree')
}
