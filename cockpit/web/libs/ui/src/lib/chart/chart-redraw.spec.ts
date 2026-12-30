import type { ChartConfiguration } from 'chart.js'
import { chartConfiguration } from './chart-config'
import type { ChartTheme } from './chart-theme'

// The engine with the real Chart.js (chart-engine.spec.ts fakes it), on a canvas that records the colours it was
// filled with and with animation frames that only the test runs.

const LIGHT = 'rgb(63, 81, 214)'
const DARK = 'rgb(143, 157, 255)'

const theme = (bar: string): ChartTheme => ({
  line: bar,
  fill: bar,
  bar,
  barHover: bar,
  barMuted: bar,
  barSoft: bar,
  grid: 'grey',
  tick: 'grey',
  tooltipBackground: 'black',
  tooltipText: 'white',
  font: 'sans-serif',
})
const config = (bar: string): ChartConfiguration =>
  chartConfiguration({ kind: 'horizontal-bars', title: 'Time', valueLabel: 'Hours', bars: [{ label: 'a', value: 2 }, { label: 'b', value: 1 }] }, { theme: theme(bar), reducedMotion: false })

/** A canvas of 200 by 100 pixels in the page, and the colours of what was filled on it since it was last asked. */
function recordingCanvas() {
  const filled: unknown[] = []
  const state: Record<string | symbol, unknown> = {}
  const context: unknown = new Proxy(state, {
    get: (target, name) => {
      if (name === 'canvas') return canvas
      if (name === 'measureText') return () => ({ width: 10 })
      if (name === 'fill') return () => filled.push(target['fillStyle'])
      return name in target ? target[name] : () => undefined
    },
  })
  const box = document.createElement('div')
  const canvas = document.createElement('canvas')
  // jsdom lays nothing out: the box says the size the chart takes.
  box.getBoundingClientRect = () => new DOMRect(0, 0, 200, 100)
  canvas.getContext = (() => context) as unknown as typeof canvas.getContext
  box.appendChild(canvas)
  document.body.appendChild(box)
  return { canvas, take: () => filled.splice(0) }
}

describe('redrawing a chart', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.useRealTimers()
    document.body.replaceChildren()
  })

  it('shows the new colours when the colour scheme changes after the last step of the first animation and before the frame that clears it away', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    let frames: (() => void)[] = []
    vi.stubGlobal('requestAnimationFrame', (callback: () => void) => frames.push(callback))
    const frame = () => {
      const due = frames
      frames = []
      due.forEach((callback) => callback())
    }
    vi.stubGlobal('ResizeObserver', class {
      observe = vi.fn()
      unobserve = vi.fn()
      disconnect = vi.fn()
    })
    vi.resetModules()
    const { create } = await import('./chart-engine')
    const { canvas, take } = recordingCanvas()
    const chart = create(canvas, config(LIGHT))
    vi.advanceTimersByTime(1000)
    frame()
    expect(take()).toContain(LIGHT)
    // A page whose frames are held back (a window that is covered, a pane that is hidden) can stay here for long.
    chart.update(config(DARK))
    frame()
    frame()
    const colours = take()
    expect(colours).toContain(DARK)
    expect(colours).not.toContain(LIGHT)
    chart.destroy()
  })
})
