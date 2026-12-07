import { useEffect, useRef, useState } from 'react'
import { api, ApiError } from '../api/client'
import { openEventStream, type EventStream } from '../api/sse'
import type {
  Artifact,
  BuildDetails,
  BuildStatus,
  ResidualIssue,
} from '../api/types'
import { BuildProgress } from './BuildProgress'
import { displayName, isRemote, pickDeliverables } from '../lib/artifacts'
import { AdvancedChangesCard } from './AdvancedChangesCard'
import { labelFor, useStore } from '../store'

interface BuildViewProps {
  buildId: string
  // Resubmits this build's own resolved request (credentials, added users, and
  // every other override included) via POST /builds/{id}/retry.
  onRetry: (buildId: string) => Promise<void>
  retrying: boolean
  // Why the last retry failed (owned by App, which issues the start), or null.
  retryError: string | null
  onStatusChange: (s: BuildStatus) => void
  // The active build streams live logs. A history build (isActive=false) shows a
  // downloadable log file + artifacts instead of a live log text area. Read when
  // the view opens; a later change only ever promotes the view to streaming.
  isActive: boolean
}

// Full build lifecycle as rendered here: the server's six states plus "loading",
// a transient while a history build's persisted data is fetched.
type Status =
  | 'loading'
  | 'not-started'
  | 'running'
  | 'cancelling'
  | 'cancelled'
  | 'success'
  | 'failed'

// Package resolution emits log lines in bursts of several hundred a second, and
// the server buffers every one of them uncapped. Appending each arrival to state
// as it lands would re-clean, re-reconcile and re-scroll the whole list once per
// line — O(n) work per line over an unbounded n, which pegs the main thread hard
// enough that clicks elsewhere in the view (the artifact download button among
// them) never get dispatched while a compose is streaming. These two limits keep
// the cost per burst bounded instead.
export const LOG_FLUSH_MS = 100 // coalesce arrivals into ~10 state updates a second
export const LOG_RENDER_LIMIT = 5000 // most recent lines kept in the DOM

// Pause before reconnecting when a dropped stream's status check got no answer
// from the server: short at first, then backing off so a long outage is not
// polled every second.
const RETRY_MIN_MS = 2000
const RETRY_MAX_MS = 30_000

// The server sends a keep-alive every 15 s while a build is quiet, so a stream
// silent for three of those is a dead connection, not a quiet build.
const STREAM_IDLE_MS = 45_000

