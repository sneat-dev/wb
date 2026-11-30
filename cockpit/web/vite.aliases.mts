import { resolve } from 'node:path'

// The workspace's library entry points, as tsconfig.base.json maps them for the
// Angular build; Vitest does not read those paths, so it is given the same map.
// The more specific name comes first. A page that needs one component imports its own
// entry (`@sneat/dev-console-ui/code-index-label`), not the barrel, so it does not pull in the others.
export const workspaceAliases = [
  { find: '@sneat/dev-console-fleet-data/home-details', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/home-details.ts') },
  { find: '@sneat/dev-console-fleet-data/panel', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/panel.ts') },
  { find: '@sneat/dev-console-fleet-data/task-reason', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/task-reason.ts') },
  { find: '@sneat/dev-console-fleet-data/commands', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/commands.ts') },
  { find: '@sneat/dev-console-fleet-data/list', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/list.ts') },
  { find: '@sneat/dev-console-fleet-data/lazy-client', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/lazy-client.ts') },
  { find: '@sneat/dev-console-fleet-data/testing', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/testing.ts') },
  { find: '@sneat/dev-console-fleet-data', replacement: resolve(import.meta.dirname, 'libs/fleet-data/src/index.ts') },
  { find: '@sneat/dev-console-ui/viewport-mount', replacement: resolve(import.meta.dirname, 'libs/ui/src/lib/viewport-mount/viewport-mount.ts') },
  { find: '@sneat/dev-console-ui/state', replacement: resolve(import.meta.dirname, 'libs/ui/src/state.ts') },
  { find: '@sneat/dev-console-ui/status', replacement: resolve(import.meta.dirname, 'libs/ui/src/status.ts') },
  { find: '@sneat/dev-console-ui/code-index-label', replacement: resolve(import.meta.dirname, 'libs/ui/src/lib/code-index-label/code-index-label.ts') },
  { find: '@sneat/dev-console-ui/code-index-panel', replacement: resolve(import.meta.dirname, 'libs/ui/src/lib/code-index-panel/code-index-panel.ts') },
  { find: '@sneat/dev-console-ui/list-host', replacement: resolve(import.meta.dirname, 'libs/ui/src/lib/list/list-host.ts') },
  { find: '@sneat/dev-console-ui/list', replacement: resolve(import.meta.dirname, 'libs/ui/src/lib/list/index.ts') },
  { find: '@sneat/dev-console-ui/panel', replacement: resolve(import.meta.dirname, 'libs/ui/src/lib/panel/index.ts') },
  { find: '@sneat/dev-console-ui/control', replacement: resolve(import.meta.dirname, 'libs/ui/src/control.ts') },
  { find: '@sneat/dev-console-ui/chart', replacement: resolve(import.meta.dirname, 'libs/ui/src/chart.ts') },
  { find: '@sneat/dev-console-ui', replacement: resolve(import.meta.dirname, 'libs/ui/src/index.ts') },
]
