// Typed API client for the ICT web UI backend.

import { getIdToken, renewIdToken } from '../auth/msal'
import type {
  Manifest,
  ComposeRequest,
  ComposeResponse,
  ValidationResponse,
  PackageRepoList,
  PackageSearchResults,
  EdgePack,
  BuildAccepted,
  BuildDetails,
  CancelAccepted,
  HistoryItem,
  Artifact,
  VersionInfo,
} from './types'

const BASE = '/api/v1'
// Names per lookupPackages request: well under both the server's cap (1000)
// and common URL-length limits, at a typical package name's length.
const LOOKUP_BATCH = 200

// CurrentUser is what GET /me reports. ssoEnabled comes from the server rather
// than the bundle, so the UI can say plainly when sign-in is bypassed instead of
// presenting a development identity as a real one.
export type CurrentUser = {
  owner: string
  idsid: string
  displayName: string
  email: string
  ssoEnabled: boolean
}

// ApiError is a failed API call. The message is what the server said (or the
// HTTP status line), exactly as before; status and code let a caller tell a
// refused credential from any other failure without matching on the text.
export class ApiError extends Error {
  readonly status: number
  readonly code: string | undefined

  constructor(status: number, message: string, code?: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

// isUnauthenticated reports whether err is the server refusing the caller's
// credential, which by then has already been renewed and retried once.
export function isUnauthenticated(err: unknown): boolean {
  return err instanceof ApiError && err.status === 401
}

async function jsonFetch<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await jsonFetchRaw(path, init)
  return res.json() as Promise<T>
}

// authFetch is fetch with the caller's bearer token attached. Every request to
// the API has to come through here: once sign-in is enabled the server answers
// a bare fetch() with 401, whatever the path.
//
// A 401 for a token we sent is retried once with a renewed token, since the token
// can expire in flight or by a clock that disagrees with ours. The server refuses
// a credential before any handler runs, so sending the request again (a POST
// included) cannot repeat a side effect.
async function authFetch(path: string, init?: RequestInit): Promise<Response> {
  const send = (token: string | null) =>
    fetch(BASE + path, {
      ...init,
      headers: {
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
        ...(init?.headers || {}),
      },
    })

  const token = await getIdToken()
  const res = await send(token)
  if (res.status !== 401 || !token) return res

  // A renewal that fails leaves the 401 standing, so the caller still sees a
  // refused credential rather than an unrelated error.
  const renewed = await renewIdToken(token).catch(() => null)
  if (!renewed || renewed === token) return res
  void res.body?.cancel().catch(() => {})
  return send(renewed)
}

// jsonFetchRaw is jsonFetch but returns the raw Response so callers can inspect headers.
async function jsonFetchRaw(path: string, init?: RequestInit): Promise<Response> {
  const res = await authFetch(path, {
    ...init,
    headers: { 'Content-Type': 'application/json', ...(init?.headers || {}) },
  })
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`
    let code: string | undefined
    try {
      const body = await res.json()
      if (body?.error?.message) msg = body.error.message
      if (typeof body?.error?.code === 'string') code = body.error.code
    } catch {
      /* ignore */
    }
    throw new ApiError(res.status, msg, code)
  }
  return res
}

export const api = {
  getManifest: () => jsonFetch<Manifest>('/manifest'),

  // Who the server thinks is calling. Also the cheapest check that the token the
  // browser holds is one this server actually accepts.
  me: () => jsonFetch<CurrentUser>('/me'),

  getVersion: () => jsonFetch<VersionInfo>('/version'),

  compose: (req: ComposeRequest) =>
    jsonFetch<ComposeResponse>('/templates/compose', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  // Validate an edited template's YAML. A failed validation is a successful 200
  // call — inspect `valid` and the per-field `errors`/`warnings`. Backend returns
  // 501 until PR 2 lands the real field-level validation.
  validateTemplate: (yaml: string) =>
    jsonFetch<ValidationResponse>('/templates/validate', {
      method: 'POST',
      body: JSON.stringify({ yaml }),
    }),

  // Package repositories the Advanced tab can enable/disable, optionally filtered
  // by target OS.
  listPackageRepos: (os?: string) =>
    jsonFetch<PackageRepoList>(
      '/package-repos' + (os ? `?os=${encodeURIComponent(os)}` : ''),
    ),

  // The Edge Pack capability grouping for a target: which domains it publishes,
  // and which packages each contains. Unlike listPackageRepos, an `os` the
  // manifest doesn't offer is a 404 rather than an empty result — there is one
  // pack, so there's no empty collection to stand in for "unknown target".
  getEdgePack: (os: string) =>
    jsonFetch<EdgePack>('/edge-pack?os=' + encodeURIComponent(os)),

  // Search (or browse, when `q` is omitted) packages available for a target.
  // `repos` filters by repository IDs; `offset`/`limit` page a browse.
  // `curated` narrows a browse to each matched repo's hand-picked "frequently
  // used" packages — a repo with none defined then contributes nothing.
  searchPackages: (params: {
    q?: string
    os: string
    repos?: string[]
    limit?: number
    offset?: number
    curated?: boolean
  }) => {
    const qs = new URLSearchParams()
    if (params.q) qs.set('q', params.q)
    qs.set('os', params.os)
    if (params.repos) for (const r of params.repos) qs.append('repos', r)
    if (params.limit != null) qs.set('limit', String(params.limit))
    if (params.offset != null) qs.set('offset', String(params.offset))
    if (params.curated) qs.set('curated', 'true')
    return jsonFetch<PackageSearchResults>(`/packages/search?${qs.toString()}`)
  },

  // Exactly these package names in the given repos, one entry per name some
  // repo publishes (with every version found), in as few requests as the URL
  // length allows rather than one search per name. Names no repo publishes
  // are simply absent, and `unavailableRepos` lists any repo whose index the
  // server couldn't read. The client-side name check also keeps the answer
  // right against an older backend that ignores `names` and browses instead.
  lookupPackages: async (params: { os: string; repos: string[]; names: string[] }) => {
    const unique = [...new Set(params.names)]
    const batches: string[][] = []
    for (let i = 0; i < unique.length; i += LOOKUP_BATCH) batches.push(unique.slice(i, i + LOOKUP_BATCH))
    const results = await Promise.all(
      batches.map((names) => {
        const qs = new URLSearchParams()
        qs.set('os', params.os)
        for (const r of params.repos) qs.append('repos', r)
        for (const n of names) qs.append('names', n)
        return jsonFetch<PackageSearchResults>(`/packages/search?${qs.toString()}`)
      }),
    )
    const wanted = new Set(unique)
    return {
      packages: results.flatMap((r) => r.packages).filter((p) => wanted.has(p.name)),
      // Repos the server couldn't read in any batch: their packages may be
      // missing, so a caller acting on "newest" must treat this as partial.
      unavailableRepos: [...new Set(results.flatMap((r) => r.unavailableRepos ?? []))].sort(),
    }
  },

  // SSE URL for a cross-repository search. Each repository's matches arrive as
  // they land rather than after the slowest one, so one unreachable mirror
  // can't hold up results already gathered from the rest. Not paginated:
  // `limit` caps each repository, and merging/ranking is the caller's job —
  // use searchPackages when paging one known repository.
  searchStreamUrl: (params: { q?: string; os: string; repos?: string[]; limit?: number }) => {
    const qs = new URLSearchParams()
    if (params.q) qs.set('q', params.q)
    qs.set('os', params.os)
    if (params.repos) for (const r of params.repos) qs.append('repos', r)
    if (params.limit != null) qs.set('limit', String(params.limit))
    return `${BASE}/packages/search/stream?${qs.toString()}`
  },

  // oepInstallerToken is a GitHub token for this build only. It is sent beside
  // the selection, never inside it: the server stores the selection for retry.
  startBuild: (req: ComposeRequest, oepInstallerToken?: string) =>
    jsonFetch<BuildAccepted>('/builds', {
      method: 'POST',
      body: JSON.stringify(oepInstallerToken ? { compose: req, oepInstallerToken } : { compose: req }),
    }),

  // Compose history, newest-first (merges live builds + on-disk meta records).
  // Also returns the server↔browser clock offset for correcting elapsed-time labels.
  // Prefer serverTime from body (works through proxies/CORS); fall back to Date header.
  listBuilds: async (): Promise<{
    builds: HistoryItem[]
    clockOffsetMs: number
    // How many builds the server will run at once: one when they run on its own
    // machine, higher when dispatched to a farm.
    maxConcurrent?: number
  }> => {
    const res = await jsonFetchRaw('/builds')
    const body = (await res.json()) as {
      builds: HistoryItem[]
      serverTime?: string
      maxConcurrent?: number
    }
    const bodyServerNow = body.serverTime ? new Date(body.serverTime).getTime() : NaN
    const dateHeader = res.headers.get('Date')
    const headerServerNow = dateHeader ? new Date(dateHeader).getTime() : NaN
    const serverNow = Number.isFinite(bodyServerNow) ? bodyServerNow : headerServerNow
    const clockOffsetMs = Number.isFinite(serverNow) ? serverNow - Date.now() : 0
    return { builds: body.builds, clockOffsetMs, maxConcurrent: body.maxConcurrent }
  },

  // Cancel an in-flight build. Returns 202 with the cancelling status; the
  // terminal state (cancelled/failed) then arrives over SSE. 409 if the build is
  // not running (already finished, or a cancel is already in flight). A 202 whose
  // body carries `residual` means the cancel was accepted but the signal could
  // not be delivered — the caller must surface that, since no terminal SSE event
  // may follow.
  cancelBuild: (buildId: string) =>
    jsonFetch<CancelAccepted>(`/builds/${buildId}/cancel`, {
      method: 'POST',
    }),

  // Starts a fresh build from exactly what the named build was resolved from —
  // credentials, added users, and every other override included — so a retry
  // after a failure unrelated to the configuration (a transient package-repo
  // timeout, say) doesn't need the caller to resupply a login it already
  // satisfied once. Rejects with 400 for a build that predates retry support
  // (an older history record with no retry data to resubmit).
  retryBuild: (buildId: string) =>
    jsonFetch<BuildAccepted>(`/builds/${buildId}/retry`, {
      method: 'POST',
    }),

  // Build command + resolved paths for the troubleshoot panel.
  buildDetails: (buildId: string) =>
    jsonFetch<BuildDetails>(`/builds/${buildId}/details`),

  // Output artifacts for a build (used for history builds not streaming logs).
  buildArtifacts: (buildId: string) =>
    jsonFetch<{ artifacts: Artifact[] }>(`/builds/${buildId}/artifacts`).then(
      (r) => r.artifacts,
    ),

  // SSE log stream URL for a build.
  logsUrl: (buildId: string) => `${BASE}/builds/${buildId}/logs`,

  // Save the exact template that was built.
  downloadTemplate: (buildId: string, filename: string) =>
    downloadFile(`/builds/${buildId}/template`, filename),

  // Save the persisted compose log (available after completion).
  downloadLogFile: (buildId: string) =>
    downloadFile(`/builds/${buildId}/logfile`, `compose-${buildId}.log`),

  // Fetch the persisted compose log as text (for displaying past builds' logs).
  // Rejects with the status when there is none, so the caller can tell "no log"
  // from an empty one.
  logFileText: async (buildId: string) => {
    const res = await authFetch(`/builds/${buildId}/logfile`)
    if (!res.ok) throw new Error(`${res.status}`)
    return res.text()
  },
}

// downloadFile saves a server file under the given name. A plain <a download>
// sends no Authorization header, so with sign-in enabled it lands on the 401
// page instead of the file; fetching with the token and handing the browser a
// Blob is the only way to keep the credential in the header. The whole file
// passes through memory, so this is for the small text files (log, template),
// not for images.
async function downloadFile(path: string, filename: string): Promise<void> {
  const res = await authFetch(path)
  if (!res.ok) throw new Error(`${res.status} ${res.statusText}`)
  const url = URL.createObjectURL(await res.blob())
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  // Revoke after the click has been dispatched; some browsers still read the
  // URL a moment after the event returns.
  setTimeout(() => URL.revokeObjectURL(url), 10_000)
}