export function BuildView({
  buildId,
  onRetry,
  retrying,
  retryError,
  onStatusChange,
  isActive,
}: BuildViewProps) {
  const manifest = useStore((s) => s.manifest)
  const [logs, setLogs] = useState<string[]>([])
  const [status, setStatus] = useState<Status>(isActive ? 'running' : 'loading')
  const [artifacts, setArtifacts] = useState<Artifact[]>([])
  const [errorMsg, setErrorMsg] = useState<string>('')
  const [residual, setResidual] = useState<ResidualIssue | null>(null)
  const [cancelError, setCancelError] = useState<string>('')
  const [details, setDetails] = useState<BuildDetails | null>(null)
  const [detailsOpen, setDetailsOpen] = useState(false)
  const [phase, setPhase] = useState<string>('dispatching')
  const [install, setInstall] = useState<{ done: number; total: number }>({ done: 0, total: 0 })
  const logRef = useRef<HTMLDivElement>(null)
  // Incoming lines land here and are flushed into state on a timer. A farm build
  // emits thousands of lines and replays the whole backlog in one burst on
  // connect; one setState per line meant an array copy and a full re-render of
  // every line already on screen, which saturates the main thread and leaves the
  // log visibly frozen while cheaper events still get through.
  const pendingLogs = useRef<string[]>([])
  const flushTimer = useRef<ReturnType<typeof setTimeout> | null>(null)

  // Move buffered lines into state in one update. Called by the coalescing timer,
  // and directly when a build concludes so a tail inside the flush window is not
  // lost.
  const flushLogs = () => {
    if (flushTimer.current !== null) {
      clearTimeout(flushTimer.current)
      flushTimer.current = null
    }
    if (pendingLogs.current.length === 0) return
    const batch = pendingLogs.current
    pendingLogs.current = []
    setLogs((prev) => prev.concat(batch))
  }
  // Lines are cleaned once here, at ingest, rather than on every render. A line
  // that is nothing but escape codes is dropped.
  const queueLog = (line: string) => {
    const clean = cleanLine(line)
    if (clean === '') return
    pendingLogs.current.push(clean)
    if (flushTimer.current === null) flushTimer.current = setTimeout(flushLogs, LOG_FLUSH_MS)
  }

  // Whether this view streams. Decided when the build is opened and only ever
  // promoted to live, never demoted: the parent recomputes isActive from the
  // polled history, so it flips to false the moment the build finishes. Acting
  // on that tore down a stream that was about to deliver `complete` with the
  // artifacts, wiped the log, and re-read a file the server may not have
  // finished writing — the log "disappeared" at the end of every build. The
  // stream itself reports completion, so a live view can finish in place. The
  // view is keyed by build id, so a different build gets a fresh decision.
  const [live, setLive] = useState(isActive)
  useEffect(() => {
    if (isActive) setLive(true)
  }, [isActive])

  useEffect(() => {
    setLogs([])
    pendingLogs.current = []
    setStatus(live ? 'running' : 'loading')
    setArtifacts([])
    setErrorMsg('')
    setResidual(null)
    setCancelError('')
    setDetails(null)
    setDetailsOpen(false)
    setPhase(live ? 'preparing' : 'done')
    setInstall({ done: 0, total: 0 })

    // Fetch the command + resolved template paths for the troubleshoot panel.
    // Best-effort: a failure here shouldn't disrupt the log stream.
    api.buildDetails(buildId).then(setDetails).catch(() => {})

    let stream: EventStream | null = null
    let closed = false // set on unmount so a reconnect isn't scheduled after teardown

    const finishSuccess = () => {
      flushLogs()
      setStatus('success')
      setPhase('done')
      onStatusChange('success')
      // Refresh details/artifacts so the log-file link + artifact list appear.
      api.buildDetails(buildId).then(setDetails).catch(() => {})
      api.buildArtifacts(buildId).then(setArtifacts).catch(() => {})
    }
    const finishFailed = (msg?: string, arts?: Artifact[], res?: ResidualIssue) => {
      flushLogs()
      setStatus('failed')
      if (msg) setErrorMsg(msg)
      if (arts && arts.length > 0) setArtifacts(arts)
      if (res) setResidual(res)
      onStatusChange('failed')
    }
    // Report 'cancelled' rather than 'idle': the parent needs the real terminal
    // state to refresh the history row and to show the cancelled nav indicator.
    // Composing is re-enabled because 'cancelled' is not an active status.
    const finishCancelled = (arts?: Artifact[], res?: ResidualIssue) => {
      flushLogs()
      setStatus('cancelled')
      if (arts && arts.length > 0) setArtifacts(arts)
      if (res) setResidual(res)
      onStatusChange('cancelled')
    }

    // How long to wait before asking again when the server could not be asked.
    // Doubles up to RETRY_MAX_MS and resets once the stream delivers again.
    let retryDelay = RETRY_MIN_MS
    const retryLater = () => {
      if (closed) return
      setTimeout(connect, retryDelay)
      retryDelay = Math.min(retryDelay * 2, RETRY_MAX_MS)
    }

    const connect = () => {
      if (closed) return

      // A reconnect replays the full buffered log, so reset to avoid duplicates.
      setLogs([])
      pendingLogs.current = []

      // Terminal error sent by the server: the build genuinely failed or was
      // cancelled. It carries any partial artifacts and a residual-teardown
      // warning too.
      const serverError = (raw: string) => {
        stream?.close()
        try {
          const data = JSON.parse(raw)
          if (data.status === 'cancelled') {
            finishCancelled(data.artifacts, data.residual)
          } else {
            finishFailed(data.message, data.artifacts, data.residual)
          }
        } catch {
          finishFailed()
        }
      }

      stream = openEventStream(api.logsUrl(buildId), {
        onEvent: (event, raw) => {
          retryDelay = RETRY_MIN_MS
          switch (event) {
            case 'log':
              queueLog(JSON.parse(raw).message)
              break
            case 'phase': {
              const data = JSON.parse(raw)
              if (data.phase) setPhase(data.phase)
              setInstall({ done: data.installDone ?? 0, total: data.installTotal ?? 0 })
              break
            }
            case 'complete': {
              const data = JSON.parse(raw)
              stream?.close()
              if (data.status === 'cancelled') {
                finishCancelled(data.artifacts, data.residual)
              } else {
                setArtifacts(data.artifacts ?? [])
                finishSuccess()
              }
              break
            }
            case 'error':
              serverError(raw)
              break
          }
        },
        // Transport failure, not a build failure: the connection dropped (proxy
        // or idle timeout on a long build). Reconcile against the server's
        // authoritative status rather than leaving the indicator stuck.
        onError: () => reconcile(),
        // The stream closed without a terminal event: a proxy or a restarting
        // backend can end it cleanly mid-build. Reconcile the same way, or the
        // view stays on "Composing…" after the build has finished.
        onEnd: () => reconcile(),
      }, { idleTimeoutMs: STREAM_IDLE_MS })

      function reconcile() {
        stream?.close()
        api
          .buildDetails(buildId)
          .then((d) => {
            if (d.status === 'success') finishSuccess()
            else if (d.status === 'failed') finishFailed(d.errMsg, d.artifacts, d.residual)
            else if (d.status === 'cancelled') finishCancelled(d.artifacts, d.residual)
            else if (!closed) setTimeout(connect, 1000) // still running → reconnect
          })
          .catch((e) => {
            // Only the server's answer ends a live build. A check that never got
            // one says nothing about the build: the network still coming back
            // after sleep, a sign-in renewal that could not complete, a backend
            // restarting. So ask again later. A 404 is an answer: the server
            // does not know this build.
            if (e instanceof ApiError && e.status === 404) {
              finishFailed()
              return
            }
            retryLater()
          })
      }
    }

    // A history build (not live) doesn't stream logs — pull its final status,
    // artifacts, and persisted log text from the disk-backed endpoints instead.
    if (!live) {
      Promise.all([
        api.buildDetails(buildId),
        api.buildArtifacts(buildId),
        api.logFileText(buildId).catch(() => ''), // log file may not exist
      ])
        .then(([d, arts, logText]) => {
          setStatus((d.status as Status) ?? 'success')
          // A cancel that was never delivered leaves the build stuck in
          // 'cancelling' with the failure recorded as residue, so show the reason
          // for both terminal failures and that stalled state.
          if (d.status === 'failed' || d.status === 'cancelling') setErrorMsg(d.errMsg ?? '')
          if (d.residual) setResidual(d.residual)
          // Prefer the discovered artifact list; fall back to any partial outputs
          // recorded on the details (present after a fail/cancel).
          setArtifacts(arts.length > 0 ? arts : (d.artifacts ?? []))
          if (logText) {
            setLogs(logText.split('\n').map(cleanLine).filter((l) => l !== ''))
          } else if (!closed) {
            // No file yet. The server writes it a moment after it marks the build
            // finished, and the history poll can observe that gap; the log stream
            // still holds the lines and, for a finished build, replays them and
            // ends at once. A build reconstructed after a restart has neither,
            // and correctly shows no log.
            connect()
          }
        })
        .catch(() => setStatus('failed'))
    } else {
      connect()
    }

    return () => {
      closed = true
      stream?.close()
    }
  }, [buildId, live])

  // Auto-scroll to the newest log line.
  useEffect(() => {
    logRef.current?.scrollTo(0, logRef.current.scrollHeight)
  }, [logs])

  // Don't leave a pending flush to fire after the view is gone.
  useEffect(
    () => () => {
      if (flushTimer.current !== null) clearTimeout(flushTimer.current)
    },
    [],
  )

  // Only the tail of a long log is kept in the DOM. Keys stay absolute to the
  // full log rather than relative to the window, so appending a burst adds and
  // drops rows at the window's edges instead of rewriting every row in place.
  // Copy and the log-file download still carry the whole thing.
  const hiddenLogCount = Math.max(0, logs.length - LOG_RENDER_LIMIT)
  const visibleLogs = hiddenLogCount > 0 ? logs.slice(hiddenLogCount) : logs

  const copyLogs = () => navigator.clipboard.writeText(logs.join('\n'))

  // What to list under Artifacts: the image and its bill of materials. The
  // recorded list can be much wider (see lib/artifacts), and the same reduction
  // applies whether the list arrived over the stream or from a reopened build.
  const deliverables = pickDeliverables(artifacts, details?.summary?.imageType)

  // Request cancellation. Optimistically flip to the cancelling transient so the
  // button disables immediately; the terminal state (cancelled/failed) normally
  // arrives over SSE.
  //
  // Two failure shapes need distinct handling:
  //  - The request itself failed (network, 409): nothing was cancelled, so revert
  //    to running and let the user retry.
  //  - The request was accepted (202) but carries a residual: the signal could not
  //    be delivered, so the build stays in cancelling and no terminal event may
  //    ever arrive. Render the residue now — this is the cancellation-failure the
  //    user has to remediate by hand.
  const cancel = async () => {
    setCancelError('')
    setStatus('cancelling')
    onStatusChange('cancelling')
    try {
      const res = await api.cancelBuild(buildId)
      if (res.residual) setResidual(res.residual)
    } catch (err) {
      setCancelError(err instanceof Error ? err.message : 'cancel request failed')
      setStatus('running')
      onStatusChange('running')
    }
  }

  return (
    <div className="mt-6">
      <div className="mb-2 flex items-center gap-3">
        <h2 className="text-sm font-semibold text-[#00285a]">Compose Status</h2>
        <StatusBadge status={status} />
        {/* Cancel — available while the active build is in flight, including the
            pre-spawn window (the server queues the signal). Disabled during the
            cancelling transient (request in flight / awaiting teardown). */}
        {live && (status === 'not-started' || status === 'running' || status === 'cancelling') && (
          <button
            className="ml-auto rounded border border-red-400 px-3 py-1 text-xs font-medium text-red-600 hover:bg-red-50 disabled:cursor-not-allowed disabled:opacity-50"
            disabled={status === 'cancelling'}
            onClick={cancel}
          >
            {status === 'cancelling' ? 'Cancelling…' : '✕ Cancel compose'}
          </button>
        )}
        {(status === 'failed' || status === 'cancelled') && (
          <button
            className="ml-auto rounded border border-[#0071c5] px-3 py-1 text-xs font-medium text-[#0071c5] hover:bg-blue-50 disabled:cursor-not-allowed disabled:opacity-50"
            disabled={retrying}
            onClick={() => onRetry(buildId)}
          >
            {retrying ? 'Starting…' : '↺ Retry compose'}
          </button>
        )}
      </div>

      {cancelError && (
        <div className="mb-2 rounded bg-red-50 p-2 text-xs text-red-700">
          Cancel request failed: {cancelError}
        </div>
      )}

      {/* A retry that the server refused — most often 409 while the previous
          build is still tearing down. Without this the Retry button would look
          like it did nothing. */}
      {retryError && (
        <div className="mb-2 rounded bg-red-50 p-2 text-xs text-red-700">
          Could not start a new compose: {retryError}
        </div>
      )}

      {/* Phase stepper — shown for the active (streaming) build. History builds
          have no live phase data, so it's omitted there. The active stage is
          marked red on both failure and cancellation. */}
      {live && (
        <BuildProgress
          phase={phase}
          install={install}
          failed={status === 'failed' || status === 'cancelled'}
          startedAt={details?.createdAt ? Date.parse(details.createdAt) : undefined}
        />
      )}

      {status === 'not-started' && (
        <div className="mb-2 rounded bg-slate-100 p-2 text-xs text-slate-700">
          Starting compose — launching the build process.
        </div>
      )}

      {/* While cancelling, the normal message is "teardown in progress". If a
          residual is already recorded the signal never landed, so say that
          instead of implying an orderly cleanup is underway. */}
      {status === 'cancelling' && !residual && (
        <div className="mb-2 rounded bg-amber-50 p-2 text-xs text-amber-800">
          Cancelling compose — signalling the build to stop and clean up (unmounting,
          detaching loop devices). This may take a moment.
        </div>
      )}

      {status === 'failed' && errorMsg && (
        <div className="mb-2 rounded bg-red-50 p-2 text-xs text-red-700">
          Compose failed{failureStage(phase) ? ` at ${failureStage(phase)}` : ''}: {errorMsg}
        </div>
      )}

      {status === 'cancelled' && (
        <div className="mb-2 rounded bg-slate-100 p-2 text-xs text-slate-700">
          Compose cancelled. The build was stopped and its mounts/loop devices were
          torn down.
        </div>
      )}

      {/* Teardown-residue warning: distinguish a cancellation-failure (the signal
          didn't reach the build) from a cleanup-failure (ICT ran but left mounts /
          loop devices behind), with the detail needed to remediate by hand. */}
      {residual && (
        <div className="mb-2 rounded border border-red-300 bg-red-50 p-2 text-xs text-red-800">
          <p className="font-semibold">
            {residual.kind === 'cancellation-failure'
              ? 'Cancellation failure — the build could not be signalled to stop.'
              : 'Cleanup failure — teardown left resources behind.'}
          </p>
          <p className="mt-1">
            Manual remediation may be required. Check for leftover mounts and loop
            devices under the build work directory:
          </p>
          <pre className="mt-1 overflow-x-auto rounded bg-red-100 p-1.5 font-mono text-[11px]">
            {details?.workDir
              ? `mount | grep ${details.workDir}\nlosetup -l`
              : 'mount | grep webui-workspace/builds/<id>\nlosetup -l'}
          </pre>
          <pre className="mt-1 overflow-x-auto whitespace-pre-wrap break-all rounded bg-red-100 p-1.5 font-mono text-[11px]">
            {residual.detail}
          </pre>
        </div>
      )}

      {/* Collapsible troubleshoot panel: the resolved template (downloadable)
          and the per-build work/cache directories. Collapsed by default so it
          doesn't compete with the log for space. */}
      {details && (
        <div className="mb-2 rounded-md border border-slate-200 bg-slate-50">
          <button
            className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs font-semibold text-slate-600 hover:bg-slate-100"
            onClick={() => setDetailsOpen((o) => !o)}
            aria-expanded={detailsOpen}
          >
            <span className="text-slate-400">{detailsOpen ? '▼' : '▶'}</span>
            Compose details
            <span className="font-normal text-slate-400">— template, paths</span>
          </button>
          {detailsOpen && (
            <div className="space-y-4 border-t border-slate-200 px-3 py-3 text-xs">

              {/* Selection + image configuration summary */}
              {details.summary && (
                <div className="grid grid-cols-2 gap-3">
                  {/* Values use the manifest's display names (e.g. "PTL (Panther Lake)"),
                      matching the Basic/Advanced dropdowns, falling back to the raw id. */}
                  <div className="rounded bg-white p-3 shadow-sm">
                    <p className="mb-1.5 text-[10px] font-semibold uppercase tracking-wide text-slate-400">Basic Selection</p>
                    <table className="w-full">
                      <tbody>
                        {([
                          ['Use Case', labelFor(manifest?.verticals ?? [], details.summary.vertical)],
                          details.summary.sku ? ['SKU', labelFor(manifest?.skus ?? [], details.summary.sku)] : null,
                          ['Platform', labelFor(manifest?.platforms ?? [], details.summary.platform)],
                          ['OS', labelFor(manifest?.targets ?? [], details.summary.os)],
                          ['Image Type', details.summary.imageType.toUpperCase()],
                        ] as ([string, string] | null)[]).filter((r): r is [string, string] => r !== null).map(([k, v]) => (
                          <tr key={k}>
                            <td className="py-0.5 pr-3 font-semibold text-slate-500 w-24">{k}</td>
                            <td className="py-0.5 text-slate-700">{v}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                  <div className="rounded bg-white p-3 shadow-sm">
                    <p className="mb-1.5 text-[10px] font-semibold uppercase tracking-wide text-slate-400">Image Configuration</p>
                    <table className="w-full">
                      <tbody>
                        {([
                          ['Image', `${details.summary.imageName}${details.summary.imageVersion ? ` (v${details.summary.imageVersion})` : ''}`],
                          details.summary.baseImage ? ['Base Image', details.summary.baseImage] : null,
                          details.summary.description ? ['Description', details.summary.description] : null,
                          ['Architecture', details.summary.architecture],
                          details.summary.kernelVersion ? ['Kernel', details.summary.kernelVersion] : null,
                          ['Packages', `${details.summary.packageCount} packages`],
                          details.summary.diskSize ? ['Disk', `${details.summary.diskSize}${details.summary.partitionTable ? `, ${details.summary.partitionTable.toUpperCase()}` : ''}${details.summary.partitionCount ? `, ${details.summary.partitionCount} partitions` : ''}`] : null,
                          details.summary.hostname ? ['Hostname', details.summary.hostname] : null,
                        ] as ([string, string] | null)[]).filter((r): r is [string, string] => r !== null).map(([k, v]) => (
                          <tr key={k}>
                            <td className="py-0.5 pr-3 font-semibold text-slate-500 w-24">{k}</td>
                            <td className="py-0.5 text-slate-700">{v}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>
              )}

              {/* Template */}
              <div className="flex items-center gap-2">
                <span className="font-semibold text-slate-600">Template</span>
                <span className="font-mono text-slate-700">{details.template}</span>
                <button
                  className="rounded p-1 text-slate-500 hover:bg-slate-200 hover:text-slate-700"
                  onClick={() => void api.downloadTemplate(buildId, details.template).catch(() => {})}
                  title="Download template"
                >
                  <DownloadIcon className="h-4 w-4" />
                </button>
              </div>
              {/* Advanced-tab changes: the delta this build layered onto the
                  matched template. Collapsed by default; absent when the build
                  overrode nothing. */}
              {details.summary?.advanced && <AdvancedChangesCard changes={details.summary.advanced} defaultOpen />}

            </div>
          )}
        </div>
      )}

      {/* Log output — copy/download icons at the top-right corner (always
          visible). Streams live for the active build; shows persisted text for
          history. */}
      <div className="group relative">
        <div className="absolute right-5 top-2 z-10 flex gap-1 opacity-70 transition hover:opacity-100 group-hover:opacity-100">
          <button
            className="rounded-md border border-slate-300 bg-white p-1.5 text-slate-600 shadow-sm hover:bg-slate-100 hover:text-slate-900 disabled:opacity-40"
            disabled={logs.length === 0}
            onClick={copyLogs}
            title="Copy logs to clipboard"
          >
            <CopyIcon className="h-4 w-4" />
          </button>
          {/* The persisted log file is only written when a build finishes, so
              only offer the download once the server reports it exists on disk
              (details.hasLogFile). Otherwise the request would 404 for an active
              compose or a history build with no saved log. */}
          {details?.hasLogFile && (
            <button
              className="rounded-md border border-slate-300 bg-white p-1.5 text-slate-600 shadow-sm hover:bg-slate-100 hover:text-slate-900"
              onClick={() => void api.downloadLogFile(buildId).catch(() => {})}
              title="Download logs as a file"
            >
              <DownloadIcon className="h-4 w-4" />
            </button>
          )}
        </div>
        <div
          ref={logRef}
          className="h-[32rem] overflow-auto rounded-md bg-[#00285a] p-3 font-mono text-xs leading-relaxed text-slate-100"
        >
          {status === 'loading' && <div className="text-slate-400">Loading log…</div>}
          {status !== 'loading' && logs.length === 0 && (
            <div className="text-slate-400">
              {live ? 'Waiting for compose output…' : 'No log available for this compose.'}
            </div>
          )}
          {hiddenLogCount > 0 && (
            <div className="pb-2 text-slate-400">
              … {hiddenLogCount.toLocaleString()} earlier{' '}
              {hiddenLogCount === 1 ? 'line is' : 'lines are'} not shown — copy or
              download the log for the full output.
            </div>
          )}
          {visibleLogs.map((line, i) => (
            <div key={hiddenLogCount + i} className="whitespace-pre">
              {line}
            </div>
          ))}
        </div>
      </div>

      {deliverables.length > 0 && (
        <div className="mt-4">
          <h3 className="mb-2 text-sm font-semibold text-[#00285a]">
            {status === 'failed' || status === 'cancelled' ? 'Partial artifacts' : 'Artifacts'}
          </h3>
          {(status === 'failed' || status === 'cancelled') && (
            <p className="mb-2 text-xs text-slate-500">
              These outputs were left behind when the compose stopped early — they
              are incomplete. Click a name to download it.
            </p>
          )}
          <table className="w-full border-collapse text-sm">
            <thead>
              <tr className="bg-[#e6f2fa] text-left">
                <th className="px-3 py-2">Artifact</th>
                {/* Indented by the link's tile and gap (w-7 + gap-3 = 2.5rem) so
                    the heading lines up with the file names, not the tiles. */}
                <th className="py-2 pr-3 pl-13">Name</th>
                <th className="px-3 py-2">Size</th>
              </tr>
            </thead>
            <tbody>
              {deliverables.map(({ label, artifact: a }) => {
                const name = displayName(a.name)
                // A farm build's outputs live in Artifactory, which serves them
                // itself, so its link opens there in a new tab. Only a local
                // build's outputs are on this server's disk; the server looks
                // them up by the full recorded name, folder included.
                const link = isRemote(a)
                  ? { href: a.path, target: '_blank', rel: 'noopener noreferrer', title: `Download ${name} from Artifactory` }
                  : { href: `/api/v1/builds/${buildId}/artifacts/${encodeURIComponent(a.name)}`, download: name, title: `Download ${name}` }
                return (
                  <tr key={a.path} className="border-b border-slate-200">
                    <td className="px-3 py-2 whitespace-nowrap font-medium text-slate-700">{label}</td>
                    <td className="px-3 py-2">
                      {/* The tile marks the name as a download at a glance, with no
                          underline running under a long file name. Hovering
                          either part fills the tile and underlines the name. */}
                      <a
                        {...link}
                        className="group inline-flex max-w-full items-center gap-3 rounded-md font-medium text-[#0071c5] transition-colors outline-none hover:text-[#00285a] focus-visible:ring-2 focus-visible:ring-[#0071c5] focus-visible:ring-offset-2"
                      >
                        <span
                          aria-hidden="true"
                          className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg bg-[#e6f2fa] text-[#0071c5] transition-colors group-hover:bg-[#0071c5] group-hover:text-white group-active:bg-[#005a9e]"
                        >
                          <DownloadIcon className="h-4 w-4" />
                        </span>
                        <span className="min-w-0 decoration-[#00285a]/40 underline-offset-[3px] [overflow-wrap:anywhere] group-hover:underline">
                          {name}
                        </span>
                      </a>
                    </td>
                    <td className="px-3 py-2 whitespace-nowrap text-slate-600">{a.size || '—'}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function StatusBadge({ status }: { status: Status }) {
  const cls: Record<Status, string> = {
    loading: 'bg-slate-200 text-slate-600',
    'not-started': 'bg-slate-200 text-slate-600',
    running: 'bg-amber-100 text-amber-800',
    cancelling: 'bg-amber-100 text-amber-800',
    cancelled: 'bg-slate-200 text-slate-700',
    success: 'bg-green-100 text-green-800',
    failed: 'bg-red-100 text-red-800',
  }
  const label: Record<Status, string> = {
    loading: 'Loading…',
    'not-started': 'Starting…',
    running: 'Composing…',
    cancelling: 'Cancelling…',
    cancelled: '⊘ Cancelled',
    success: '✓ Completed',
    failed: '✗ Failed',
  }
  return <span className={`rounded px-2 py-0.5 text-xs font-medium ${cls[status]}`}>{label[status]}</span>
}

export function CopyIcon({ className }: { className?: string }) {
  return (
    <svg xmlns="http://www.w3.org/2000/svg" className={className ?? 'h-4 w-4'} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
      <rect x="9" y="9" width="13" height="13" rx="2" />
      <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
    </svg>
  )
}

function DownloadIcon({ className }: { className?: string }) {
  return (
    <svg xmlns="http://www.w3.org/2000/svg" className={className ?? 'h-4 w-4'} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
      <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
      <polyline points="7 10 12 15 17 10" />
      <line x1="12" y1="15" x2="12" y2="3" />
    </svg>
  )
}

// failureStage maps the last-known phase id to a human label so a failure can
// name the stage it stopped at (ICT provides the reason; this provides the
// stage). Returns '' for the terminal/unknown phases where a stage name adds
// nothing.
function failureStage(phase: string): string {
  const labels: Record<string, string> = {
    preparing: 'the Preparing Infra stage',
    packages: 'the package resolution/download stage',
    installing: 'the package install stage',
    generating: 'image generation',
  }
  return labels[phase] ?? ''
}

// Clean a raw log line for display:
// 1. Strip all ANSI/VT100 escape sequences (color, cursor movement, line-clear, etc.)
// 2. Handle carriage returns the way a terminal would — keep only what follows
//    the last \r, so progress-bar overwrites show their final state rather than
//    producing a blank line after the content.
function cleanLine(s: string): string {
  // eslint-disable-next-line no-control-regex
  const stripped = s.replace(/\x1b\[[0-9;]*[A-Za-z]/g, '').replace(/\x1b[^[]/g, '').replace(/\x1b/g, '')
  const cr = stripped.lastIndexOf('\r')
  return cr >= 0 ? stripped.slice(cr + 1) : stripped
}
