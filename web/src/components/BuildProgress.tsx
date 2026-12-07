import { useEffect, useState } from 'react'

// Visual stepper showing the current image-composition phase. Phases are derived
// server-side from the build log (best-effort) and delivered via SSE "phase"
// events; see internal/api/phases.go.

interface BuildProgressProps {
  // Current phase id (one of the ids in STEPS below).
  phase: string
  // Install-phase counter, when available (0/0 otherwise).
  install: { done: number; total: number }
  // Whether the build failed — the active step is shown in red.
  failed?: boolean
  // When the build was dispatched, used to drive the dispatch progress bar.
  startedAt?: number
}

// Each step covers one or more server phase ids.
const STEPS: { ids: string[]; label: string }[] = [
  { ids: ['dispatching', 'preparing'], label: 'Preparing Infra' },
  { ids: ['packages'], label: 'Resolving & downloading packages' },
  { ids: ['installing'], label: 'Installing packages' },
  { ids: ['generating'], label: 'Generating image' },
  { ids: ['publishing'], label: 'Publishing artifacts' },
  { ids: ['done'], label: 'Done' },
]

// How long the dispatch phase usually takes: claiming a worker and pulling the
// builder image. This drives a progress bar rather than a timeout — nothing is
// cancelled when it elapses, the bar just stops advancing and says so. The
// phase is otherwise silent for minutes, which reads as a hang.
const DISPATCH_ESTIMATE_MS = 3 * 60 * 1000

export function BuildProgress({ phase, install, failed, startedAt }: BuildProgressProps) {
  const current = Math.max(0, STEPS.findIndex((s) => s.ids.includes(phase)))
  const dispatching = phase === 'dispatching' && !failed

  // Re-render once a second only while the dispatch bar is on screen.
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!dispatching) return
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [dispatching])

  const elapsed = dispatching && startedAt ? now - startedAt : 0
  const pct = Math.min(100, (elapsed / DISPATCH_ESTIMATE_MS) * 100)
  const overrun = elapsed > DISPATCH_ESTIMATE_MS

  return (
    <div className="mb-4 rounded-lg border border-slate-200 bg-white p-4">
      <ol className="flex flex-wrap items-center gap-y-3">
        {STEPS.map((p, i) => {
          const done = i < current
          const active = i === current && phase !== 'done'
          const complete = phase === 'done' && i === STEPS.length - 1
          const isFailed = failed && i === current

          const circle = isFailed
            ? 'bg-red-500 text-white'
            : done || complete
              ? 'bg-green-500 text-white'
              : active
                ? 'bg-[#0071c5] text-white'
                : 'bg-slate-200 text-slate-500'

          return (
            <li key={p.label} className="flex items-center">
              <div className="flex items-center gap-2">
                <span
                  className={
                    'flex h-6 w-6 shrink-0 items-center justify-center rounded-full text-xs font-semibold ' +
                    circle +
                    (active ? ' animate-pulse' : '')
                  }
                >
                  {isFailed ? '✕' : done || complete ? '✓' : i + 1}
                </span>
                <span
                  className={
                    'text-xs ' +
                    (active
                      ? 'font-semibold text-[#00285a]'
                      : done || complete
                        ? 'text-slate-600'
                        : 'text-slate-400')
                  }
                >
                  {p.label}
                  {/* Live counter during the install phase */}
                  {active && p.ids.includes('installing') && install.total > 0 && (
                    <span className="ml-1 font-normal text-slate-500">
                      ({install.done}/{install.total})
                    </span>
                  )}
                </span>
              </div>
              {i < STEPS.length - 1 && (
                <span
                  className={
                    'mx-2 hidden h-px w-6 sm:inline-block ' +
                    (done ? 'bg-green-400' : 'bg-slate-200')
                  }
                />
              )}
            </li>
          )
        })}
      </ol>

      {/* The dispatch phase is silent for minutes while a worker is claimed and
          the builder image is pulled. Without this the UI looks wedged. */}
      {dispatching && (
        <div className="mt-3">
          <div className="mb-1 flex items-center justify-between text-xs text-slate-500">
            <span>
              {overrun
                ? 'Still setting up — this is taking longer than usual'
                : 'Claiming a worker and pulling the builder image'}
            </span>
            <span className="font-mono tabular-nums">
              {formatElapsed(elapsed)} / ~{formatElapsed(DISPATCH_ESTIMATE_MS)}
            </span>
          </div>
          <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-200">
            <div
              className={
                'h-full rounded-full transition-[width] duration-1000 ease-linear ' +
                (overrun ? 'bg-amber-400' : 'bg-[#0071c5]')
              }
              style={{ width: `${Math.max(2, pct)}%` }}
            />
          </div>
          {overrun && (
            <p className="mt-1 text-xs text-slate-500">
              The build has not been cancelled. A cold image pull or a busy farm can
              take longer; the log below updates as soon as the worker starts.
            </p>
          )}
        </div>
      )}
    </div>
  )
}

function formatElapsed(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000))
  const m = Math.floor(total / 60)
  const s = total % 60
  return `${m}:${String(s).padStart(2, '0')}`
}
