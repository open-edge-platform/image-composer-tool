// Typed API client for the ICT web UI backend.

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
} from './types'
import { authHeaders } from './auth'

const BASE = '/api/v1'
// Names per lookupPackages request: well under both the server's cap (1000)
// and common URL-length limits, at a typical package name's length.
const LOOKUP_BATCH = 200

async function jsonFetch<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await jsonFetchRaw(path, init)
  return res.json() as Promise<T>
}

// jsonFetchRaw is jsonFetch but returns the raw Response so callers can inspect headers.
async function jsonFetchRaw(path: string, init?: RequestInit): Promise<Response> {
  const res = await fetch(BASE + path, {
    ...init,
    headers: { 'Content-Type': 'application/json', ...authHeaders(), ...(init?.headers || {}) },
  })
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`
    try {
      const body = await res.json()
      if (body?.error?.message) msg = body.error.message
    } catch {
      /* ignore */
    }
    throw new Error(msg)
  }
  return res
}

export const api = {
  getManifest: () => jsonFetch<Manifest>('/manifest'),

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
  listBuilds: async (): Promise<{ builds: HistoryItem[]; clockOffsetMs: number }> => {
    const res = await jsonFetchRaw('/builds')
    const body = (await res.json()) as { builds: HistoryItem[]; serverTime?: string }
    const bodyServerNow = body.serverTime ? new Date(body.serverTime).getTime() : NaN
    const dateHeader = res.headers.get('Date')
    const headerServerNow = dateHeader ? new Date(dateHeader).getTime() : NaN
    const serverNow = Number.isFinite(bodyServerNow) ? bodyServerNow : headerServerNow
    const clockOffsetMs = Number.isFinite(serverNow) ? serverNow - Date.now() : 0
    return { builds: body.builds, clockOffsetMs }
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

  // Download URL for the exact template that was built.
  templateUrl: (buildId: string) => `${BASE}/builds/${buildId}/template`,

  // Download URL for the persisted compose log (available after completion).
  logFileUrl: (buildId: string) => `${BASE}/builds/${buildId}/logfile`,

  // Fetch the persisted compose log as text (for displaying past builds' logs).
  logFileText: (buildId: string) =>
    fetch(`${BASE}/builds/${buildId}/logfile`, { headers: authHeaders() }).then((r) =>
      r.ok ? r.text() : Promise.reject(new Error(`${r.status}`)),
    ),

  // Download a build file by its link (href). A browser download cannot send
  // the Authorization header, so trade it for a single-use ticket for this one
  // path, then let the browser stream the file to disk.
  downloadFile: async (href: string, filename: string) => {
    const { ticket } = await jsonFetch<{ ticket: string }>('/download-tickets', {
      method: 'POST',
      body: JSON.stringify({ path: decodeURIComponent(href) }),
    })
    const a = document.createElement('a')
    a.href = `${href}?ticket=${encodeURIComponent(ticket)}`
    a.download = filename
    document.body.appendChild(a)
    a.click()
    a.remove()
  },
}
