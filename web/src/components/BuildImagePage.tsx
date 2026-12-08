import { useCallback, useEffect, useState } from 'react'
import { api } from '../api/client'
import {
  isActiveStatus,
  type BuildStatus,
  type HistoryItem,
} from '../api/types'
import { BuildView } from './BuildView'
import { HistorySidebar } from './HistorySidebar'

interface BuildImagePageProps {
  // The active (most recently started) build, owned by App. Null until the
  // first compose of the session.
  buildId: string | null
  // Resubmits the named build's own resolved request (see App.onRetry).
  onRetry: (retriedBuildId: string) => Promise<void>
  retrying: boolean
  // Why the last retry failed (e.g. a 409 while the previous build is still
  // tearing down), or null. Owned by App, which issues the start.
  retryError: string | null
  onStatusChange: (s: BuildStatus) => void
}

export function BuildImagePage({
  buildId,
  onRetry,
  retrying,
  retryError,
  onStatusChange,
}: BuildImagePageProps) {
  const [history, setHistory] = useState<HistoryItem[]>([])
  // Which build is shown on the right. Defaults to the active build; clicking a
  // history row overrides it.
  const [selectedId, setSelectedId] = useState<string | null>(buildId)
  const [clockOffsetMs, setClockOffsetMs] = useState(0)

  const refresh = useCallback(() => {
    return api.listBuilds().then(({ builds, clockOffsetMs }) => {
      setHistory(builds)
      setClockOffsetMs(clockOffsetMs)
      return builds
    }).catch(() => [] as HistoryItem[])
  }, [])

  // Load history on mount, and auto-select the newest build so the panel isn't
  // empty on first visit / after a refresh (history persists on the server).
  useEffect(() => {
    refresh().then((builds) => {
      setSelectedId((cur) => cur ?? (builds.length > 0 ? builds[0].id : null))
    })
  }, [refresh])

  // When a new compose starts (active buildId changes), select it and refresh.
  useEffect(() => {
    if (buildId) {
      setSelectedId(buildId)
      refresh()
    }
  }, [buildId, refresh])

  // Poll while any build is still in flight so the sidebar reflects live status.
  // 'cancelling' counts: the row's status changes again when teardown finishes.
  const anyActive = history.some((h) => isActiveStatus(h.status))
  useEffect(() => {
    if (!anyActive) return
    const t = setInterval(refresh, 3000)
    return () => clearInterval(t)
  }, [anyActive, refresh])

  // The active build's status drives the nav indicator; a past build's status
  // must not clobber it. Also refresh history whenever the active build reaches a
  // terminal state, so its sidebar row stops showing the in-flight status.
  const handleStatusChange = (s: BuildStatus) => {
    if (selectedId === buildId) onStatusChange(s)
    if (!isActiveStatus(s) && s !== 'idle') refresh()
  }

  // Whether the selected build should stream live rather than read a log file.
  //
  // This used to be keyed on identity with the app's current build, which was
  // sound when only one build could run: "the active build" and "the running
  // build" were the same thing. With farm dispatch several run at once, so
  // selecting any but the newest fell through to the history path and read a
  // log file that a running build has not written yet -- "No log available for
  // this compose" on a build that was streaming fine.
  //
  // Status decides it now. Identity stays as a fallback because history is
  // polled every 3s, so a just-started build may not be in it yet.
  const selectedItem = history.find((h) => h.id === selectedId)
  const selectedIsLive =
    selectedId === buildId || (selectedItem ? isActiveStatus(selectedItem.status) : false)

  return (
    <div className="mx-auto max-w-screen-2xl px-10 py-8">
      <h1 className="mb-4 text-2xl font-bold text-[#00285a]">Compose Image</h1>
      {selectedId ? (
        <div className="flex gap-4">
          <HistorySidebar
            items={history}
            selectedId={selectedId}
            onSelect={setSelectedId}
            clockOffsetMs={clockOffsetMs}
          />
          <div className="min-w-0 flex-1">
            <BuildView
              key={selectedId}
              buildId={selectedId}
              onRetry={onRetry}
              retrying={retrying}
              retryError={retryError}
              onStatusChange={handleStatusChange}
              isActive={selectedIsLive}
            />
          </div>
        </div>
      ) : (
        <div className="rounded-md border border-dashed border-slate-300 p-8 text-center text-sm text-slate-500">
          No compose started yet. Choose a configuration on the Basic tab and click
          <span className="font-semibold"> Compose Image</span>.
        </div>
      )}
    </div>
  )
}
