import { useEffect, useRef, useState } from 'react'
import { api } from '../api/client'
import type {
  Artifact,
  BuildDetails,
  BuildStatus,
  ResidualIssue,
} from '../api/types'
import { artifactKindLabel } from '../api/types'
import { AdvancedChangesCard } from './AdvancedChangesCard'
import { labelFor, useStore } from '../store'
import { BuildProgress, PHASE_DONE, PHASE_INITIAL } from './BuildProgress'
import { useServerInfo } from '../lib/serverInfo'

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
  // downloadable log file + artifacts instead of a live log text area.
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

export function BuildView({
  buildId,
  onRetry,
  retrying,
  retryError,
  onStatusChange,
  isActive,
}: BuildViewProps) {
  const manifest = useStore((s) => s.manifest)
  const serverInfo = useServerInfo()
  // An executor that reports its own phases starts at its first one; the local
  // path starts at the first log-derived phase.
  const executorPhases = serverInfo?.executor.phases
  const initialPhase = executorPhases?.[0]?.id ?? PHASE_INITIAL
  const [logs, setLogs] = useState<string[]>([])
  const [status, setStatus] = useState<Status>(isActive ? 'running' : 'loading')
  const [artifacts, setArtifacts] = useState<Artifact[]>([])
  const [errorMsg, setErrorMsg] = useState<string>('')
  const [residual, setResidual] = useState<ResidualIssue | null>(null)
  const [cancelError, setCancelError] = useState<string>('')
  const [details, setDetails] = useState<BuildDetails | null>(null)
  const [detailsOpen, setDetailsOpen] = useState(false)
  const [phase, setPhase] = useState<string>(initialPhase)
  const [install, setInstall] = useState<{ done: number; total: number }>({ done: 0, total: 0 })
  const logRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    setLogs([])
    setStatus(isActive ? 'running' : 'loading')
    setArtifacts([])
    setErrorMsg('')
    setResidual(null)
    setCancelError('')
    setDetails(null)
    setDetailsOpen(false)
    setPhase(isActive ? initialPhase : PHASE_DONE)
    setInstall({ done: 0, total: 0 })

    // Fetch the configuration summary and the template name for the details
    // panel. Best-effort: a failure here shouldn't disrupt the log stream.
    api.buildDetails(buildId).then(setDetails).catch(() => {})

    // A history build (not active) doesn't stream logs — pull its final status,
    // artifacts, and persisted log text from the disk-backed endpoints instead.
    if (!isActive) {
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
          // Cleaned here rather than at render, same as the streaming path.
          if (logText) setLogs(logText.split('\n').map(cleanLine).filter((l) => l !== ''))
        })
        .catch(() => setStatus('failed'))
      return
    }

    let es: EventSource | null = null
    let closed = false // set on unmount so a reconnect isn't scheduled after teardown

    // Buffer arrivals and hand them to React a burst at a time. Lines are
    // cleaned on the way in, so the render path never re-runs cleanLine over
    // output that is already on screen.
    let pending: string[] = []
    let flushTimer: ReturnType<typeof setTimeout> | null = null
    const flushLogs = () => {
      if (flushTimer !== null) {
        clearTimeout(flushTimer)
        flushTimer = null
      }
      if (pending.length === 0) return
      const batch = pending
      pending = []
      setLogs((prev) => [...prev, ...batch])
    }

    // Re-read the build's details on every terminal outcome: this refresh is
    // what makes the log-file link appear once the build concludes.
    const refreshDetails = () => {
      api.buildDetails(buildId).then(setDetails).catch(() => {})
    }

    const finishSuccess = () => {
      setStatus('success')
      setPhase(PHASE_DONE)
      onStatusChange('success')
      // Refresh details/artifacts so the log-file link + artifact list appear.
      refreshDetails()
      api.buildArtifacts(buildId).then(setArtifacts).catch(() => {})
    }
    const finishFailed = (msg?: string, arts?: Artifact[], res?: ResidualIssue) => {
      setStatus('failed')
      if (msg) setErrorMsg(msg)
      if (arts && arts.length > 0) setArtifacts(arts)
      if (res) setResidual(res)
      onStatusChange('failed')
      refreshDetails()
    }
    // Report 'cancelled' rather than 'idle': the parent needs the real terminal
    // state to refresh the history row and to show the cancelled nav indicator.
    // Composing is re-enabled because 'cancelled' is not an active status.
    const finishCancelled = (arts?: Artifact[], res?: ResidualIssue) => {
      setStatus('cancelled')
      if (arts && arts.length > 0) setArtifacts(arts)
      if (res) setResidual(res)
      onStatusChange('cancelled')
      refreshDetails()
    }

    const connect = () => {
      if (closed) return
      es = new EventSource(api.logsUrl(buildId))

      // A reconnect replays the full buffered log, so reset to avoid duplicates.
      setLogs([])
      pending = []

      es.addEventListener('log', (e) => {
        const { message } = JSON.parse((e as MessageEvent).data)
        const clean = cleanLine(message)
        if (clean === '') return // was pure ANSI/empty; never rendered anyway
        pending.push(clean)
        if (flushTimer === null) flushTimer = setTimeout(flushLogs, LOG_FLUSH_MS)
      })
      es.addEventListener('phase', (e) => {
        const data = JSON.parse((e as MessageEvent).data)
        // PHASE_DONE is owned by the terminal complete/error handlers; honouring
        // it from the stream would light the whole stepper green while the badge
        // still says "Composing...".
        if (data.phase && data.phase !== PHASE_DONE) setPhase(data.phase)
        setInstall({ done: data.installDone ?? 0, total: data.installTotal ?? 0 })
      })
      es.addEventListener('complete', (e) => {
        const data = JSON.parse((e as MessageEvent).data)
        es?.close()
        flushLogs() // the tail still buffered when the build concluded
        if (data.status === 'cancelled') {
          finishCancelled(data.artifacts, data.residual)
        } else {
          setArtifacts(data.artifacts ?? [])
          finishSuccess()
        }
      })
      es.addEventListener('error', (e) => {
        const raw = (e as MessageEvent).data
        es?.close()
        flushLogs() // the tail still buffered when the stream broke/failed
        if (raw) {
          // Server-sent terminal error: the build genuinely failed/cancelled. It
          // carries any partial artifacts and a residual-teardown warning too.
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
          return
        }
        // No data → the connection dropped (e.g. proxy/idle timeout on a long
        // build), NOT necessarily a failure. Reconcile against the server's
        // authoritative status instead of leaving the indicator stuck.
        api
          .buildDetails(buildId)
          .then((d) => {
            if (d.status === 'success') finishSuccess()
            else if (d.status === 'failed') finishFailed(d.errMsg, d.artifacts, d.residual)
            else if (d.status === 'cancelled') finishCancelled(d.artifacts, d.residual)
            else if (!closed) setTimeout(connect, 1000) // still running → reconnect
          })
          .catch(() => finishFailed())
      })
    }

    connect()

    return () => {
      closed = true
      es?.close()
      if (flushTimer !== null) clearTimeout(flushTimer)
    }
  }, [buildId, isActive])

  // Auto-scroll to the newest log line.
  useEffect(() => {
    logRef.current?.scrollTo(0, logRef.current.scrollHeight)
  }, [logs])

  const copyLogs = () => navigator.clipboard.writeText(logs.join('\n'))

  // Only the tail of a long log is kept in the DOM. Keys stay absolute to the
  // full log rather than relative to the window, so appending a burst adds and
  // drops rows at the window's edges instead of rewriting every row in place.
  // Copy and the log-file download still carry the whole thing.
  const hiddenLogCount = Math.max(0, logs.length - LOG_RENDER_LIMIT)
  const visibleLogs = hiddenLogCount > 0 ? logs.slice(hiddenLogCount) : logs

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
        {isActive && (status === 'not-started' || status === 'running' || status === 'cancelling') && (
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
      {isActive && (
        <BuildProgress
          phase={phase}
          install={install}
          failed={status === 'failed' || status === 'cancelled'}
          phases={executorPhases}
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

      {/* Collapsible panel describing what was composed: the cascade selection,
          the resolved image configuration, and the template the build ran
          against (downloadable). Collapsed by default so it doesn't compete with
          the log for space. The template is not a build output, so it lives
          here rather than in the artifacts table below. Every build has one, so
          the panel is offered even for a YAML-submitted build with no summary. */}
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

              {/* Template — served by its own endpoint because it lives outside
                  the work dir, the only tree the by-name artifact download
                  resolves a path in. */}
              {details.template && (
                <div className="flex items-center gap-2">
                  <span className="font-semibold text-slate-600">Template</span>
                  <span className="font-mono text-slate-700">{details.template}</span>
                  <a
                    className="rounded p-1 text-slate-500 hover:bg-slate-200 hover:text-slate-700"
                    href={api.templateUrl(buildId)}
                    download={details.template}
                    title="Download template"
                  >
                    <DownloadIcon className="h-4 w-4" />
                  </a>
                </div>
              )}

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
              (details.hasLogFile). Otherwise the link would 404 for an active
              compose or a history build with no saved log. */}
          {details?.hasLogFile && (
            <a
              className="rounded-md border border-slate-300 bg-white p-1.5 text-slate-600 shadow-sm hover:bg-slate-100 hover:text-slate-900"
              href={api.logFileUrl(buildId)}
              download={`compose-${buildId}.log`}
              title="Download logs as a file"
            >
              <DownloadIcon className="h-4 w-4" />
            </a>
          )}
        </div>
        <div
          ref={logRef}
          className="h-[32rem] overflow-auto rounded-md bg-[#00285a] p-3 font-mono text-xs leading-relaxed text-slate-100"
        >
          {status === 'loading' && <div className="text-slate-400">Loading log…</div>}
          {status !== 'loading' && logs.length === 0 && (
            <div className="text-slate-400">
              {isActive ? 'Waiting for compose output…' : 'No log available for this compose.'}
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

      {artifacts.length > 0 && (
        <div className="mt-4">
          <h3 className="mb-2 text-sm font-semibold text-[#00285a]">
            {status === 'failed' || status === 'cancelled' ? 'Partial artifacts' : 'Artifacts'}
          </h3>
          {(status === 'failed' || status === 'cancelled') && (
            <p className="mb-2 text-xs text-slate-500">
              These outputs were left on disk when the compose stopped early — they
              are incomplete. Click a name to download it, or hover over it to see
              where it is on disk.
            </p>
          )}
          <table className="w-full border-collapse text-sm">
            <thead>
              <tr className="bg-[#e6f2fa] text-left">
                <th className="px-3 py-2">Artifact</th>
                {/* Indented by the width of each link's download tile plus the
                    gap after it, so the heading sits over the file names. */}
                <th className="py-2 pr-3 pl-13">Name</th>
                <th className="px-3 py-2">Size</th>
              </tr>
            </thead>
            <tbody>
              {artifacts.map((a) => (
                <tr key={a.url ?? a.path ?? a.name} className="border-b border-slate-200">
                  <td className="px-3 py-2 whitespace-nowrap font-medium text-slate-700">{artifactKindLabel(a.type)}</td>
                  <td className="px-3 py-2">
                    {/* The name is the download link. The tile marks it as one at
                        a glance, with no underline running under a long file
                        name; hovering either part fills the tile and underlines
                        the name. The on-disk path is in the tooltip. An artifact
                        a remote build service published elsewhere opens there. */}
                    <a
                      className="group inline-flex max-w-full items-center gap-3 rounded-md font-medium text-[#0071c5] transition-colors outline-none hover:text-[#00285a] focus-visible:ring-2 focus-visible:ring-[#0071c5] focus-visible:ring-offset-2"
                      title={
                        a.url
                          ? `Open ${a.name} where the build service published it\n${a.url}`
                          : a.path
                            ? `Download ${a.name}\nOn disk: ${a.path}`
                            : `Download ${a.name}`
                      }
                      href={a.url ?? `/api/v1/builds/${buildId}/artifacts/${encodeURIComponent(a.name)}`}
                      download={a.url ? undefined : a.name}
                      target={a.url ? '_blank' : undefined}
                      rel={a.url ? 'noopener noreferrer' : undefined}
                    >
                      <span
                        aria-hidden="true"
                        className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg bg-[#e6f2fa] text-[#0071c5] transition-colors group-hover:bg-[#0071c5] group-hover:text-white group-active:bg-[#005a9e]"
                      >
                        <DownloadIcon className="h-4 w-4" />
                      </span>
                      <span className="min-w-0 decoration-[#00285a]/40 underline-offset-[3px] [overflow-wrap:anywhere] group-hover:underline">
                        {a.name}
                      </span>
                    </a>
                  </td>
                  <td className="px-3 py-2 whitespace-nowrap text-slate-600">{a.size || '—'}</td>
                </tr>
              ))}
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

function CopyIcon({ className }: { className?: string }) {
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
    preparing: 'the Preparing stage',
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
