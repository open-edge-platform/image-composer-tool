import { useEffect, useMemo, useRef, useState } from 'react'
import { useStore, confirmRepoRelease, type AddedPackage } from '../store'
import { api } from '../api/client'
import type { PackageRepo, PackageSearchResult } from '../api/types'
import { PackageRow } from './PackageRow'
import { ensureBaseVersions, type BaseLock } from '../lib/baseLock'
import { buildResolution, type VersionResolver } from '../lib/useVersionResolver'
import {
  MAX_SELECTED_PACKAGES,
  pinSources,
  pinnedElsewhere,
  pinnedElsewhereLabel,
  pinnedElsewhereNotice,
  planTemplateUpdates,
} from '../lib/templateUpdates'

// Packages fetched per page when browsing the merged catalog (no query).
const PAGE_SIZE = 100

// Names the template pins that "Update to latest version" left alone, and why.
// resolvesElsewhereNotice says which unpinned template packages "Update to
// latest version" left alone because a build takes them from another
// repository: pinning them to the browsed repo's version would change that.
function resolvesElsewhereNotice(names: string[], repoLabelFor: (id: string) => string, from: Map<string, string>): string | null {
  if (names.length === 0) return null
  const more = names.length > 5 ? ` and ${names.length - 5} more` : ''
  const repos = [...new Set(names.map((n) => from.get(n) ?? ''))].filter(Boolean).map(repoLabelFor)
  const where = repos.length === 1 ? repos[0] : 'other repositories'
  return `Kept ${names.slice(0, 5).join(', ')}${more} unpinned: a build installs ${names.length === 1 ? 'it' : 'them'} from ${where}, not this repository.`
}

function unverifiableNotice(names: string[], repoLabel: string): string | null {
  if (names.length === 0) return null
  const more = names.length > 5 ? ` and ${names.length - 5} more` : ''
  return `Kept the template's own pinned version of ${names.slice(0, 5).join(', ')}${more}: ${repoLabel} doesn't publish that version, so it can't be told whether its newest one is newer or older.`
}

// Height cap for the package list. It tracks the viewport so the step's
// Back/Next row stays on screen: 37rem is roughly the page chrome above the
// list (header, stepper, search, tabs, repository toolbar, list controls) plus
// the nav row below it. The floor keeps several compact rows visible on short
// windows (the page scrolls instead); the ceiling stops very tall windows from
// stretching the list into a wall of rows.
const LIST_MAX_H = 'max-h-[clamp(240px,calc(100vh-37rem),680px)]'

interface PackageRepoBrowserProps {
  repos: PackageRepo[]
  os: string
  baseLock: BaseLock
  // Shared with the Changes rail and the search dropdown (lifted in
  // PackagesStep.tsx) so a floating pick resolves to the same version/repo
  // no matter which surface shows it.
  resolver: VersionResolver
  // Repos the matched template already draws a package from (currently just
  // Edge Pack's — see templateLockedRepos in lib/edgepack.ts). Treated the
  // same as a base repo: checked and unable to be unchecked.
  lockedRepoIds?: Set<string>
  // Author mode: the template is edited directly, so its own packages can be
  // removed (see PackageRow's removable).
  authoring?: boolean
}

const noLockedRepos = new Set<string>()

// PackageRepoBrowser is the repository browser: a toolbar whose dropdown picks
// which repository's catalog is listed, above a full-width pane listing it.
// Browsing a repository never puts it in use for the build — the dropdown only
// controls which catalog is shown. A repo comes into use when adding a package
// (from here or from search) enables it. Every package mutation
// here therefore runs through confirmRepoRelease before it could uncheck a
// repo as a side effect, the same as the search dropdown does.
export function PackageRepoBrowser({
  repos,
  os,
  baseLock,
  resolver,
  lockedRepoIds = noLockedRepos,
  authoring = false,
}: PackageRepoBrowserProps) {
  const enabledRepos = useStore((s) => s.enabledRepos)

  // A base repo or a template-locked one is always enabled and can't be
  // turned off, so either belongs at the top of the dropdown rather than
  // wherever its priority happens to land it among the optional repos.
  // Stable sort keeps the server's priority-descending order within each
  // group.
  const alwaysOn = (r: PackageRepo) => r.enabledByDefault || lockedRepoIds.has(r.id)
  const pickerRepos = [...repos].sort((a, b) => Number(alwaysOn(b)) - Number(alwaysOn(a)))

  // A repo the catalog marks enabledByDefault is the target's base repository:
  // every build reads it, so it cannot be turned off. A repo in
  // lockedRepoIds is the same situation for a different reason: the matched
  // template already draws a package from it.
  const isEnabled = (r: PackageRepo) => alwaysOn(r) || enabledRepos.includes(r.id)

  // Which repository's catalog is listed — independent of which
  // repos are checked. Defaults to a repo the template itself draws from,
  // and only then the base repo: the base repo lists the whole distribution
  // (thousands of packages), which is slow to page through and rarely where
  // a template's own packages are. Re-picks a
  // default if the current selection disappears (e.g. the target OS changes)
  // without overriding a user's own click.
  const [selectedRepoId, setSelectedRepoId] = useState<string | undefined>(undefined)
  const pickerRepoIdsKey = pickerRepos.map((r) => r.id).join(',')
  useEffect(() => {
    if (pickerRepos.length === 0) return
    if (selectedRepoId && pickerRepos.some((r) => r.id === selectedRepoId)) return
    const preferred = pickerRepos.find((r) => lockedRepoIds.has(r.id) && !r.enabledByDefault) ?? pickerRepos[0]
    setSelectedRepoId(preferred.id)
    // eslint-disable-next-line react-hooks/exhaustive-deps -- pickerRepoIdsKey stands in for pickerRepos
  }, [pickerRepoIdsKey, selectedRepoId])
  const selectedRepo = pickerRepos.find((r) => r.id === selectedRepoId)
  // Ask AI adds a name pattern from the repository browsed here.
  const setBrowsedRepo = useStore((s) => s.setBrowsedRepo)
  useEffect(() => {
    setBrowsedRepo(selectedRepo?.id ?? null)
    return () => setBrowsedRepo(null)
  }, [selectedRepo?.id, setBrowsedRepo])

  // The curated-subset filter ("Show frequently used"). Its checkbox isn't
  // offered for now, to keep the controls row short, so this stays off; the
  // filtering behind it is kept so the checkbox can come back. It only makes
  // sense against whichever repo is currently browsed, so switching repos
  // resets it rather than carrying a filter over that might not apply.
  const [frequentOnly, setFrequentOnly] = useState(false)
  useEffect(() => {
    setFrequentOnly(false)
  }, [selectedRepoId])

  const inUseCount = pickerRepos.filter(isEnabled).length

  return (
    <div className="overflow-hidden rounded-lg border border-slate-200">
      {selectedRepo && (
        <RepoToolbar
          repos={pickerRepos}
          selectedRepo={selectedRepo}
          isEnabled={isEnabled}
          isAlwaysOn={alwaysOn}
          locked={lockedRepoIds.has(selectedRepo.id)}
          inUseCount={inUseCount}
          onSelect={setSelectedRepoId}
        />
      )}
      <div role="region" aria-label="Repository packages" className="bg-[#d6ecf8] px-3 py-2">
        <MergedPane
          repos={repos}
          isEnabled={isEnabled}
          selectedRepo={selectedRepo}
          os={os}
          baseLock={baseLock}
          resolver={resolver}
          lockedRepoIds={lockedRepoIds}
          frequentOnly={frequentOnly}
          onBrowseRepo={setSelectedRepoId}
          authoring={authoring}
        />
      </div>
    </div>
  )
}

// RepoToolbar picks which repository's catalog is browsed (the dropdown). The
// dropdown never enables anything, so a repo with tens of thousands of
// packages can be looked through without changing what an unpinned pick
// resolves to.
//
// The dropdown's own option labels carry every repo's state ("✓" for an optional repo in use) and the
// "N of M in use" count keeps the overall picture a list of every repo would give.
function RepoToolbar({
  repos,
  selectedRepo,
  isEnabled,
  isAlwaysOn,
  locked,
  inUseCount,
  onSelect,
}: {
  repos: PackageRepo[]
  selectedRepo: PackageRepo
  isEnabled: (r: PackageRepo) => boolean
  isAlwaysOn: (r: PackageRepo) => boolean
  locked: boolean
  inUseCount: number
  onSelect: (repoId: string) => void
}) {
  const alwaysOnRepos = repos.filter(isAlwaysOn)
  const optionalRepos = repos.filter((r) => !isAlwaysOn(r))
  const badge = selectedRepo.enabledByDefault ? 'Base — already included' : locked ? 'In template — already included' : null
  return (
    <div className="border-b border-slate-200 bg-slate-50 px-3 py-2">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <label className="flex min-w-[280px] flex-1 items-center gap-2 text-[12px] font-semibold text-slate-600">
          Choose repository
          <select
            value={selectedRepo.id}
            onChange={(e) => onSelect(e.target.value)}
            // Long Intel repo names are why this caps rather than sizing to
            // content; the full name is in the option list and the tooltip.
            title={selectedRepo.displayName}
            className="min-w-0 max-w-[420px] flex-1 cursor-pointer truncate rounded-md border border-slate-300 bg-white px-2 py-1 text-[13px] font-semibold text-slate-700 hover:border-[#0071c5] focus:border-[#0071c5] focus:outline-none focus:ring-2 focus:ring-[#0071c5]/25"
          >
            {alwaysOnRepos.length > 0 && (
              <optgroup label="Currently in template">
                {alwaysOnRepos.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.displayName}
                  </option>
                ))}
              </optgroup>
            )}
            {optionalRepos.length > 0 && (
              <optgroup label="Available (not in template)">
                {optionalRepos.map((r) => (
                  <option key={r.id} value={r.id}>
                    {isEnabled(r) ? `✓ ${r.displayName}` : r.displayName}
                  </option>
                ))}
              </optgroup>
            )}
          </select>
        </label>
        {badge && (
          <span className="rounded-full bg-slate-200 px-1.5 py-0.5 text-[10px] font-semibold text-slate-600">
            {badge}
          </span>
        )}
        <span className="ml-auto text-[11px] text-slate-500">
          {inUseCount} of {repos.length} repositories in use
        </span>
      </div>
      <p className="mt-1 text-[11px] text-amber-700">
        Only repositories in use are read at build time — adding or removing one
        can change what an unpinned pick resolves to.
      </p>
    </div>
  )
}

function MergedPane({
  repos,
  isEnabled,
  selectedRepo,
  os,
  baseLock,
  resolver,
  lockedRepoIds,
  frequentOnly,
  onBrowseRepo,
  authoring,
}: {
  repos: PackageRepo[]
  isEnabled: (r: PackageRepo) => boolean
  selectedRepo: PackageRepo | undefined
  os: string
  baseLock: BaseLock
  resolver: VersionResolver
  lockedRepoIds: Set<string>
  frequentOnly: boolean
  // Switches the Repository dropdown, to go and browse another repository.
  onBrowseRepo: (repoId: string) => void
  authoring: boolean
}) {
  const [hits, setHits] = useState<PackageSearchResult[]>([])
  const [total, setTotal] = useState(0)
  // The full-catalog count, tracked separately from `total` so the empty
  // state under "Show frequently used" can say how many packages are being
  // hidden rather than just that none are curated.
  const [fullTotal, setFullTotal] = useState(0)
  // 0-indexed current page. A catalog this large (tens of thousands of
  // packages) can't be browsed by accumulating "load more" pages — reaching
  // anything starting with a later letter would take hundreds of clicks — so
  // only one page is fetched and rendered at a time, with direct navigation.
  const [page, setPage] = useState(0)
  const [pageInput, setPageInput] = useState('1')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  // When true, the network fetch below is skipped and the list shows what's
  // already picked from the browsed repo instead — reviewing selections
  // shouldn't depend on which page of a large catalog they happen to land
  // on. Only makes sense against whichever repo is currently browsed, so
  // switching repos resets it rather than carrying a review over that might
  // show nothing for the new one.
  const [selectedOnly, setSelectedOnly] = useState(false)
  useEffect(() => {
    setSelectedOnly(false)
  }, [selectedRepo?.id])
  // Toggling the review on or off leaves `page` wherever browsing the
  // catalog last left it — without this, unchecking it refetches that same
  // (possibly far-in) offset, which can legitimately come back empty even
  // though the repo has plenty of packages on earlier pages.
  useEffect(() => {
    setPage(0)
  }, [selectedOnly])
  // Per repo, each template package name mapped to that repo's own entry
  // for it, or null when the repo doesn't publish it. Filled for whichever
  // repo is browsed, once per repo, so the review list and its count below
  // can say which template packages come from here.
  const [templateHits, setTemplateHits] = useState<Record<string, Record<string, PackageSearchResult | null>>>({})
  // The browsed repo, when its lookup failed or the server couldn't read its
  // index. Only what was found is cached then: caching the rest as "not
  // published" would show a confident 0 for the whole session over what may
  // be a mirror blip. This stops the lookup retrying in a loop; browsing the
  // repo again clears it and retries.
  const [templateLookupFailed, setTemplateLookupFailed] = useState<string | null>(null)
  const templateNamesKey = baseLock.concreteNames.join(',')
  const addedPackages = useStore((s) => s.addedPackages)
  // Packages under "Added" or "Modified" picked from the browsed repo. Looked up
  // with the template's names, so "Show only selected" can offer every
  // version the repo has for them too, not just the one picked.
  const browsedAddedNames = addedPackages.filter((p) => p.repo === selectedRepo?.id).map((p) => p.name)
  const browsedAddedKey = browsedAddedNames.join(',')
  useEffect(() => {
    setTemplateHits({})
    setTemplateLookupFailed(null)
  }, [os, templateNamesKey])
  useEffect(() => {
    setTemplateLookupFailed(null)
  }, [selectedRepo?.id])
  useEffect(() => {
    const repoId = selectedRepo?.id
    if (!repoId || templateLookupFailed === repoId) return
    const known = templateHits[repoId] ?? {}
    const names = [...new Set([...baseLock.concreteNames, ...browsedAddedNames])]
    const missing = names.filter((name) => !(name in known))
    if (missing.length === 0) return
    let cancelled = false
    // One request for the whole list: one search per name queued the
    // browser's few connections per host and held up the catalog fetch
    // itself, for a template with a couple of hundred packages.
    api
      .lookupPackages({ os, repos: [repoId], names: missing })
      .then((r) => ({ found: r.packages, complete: !r.unavailableRepos.includes(repoId) }))
      .catch(() => ({ found: [] as PackageSearchResult[], complete: false }))
      .then(({ found, complete }) => {
        if (cancelled) return
        const byName = new Map(found.map((p) => [p.name, p]))
        setTemplateHits((prev) => {
          const next = { ...prev[repoId] }
          for (const name of missing) {
            const hit = byName.get(name)
            if (hit) next[name] = hit
            else if (complete) next[name] = null
          }
          return { ...prev, [repoId]: next }
        })
        if (!complete) setTemplateLookupFailed(repoId)
      })
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the keys stand in for baseLock.concreteNames and browsedAddedNames
  }, [selectedRepo?.id, os, templateNamesKey, browsedAddedKey, templateHits, templateLookupFailed])

  const setPackage = useStore((s) => s.setPackage)
  const removePackage = useStore((s) => s.removePackage)
  const removedPackages = useStore((s) => s.removedPackages)
  const setPackageRemoved = useStore((s) => s.setPackageRemoved)
  const setPackages = useStore((s) => s.setPackages)
  const removePackages = useStore((s) => s.removePackages)
  const setRepoEnabled = useStore((s) => s.setRepoEnabled)

  const enabledRepoIds = repos.filter(isEnabled).map((r) => r.id)
  // Each repo's priority, for working out where a package resolves (see
  // buildResolution).
  const priorities = Object.fromEntries(repos.filter((r) => r.priority != null).map((r) => [r.id, r.priority!]))
  const {
    liveResolved,
    resolvingNames,
    resolveVersion,
    resolveAll: resolveAllVersions,
    bulkResolving,
    lookupNewest,
  } = resolver
  const [pinning, setPinning] = useState(false)
  // Why the last "Update to latest version" changed nothing, or left some
  // packages as they were.
  const [pinNotice, setPinNotice] = useState<string | null>(null)
  // The template as of the latest render, for an answer to check it against
  // once it settles: a different template means a different package list.
  const latestTemplateKey = useRef(templateNamesKey)
  useEffect(() => {
    latestTemplateKey.current = templateNamesKey
  }, [templateNamesKey])
  // Likewise the browsed repo, which an answer is only about.
  const latestBrowsedRepo = useRef(selectedRepo?.id)
  useEffect(() => {
    latestBrowsedRepo.current = selectedRepo?.id
  }, [selectedRepo?.id])

  // "Latest" ('') is written to the template unpinned and resolved only at
  // build time, so the image can differ from what was reviewed here. This
  // pins every added package, floating or already pinned and from any repo,
  // to the exact newest version the checked repos offer right now, so the
  // YAML records it. The repo a package was picked from stays enabled even if
  // the newest version lives elsewhere: releasing it would change the repo
  // scope the versions were just looked up in. The matched template's own
  // packages are pinned too, as overrides added under "Added" or "Modified" (see
  // planTemplateUpdates for which ones).
  //
  // Nothing changes unless the answer is complete: with a repo unreadable,
  // "newest" could be an older version or a downgrade of a pin. And only
  // entries still exactly as they were when the button was clicked are
  // updated. The store replaces an entry whenever its version is picked,
  // it's removed and re-added, or the target changes, so comparing the
  // entry objects themselves skips every one of those rather than
  // overwriting a newer choice (or another OS's package) with this answer.
  // A template package added by hand meanwhile is skipped the same way.
  const pinAllToNewest = () => {
    // What "Show only selected" lists for the browsed repo, so the button
    // updates exactly what its count says (see pinCount below).
    const repoId = selectedRepo?.id
    if (!repoId) return
    const dispatched = addedPackages.filter((p) => p.repo === repoId)
    // A template package removed in Author mode stays removed.
    const candidates = lockedRows
      .map((r) => r.name)
      .filter((name) => !elsewhere.includes(name) && !resolvesElsewhere.includes(name) && !removedHere.includes(name))
    const floating = candidates.filter((name) => baseLock.info(name).currentIsFloating)
    const templateKey = templateNamesKey
    // The store replaces this list whenever a package is removed or restored,
    // so a change by the time the answer lands, a remove and restore included,
    // shows as a different list.
    const removedAtDispatch = useStore.getState().removedPackages
    setPinning(true)
    setPinNotice(null)
    // The newest version in the browsed repo, so every pin this sets is one
    // of the chips on screen. Alongside, where each unpinned template package
    // resolves across every repo in use: one a build takes from another repo
    // is left unpinned, since pinning it here would change where it comes from.
    Promise.all([
      lookupNewest([...dispatched.map((p) => p.name), ...candidates], [repoId]),
      floating.length > 0 ? lookupNewest(floating) : null,
    ])
      .then(([{ found, complete, unavailableRepos, stale }, across]) => {
        const resolvedFrom = new Map<string, string>()
        // A repo that can't be read right now leaves where the unpinned
        // template packages come from unknown. They stay unpinned, which
        // changes nothing; everything else is still updated.
        let unchecked: string[] = []
        let uncheckedNotice: string | null = null
        if (across && !across.stale) {
          if (across.complete) {
            for (const name of floating) {
              const hit = across.found[name]
              if (hit) resolvedFrom.set(name, buildResolution(hit, priorities).repository)
            }
          } else {
            unchecked = floating
            const where =
              across.unavailableRepos.length > 0
                ? `Couldn't read ${across.unavailableRepos.map(repoLabelFor).join(', ')} right now`
                : "Couldn't check the other repositories in use"
            uncheckedNotice = `${where}, so the template's unpinned packages were left unpinned: where a build takes them from couldn't be told. Try again to update them.`
          }
        }
        const keptUnpinned = floating.filter(
          (name) => !unchecked.includes(name) && (resolvedFrom.get(name) ?? repoId) !== repoId,
        )
        const dispatchedTemplate = candidates.filter((name) => !keptUnpinned.includes(name) && !unchecked.includes(name))
        if (stale || across?.stale || latestBrowsedRepo.current !== repoId) {
          setPinNotice(
            'The target, checked repositories or browsed repository changed while checking, so nothing was updated. Try again.',
          )
          return
        }
        if (!complete) {
          setPinNotice(
            unavailableRepos.length > 0
              ? `Couldn't read ${unavailableRepos.map(repoLabelFor).join(', ')} right now, so nothing was updated: the newest version could be there. Try again.`
              : "Couldn't check for newer versions, so nothing was updated. Try again.",
          )
          return
        }
        const current = useStore.getState().addedPackages
        const pins = current
          .filter((p) => dispatched.includes(p) && found[p.name])
          .map((p) => ({ ...p, version: found[p.name].version, repo: found[p.name].repository }))
        // Template packages removed or restored meanwhile would get this
        // answer's version over the template's own entry; leave them all.
        const removalsChanged = useStore.getState().removedPackages !== removedAtDispatch
        const templatePins = removalsChanged
          ? []
          : planTemplatePins(dispatchedTemplate, templateKey, current, found, keptUnpinned, resolvedFrom, uncheckedNotice)
        if (removalsChanged && dispatchedTemplate.length > 0) {
          setPinNotice(
            "Template packages were removed or restored while checking, so the template's packages were left as they were. Try again to update them.",
          )
        }
        const all = [...pins, ...templatePins]
        if (all.length > 0) {
          setPackages(all)
          // Every pin is from the browsed repo (the lookup was in it alone),
          // and a build only reads repos in use, so pinning from it puts it
          // in use, as picking a version chip does.
          ensureRepoEnabled(repoId)
        }
      })
      .finally(() => setPinning(false))
  }

  // The template's share of a completed answer, with pinNotice saying what
  // it left alone and why.
  const planTemplatePins = (
    names: string[],
    templateKey: string,
    current: AddedPackage[],
    found: Record<string, PackageSearchResult>,
    keptUnpinned: string[],
    resolvedFrom: Map<string, string>,
    uncheckedNotice: string | null,
  ): AddedPackage[] => {
    const keptNotice =
      [uncheckedNotice, resolvesElsewhereNotice(keptUnpinned, repoLabelFor, resolvedFrom)].filter(Boolean).join(' ') || null
    setPinNotice(keptNotice)
    if (names.length === 0) return []
    if (latestTemplateKey.current !== templateKey) {
      setPinNotice("The matched template changed while checking, so its packages weren't updated. Try again.")
      return []
    }
    const taken = new Set(current.map((p) => p.name))
    const plan = planTemplateUpdates(
      names.filter((name) => !taken.has(name)),
      baseLock,
      found,
    )
    const total = current.length + plan.pins.length
    if (total > MAX_SELECTED_PACKAGES) {
      setPinNotice(
        `Pinning the template's packages would add ${plan.pins.length}, ${total} in all, over the ${MAX_SELECTED_PACKAGES} a build accepts, so they weren't updated. Packages you are adding were.`,
      )
      return []
    }
    const notices = [keptNotice, unverifiableNotice(plan.unverifiable, repoLabelFor(selectedRepo?.id ?? ''))].filter(Boolean)
    setPinNotice(notices.length > 0 ? notices.join(' ') : null)
    return plan.pins
  }
  // What the pane is actually fetched against — only the one repository
  // currently picked in the dropdown, checked or not. Kept separate from
  // enabledRepoIds: resolveVersion and the "already added" rows below
  // intentionally stay scoped to what's checked regardless of which repo is
  // being browsed, since those answer "what does this resolve to given my
  // current repo choices," not "what's in the repo I happen to be looking
  // at."
  const fetchRepoIds = selectedRepo ? [selectedRepo.id] : []
  const fetchIdsKey = fetchRepoIds.join(',')
  const repoLabelFor = (repoId: string) => repos.find((r) => r.id === repoId)?.displayName ?? repoId
  const isBaseRepo = (repoId: string) => repos.find((r) => r.id === repoId)?.enabledByDefault ?? false
  const isProtectedRepo = (repoId: string) => isBaseRepo(repoId) || lockedRepoIds.has(repoId)
  // Adding a package (checkbox, a version chip, or bulk "Select all") from a
  // repo that isn't checked yet is a statement of interest in it, exactly
  // like picking a search-dropdown hit that isn't checked already enables
  // its repo — reachable whenever the browsed repo itself isn't checked.
  // Returns whether this call is what enabled it, so a caller about to
  // resolve a name against the newly-expanded scope knows to defer that
  // lookup instead (see pendingResolveRef below).
  const ensureRepoEnabled = (repoId: string): boolean => {
    if (enabledRepoIds.includes(repoId)) return false
    setRepoEnabled(repoId, true)
    return true
  }
  // Names (or, in the bulk "Select all" case, a batch of names) queued for an
  // automatic resolve that enabled their own repo in the same action —
  // `resolver` here still reflects the scope from before that enable (it's
  // rebuilt in PackagesStep.tsx only once the store update that follows
  // re-renders this tree), so resolving immediately would check against a
  // scope missing the repo just turned on. Drained once a fresh `resolver`
  // prop arrives from that re-render.
  const pendingResolveRef = useRef<string[]>([])

  useEffect(() => {
    if (pendingResolveRef.current.length === 0) return
    const names = pendingResolveRef.current
    pendingResolveRef.current = []
    resolveAllVersions(names)
  }, [resolver])

  // The page number only makes sense against whatever's currently fetched,
  // so switching which repo is browsed starts back on page 1 rather than
  // carrying a now-possibly-out-of-range page over.
  useEffect(() => {
    setPage(0)
  }, [fetchIdsKey])

  // The page-number input is free text while being edited (jumpToPage parses
  // it on Enter/blur), but should reflect the actual page whenever that
  // changes some other way (Prev/Next, or the reset above).
  useEffect(() => {
    setPageInput(String(page + 1))
  }, [page])

  // Fetch one page of the browsed repository's catalog (or its curated
  // subset) whenever the browsed repo, the curation toggle, or the page
  // changes. Skipped while reviewing selections only — that view is built
  // straight from the store below, no fetch needed.
  useEffect(() => {
    if (selectedOnly) {
      setLoading(false)
      return
    }
    setHits([])
    setError(null)
    if (fetchRepoIds.length === 0) {
      setTotal(0)
      return
    }
    setLoading(true)
    let cancelled = false
    api
      .searchPackages({ os, repos: fetchRepoIds, limit: PAGE_SIZE, offset: page * PAGE_SIZE, curated: frequentOnly })
      .then((r) => {
        if (cancelled) return
        setHits(r.packages)
        setTotal(r.total)
        if (!frequentOnly) setFullTotal(r.total)
      })
      .catch((e) => {
        if (cancelled) return
        setError((e as Error).message)
      })
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- fetchIdsKey stands in for fetchRepoIds
  }, [fetchIdsKey, os, frequentOnly, page, selectedOnly])

  const pageCount = Math.max(1, Math.ceil(total / PAGE_SIZE))

  // Already-picked packages from the browsed repo. The repo's own entry for
  // each, looked up with the template's names above, carries every version
  // it publishes, so the row offers the same chips the catalog does; the
  // store's pick decides which one is selected. Until that lookup lands, a
  // row is synthesized from the store: a floating pick (version === '') uses
  // whatever was live-resolved for it, a pinned one its own version.
  const addedRows: PackageSearchResult[] = addedPackages
    .filter((p) => p.repo === selectedRepo?.id)
    .map((p) => {
      const own = selectedRepo ? templateHits[selectedRepo.id]?.[p.name] : undefined
      if (own) return own
      if (p.version === '' && liveResolved[p.name]) return liveResolved[p.name]
      return {
        name: p.name,
        version: p.version,
        repository: p.repo,
        versions: p.version ? [{ version: p.version, repository: p.repo }] : [],
      }
    })

  // The matched template's own packages never touch addedPackages, yet the
  // normal view shows each one checked in every repo that publishes it. So
  // the review list includes the template names the browsed repo publishes,
  // the same rule, and uses that repo's own row for each, exactly as the
  // normal view would. Previously only the base repo listed them, and it
  // listed every template name whether it published it or not, so e.g.
  // Intel EdgePack read "0 selected" while its template packages showed
  // checked. Template names are bare (no repo), so the only way to tell is
  // to look each one up in the browsed repo; see templateHits above.
  const browsedTemplateHits = selectedRepo ? templateHits[selectedRepo.id] : undefined
  const templateCheckFailed = !!selectedRepo && templateLookupFailed === selectedRepo.id
  const checkingTemplate =
    !!selectedRepo &&
    !templateCheckFailed &&
    baseLock.concreteNames.some((name) => !(name in (browsedTemplateHits ?? {})))
  const lockedRows: PackageSearchResult[] = baseLock.concreteNames
    .filter((name) => browsedTemplateHits?.[name] && !addedRows.some((r) => r.name === name))
    .map((name) => browsedTemplateHits![name]!)

  const selectedRows: PackageSearchResult[] = [...addedRows, ...lockedRows].sort((a, b) =>
    a.name.localeCompare(b.name),
  )
  // "Update to latest version" acts on the browsed repo's selection, the same
  // rows "Show only selected" lists and counts.
  // Template pins whose pinned version the browsed repo doesn't publish:
  // the button leaves them as they are, so they aren't in its count, and a
  // note beside it says where they come from. That takes one lookup across
  // the other repos the build reads (an unchecked one may publish the same
  // build, but a build never takes it from there).
  const elsewhere = pinnedElsewhere(lockedRows, baseLock)
  // Template packages removed in Author mode: listed (to put back) but never
  // updated.
  // Only a template entry naming the package can be removed: one it matches
  // through a glob such as linux-firmware-* stays, since a saved template
  // keeps glob entries as written.
  const namedInTemplate = useMemo(() => new Set(baseLock.concreteNames), [baseLock.concreteNames])
  const removedHere = authoring ? lockedRows.map((r) => r.name).filter((name) => removedPackages.includes(name)) : []
  // Unpinned template packages a build takes from another repo, as far as the
  // live cache knows: not counted, and not updated, here.
  const resolvesElsewhere = lockedRows
    .map((r) => r.name)
    .filter((name) => {
      const repo = liveResolved[name]?.repository
      return (
        !removedHere.includes(name) &&
        baseLock.info(name).currentIsFloating &&
        repo !== undefined &&
        repo !== selectedRepo?.id
      )
    })
  const pinCount = selectedRows.length - elsewhere.length - removedHere.length - resolvesElsewhere.length
  const elsewhereOthers = enabledRepoIds.filter((id) => id !== selectedRepo?.id)
  const elsewhereKey = `${os}|${selectedRepo?.id}|${elsewhere.join(',')}|${elsewhereOthers.join(',')}`
  const [elsewhereSources, setElsewhereSources] = useState<{ key: string; sources: Map<string, string[]> } | null>(
    null,
  )
  useEffect(() => {
    if (elsewhere.length === 0 || elsewhereOthers.length === 0) return
    let cancelled = false
    const priorities = Object.fromEntries(repos.map((r) => [r.id, r.priority ?? 500]))
    api
      .lookupPackages({ os, repos: elsewhereOthers, names: elsewhere })
      .then((r) => {
        if (cancelled) return
        const found = Object.fromEntries(r.packages.map((p) => [p.name, p]))
        setElsewhereSources({ key: elsewhereKey, sources: pinSources(elsewhere, baseLock, found, priorities) })
      })
      .catch(() => {})
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- elsewhereKey stands in for its parts
  }, [elsewhereKey])
  const sourcesNow = elsewhereSources?.key === elsewhereKey ? elsewhereSources.sources : undefined
  const sourceOf = new Map<string, string>()
  for (const [repo, names] of sourcesNow ?? []) for (const name of names) if (repo) sourceOf.set(name, repo)
  const onlySource = sourcesNow && sourcesNow.size === 1 && !sourcesNow.has('') ? [...sourcesNow.keys()][0] : undefined
  // What a row whose template pin comes from elsewhere says about it.
  const pinnedFromFor = (name: string) => {
    if (!elsewhere.includes(name)) return undefined
    const repo = sourceOf.get(name)
    return repo ? { repoLabel: repoLabelFor(repo), onBrowse: () => onBrowseRepo(repo) } : {}
  }

  const selectedCountLabel = checkingTemplate
    ? 'checking…'
    : templateCheckFailed
      ? `${selectedRows.length} selected, couldn't check template packages`
      : `${selectedRows.length} selected`

  const displayRows = selectedOnly ? selectedRows : hits

  // Resolve default-repo versions for any locked, unpinned row as it
  // renders, so its "current" chip can be marked once that lands. Skipped in
  // the review list: there, an unpinned row deliberately starts at "Latest"
  // rather than a default-repo guess — see resolveVersion above.
  useEffect(() => {
    if (selectedOnly) return
    ensureBaseVersions(baseLock, displayRows.map((h) => h.name))
  }, [displayRows, baseLock, selectedOnly])

  // What an unpinned template package actually resolves to, and from where,
  // across every repo in use and by the build's own rule (priority first, then
  // newest). The default-repo guess above is only a stand-in until this lands:
  // a higher-priority repo, or a newer version at the same priority, wins.
  // One lookup per batch of newly shown rows; it fills the shared cache.
  const asked = useRef(new Set<string>())
  const scopeKey = `${os}|${enabledRepoIds.join(',')}`
  const askedScope = useRef(scopeKey)
  if (askedScope.current !== scopeKey) {
    askedScope.current = scopeKey
    asked.current = new Set()
  }
  const unresolvedTemplateKey = displayRows
    .map((h) => h.name)
    .filter((name) => baseLock.info(name).locked && baseLock.info(name).currentIsFloating)
    .filter((name) => !(name in liveResolved) && !asked.current.has(name))
    .join(',')
  useEffect(() => {
    if (!unresolvedTemplateKey) return
    const names = unresolvedTemplateKey.split(',')
    names.forEach((name) => asked.current.add(name))
    void lookupNewest(names)
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the key stands in for the names
  }, [unresolvedTemplateKey])

  // Every row in the review list that's still just "Latest" — what the bulk
  // button resolves, and how it reports its own count/label. versions is
  // optional on the wire type (an older backend might omit it), so absent
  // counts as unresolved too, not a type error waiting to happen.
  const isUnresolved = (h: PackageSearchResult) => !h.versions?.length
  const unresolvedNames = selectedOnly
    ? selectedRows.filter((h) => isUnresolved(h) && !resolvingNames.has(h.name)).map((h) => h.name)
    : []
  const resolveAll = () => resolveAllVersions(unresolvedNames)

  const jumpToPage = () => {
    const n = parseInt(pageInput, 10)
    if (Number.isNaN(n)) {
      setPageInput(String(page + 1))
      return
    }
    setPage(Math.min(Math.max(n, 1), pageCount) - 1)
  }

  // Checked when every currently-loaded, unlocked package is already
  // selected — a locked row is already "satisfied" but isn't a real
  // addedPackages entry, so it's excluded from this and from bulk add/remove.
  const selectableHits = hits.filter((h) => !baseLock.info(h.name).locked)
  const allVisibleSelected =
    selectableHits.length > 0 && selectableHits.every((h) => addedPackages.some((p) => p.name === h.name))

  const onToggleSelectAll = (checked: boolean) => {
    if (checked) {
      // Skip rows already selected so a manually pinned version isn't reset
      // back to "latest".
      const toAdd = selectableHits
        .filter((h) => !addedPackages.some((p) => p.name === h.name))
        .map((h) => ({ name: h.name, version: '', repo: h.repository }))
      setPackages(toAdd)
      const newlyEnabledRepos = new Set<string>()
      new Set(toAdd.map((p) => p.repo)).forEach((repoId) => {
        if (ensureRepoEnabled(repoId)) newlyEnabledRepos.add(repoId)
      })
      const deferred = toAdd.filter((p) => newlyEnabledRepos.has(p.repo)).map((p) => p.name)
      const immediate = toAdd.filter((p) => !newlyEnabledRepos.has(p.repo)).map((p) => p.name)
      pendingResolveRef.current.push(...deferred)
      resolveAllVersions(immediate)
    } else {
      const names = selectableHits.map((h) => h.name)
      removePackages(names, {
        releaseRepo: confirmRepoRelease(addedPackages, repoLabelFor, names, isProtectedRepo),
        protectedRepos: lockedRepoIds,
      })
    }
  }

  if (fetchRepoIds.length === 0) {
    return (
      <p className="px-5 py-12 text-center text-[13px] text-slate-500">
        No repository selected — pick one above to browse its packages.
      </p>
    )
  }

  return (
    <>
      <div className="mb-2 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-[12px] text-slate-600">
        <label className="flex items-center gap-1.5">
          <input
            type="checkbox"
            checked={selectedOnly}
            onChange={(e) => setSelectedOnly(e.target.checked)}
            className="h-[13px] w-[13px] accent-[#0071c5]"
          />
          Show only selected{' '}
          {/* How much of the browsed repo is already picked — otherwise only
              discoverable by checking this box, since picks are scattered
              across catalog pages. Always shown, even at zero, so a repo
              whose picks all live elsewhere — e.g. an Edge Pack template's
              base packages — reads as "none from here" rather than as a
              missing count. */}
          <span className="text-slate-500">
            ({selectedCountLabel})
          </span>
        </label>
        {!selectedOnly && hits.length > 0 && (
          <label className="flex items-center gap-1.5 font-medium">
            <input
              type="checkbox"
              checked={allVisibleSelected}
              onChange={(e) => onToggleSelectAll(e.target.checked)}
              className="h-[13px] w-[13px] accent-[#0071c5]"
            />
            Select all on this page
          </label>
        )}
        {selectedOnly && unresolvedNames.length > 0 && (
          <button
            type="button"
            onClick={resolveAll}
            disabled={bulkResolving}
            className="font-medium text-[#0071c5] hover:underline disabled:cursor-wait disabled:text-slate-400 disabled:no-underline"
          >
            {bulkResolving
              ? 'Resolving versions — this may take a moment…'
              : `Resolve versions (${unresolvedNames.length})`}
          </button>
        )}
        {/* Acts on everything selected from this repo, not just this page, so
            it sits apart toward the end of the row, before the pager.
            Disabled rather than hidden until there is something to pin, so it
            can be found before it's needed. */}
        <button
          type="button"
          onClick={pinAllToNewest}
          disabled={pinning || checkingTemplate || pinCount === 0}
          title={
            pinCount === 0
              ? 'Nothing is selected from this repository: this pins each package selected from it to its newest version'
              : 'Pin every package selected from this repository, added or from the template, to the newest version this repository offers, so the template records that exact version instead of resolving it at build time. A template pin is only replaced by a newer version from this repository'
          }
          className="ml-auto font-medium text-[#0071c5] hover:underline disabled:cursor-not-allowed disabled:text-slate-400 disabled:no-underline"
        >
          {pinning ? 'Updating…' : `Update to latest version (${pinCount})`}
        </button>
        {elsewhere.length > 0 &&
          !checkingTemplate &&
          (onlySource ? (
            // One source: the note is a link there, where these pins can be
            // updated.
            <button
              type="button"
              onClick={() => onBrowseRepo(onlySource)}
              className="text-slate-500 underline decoration-dotted hover:text-[#0071c5]"
              title={pinnedElsewhereNotice(elsewhere, sourcesNow, selectedRepo?.id ?? '', repoLabelFor)}
            >
              {pinnedElsewhereLabel(elsewhere.length, sourcesNow, repoLabelFor)}
            </button>
          ) : (
            <span
              className="text-slate-500"
              title={pinnedElsewhereNotice(elsewhere, sourcesNow, selectedRepo?.id ?? '', repoLabelFor)}
            >
              {pinnedElsewhereLabel(elsewhere.length, sourcesNow, repoLabelFor)}
            </span>
          ))}
        {/* Sits on the controls row rather than a line of its own, so the
            vertical space goes to package rows instead. */}
        {!selectedOnly && pageCount > 1 && displayRows.length > 0 && !error && (
          <Pager
            page={page}
            pageCount={pageCount}
            total={total}
            pageInput={pageInput}
            loading={loading}
            onPrev={() => setPage((p) => Math.max(0, p - 1))}
            onNext={() => setPage((p) => Math.min(pageCount - 1, p + 1))}
            onPageInputChange={setPageInput}
            onJump={jumpToPage}
            compact
          />
        )}
      </div>
      {pinNotice && (
        <p role="status" className="mb-2 text-[11px] font-medium text-amber-700">
          {pinNotice}
        </p>
      )}
      {error ? (
        <p className="px-5 py-12 text-center text-[13px] text-red-600">{error}</p>
      ) : displayRows.length === 0 ? (
        <p className="px-5 py-12 text-center text-[13px] text-slate-500">
          {selectedOnly
            ? `You haven't added any packages from ${repoLabelFor(selectedRepo?.id ?? '')} yet.`
            : loading
              ? 'Loading packages…'
              : frequentOnly
                ? `No frequently used packages in ${repoLabelFor(selectedRepo?.id ?? '')}. Uncheck "Show frequently used" to browse all ${fullTotal}.`
                : `No packages found in ${repoLabelFor(selectedRepo?.id ?? '')}.`}
        </p>
      ) : (
        // Only the list scrolls: the toolbar and controls above it stay put,
        // so switching repo or page never needs a scroll back up.
        <div className={`${LIST_MAX_H} overflow-y-auto`}>
          <div className="rounded border border-slate-100 bg-white">
            {displayRows.map((h) => {
              const lock = baseLock.info(h.name)
              // A pin resolves the same way regardless of which repos are
              // checked, so it never consults the live-resolver cache —
              // that cache is keyed only by name and can carry a stale
              // answer from an unrelated floating pick of the same name.
              // A floating entry shows what it resolves to across the repos
              // in use (fetched by the effect above). Until that lands the
              // repository list falls back to the default-repo guess; the
              // review list shows nothing rather than a guess.
              const currentVersion = lock.currentIsFloating
                ? (liveResolved[h.name]?.version ?? (selectedOnly ? undefined : lock.currentVersion))
                : lock.currentVersion
              return (
                <PackageRow
                  key={h.name}
                  name={h.name}
                  version={h.version}
                  description={h.description}
                  versions={h.versions?.length ? h.versions : [{ version: h.version, repository: h.repository }]}
                  repoLabelFor={repoLabelFor}
                  selection={addedPackages.find((p) => p.name === h.name)}
                  locked={lock.locked}
                  removable={authoring && lock.locked && namedInTemplate.has(h.name)}
                  removed={authoring && lock.locked && removedPackages.includes(h.name)}
                  onRevert={
                    authoring && lock.locked && namedInTemplate.has(h.name)
                      ? () =>
                          removePackage(h.name, {
                            releaseRepo: confirmRepoRelease(addedPackages, repoLabelFor, [h.name], isProtectedRepo),
                            protectedRepos: lockedRepoIds,
                          })
                      : undefined
                  }
                  currentVersion={currentVersion}
                  currentIsFloating={lock.currentIsFloating}
                  pinnedFrom={pinnedFromFor(h.name)}
                  browsedRepoId={selectedRepo?.id}
                  onBrowseRepo={onBrowseRepo}
                  resolvedVersion={liveResolved[h.name]?.version}
                  resolvedRepo={liveResolved[h.name]?.repository}
                  onToggle={(checked) => {
                    // Author mode: a template package is removed from the
                    // template, or put back, rather than added or dropped.
                    if (authoring && lock.locked) {
                      setPackageRemoved(h.name, !checked)
                      return
                    }
                    if (checked) {
                      setPackage({ name: h.name, version: '', repo: h.repository })
                      // Picked from whichever repo was being browsed, but
                      // what it actually resolves to can depend on every
                      // other checked repo too — look that up right away
                      // instead of leaving the pick as a bare "latest". If
                      // this pick just enabled its own repo, defer the
                      // lookup until `resolver` reflects that (see
                      // pendingResolveRef above) rather than checking it
                      // against a scope that's one render behind.
                      if (ensureRepoEnabled(h.repository)) {
                        pendingResolveRef.current.push(h.name)
                      } else {
                        resolveVersion(h.name)
                      }
                      return
                    }
                    removePackage(h.name, {
                      releaseRepo: confirmRepoRelease(addedPackages, repoLabelFor, [h.name], isProtectedRepo),
                      protectedRepos: lockedRepoIds,
                    })
                  }}
                  onChooseVersion={(v) => {
                    if (authoring) setPackageRemoved(h.name, false)
                    const previous = addedPackages.find((p) => p.name === h.name)
                    const opts =
                      previous && previous.repo !== v.repository
                        ? {
                            releaseRepo: confirmRepoRelease(addedPackages, repoLabelFor, [h.name], isProtectedRepo),
                            protectedRepos: lockedRepoIds,
                          }
                        : undefined
                    setPackage({ name: h.name, version: v.version, repo: v.repository }, opts)
                    const newlyEnabled = ensureRepoEnabled(v.repository)
                    if (v.version === '') {
                      if (newlyEnabled) {
                        pendingResolveRef.current.push(h.name)
                      } else {
                        resolveVersion(h.name)
                      }
                    }
                  }}
                  onResolve={selectedOnly && isUnresolved(h) ? () => resolveVersion(h.name) : undefined}
                  resolving={resolvingNames.has(h.name)}
                />
              )
            })}
          </div>
          {!selectedOnly && pageCount > 1 && (
            <Pager
              page={page}
              pageCount={pageCount}
              total={total}
              pageInput={pageInput}
              loading={loading}
              onPrev={() => setPage((p) => Math.max(0, p - 1))}
              onNext={() => setPage((p) => Math.min(pageCount - 1, p + 1))}
              onPageInputChange={setPageInput}
              onJump={jumpToPage}
              className="mt-2"
            />
          )}
        </div>
      )}
    </>
  )
}

// Pager is the Previous/page-jump/Next control, shown both above and below
// the list — with a page count in the hundreds or thousands (the base repo
// alone can carry tens of thousands of packages), scrolling all the way back
// up just to change page would defeat the point of having a jump-to-page box.
function Pager({
  page,
  pageCount,
  total,
  pageInput,
  loading,
  onPrev,
  onNext,
  onPageInputChange,
  onJump,
  compact = false,
  className = '',
}: {
  page: number
  pageCount: number
  total: number
  pageInput: string
  loading: boolean
  onPrev: () => void
  onNext: () => void
  onPageInputChange: (v: string) => void
  onJump: () => void
  // Drops the "Page" prefix and moves the package total into a tooltip, so
  // the copy on the list's controls row fits on that row instead of wrapping.
  compact?: boolean
  className?: string
}) {
  return (
    <div className={'flex items-center justify-center gap-2 text-[12px] text-slate-600 ' + className}>
      <button
        type="button"
        onClick={onPrev}
        disabled={loading || page === 0}
        className="rounded border border-slate-200 px-2 py-1 font-medium text-[#0071c5] hover:bg-[#eef4fb] disabled:opacity-50"
      >
        Previous
      </button>
      <span className="flex items-center gap-1" title={compact ? `${total.toLocaleString()} packages` : undefined}>
        {!compact && 'Page'}
        <input
          type="number"
          min={1}
          max={pageCount}
          value={pageInput}
          onChange={(e) => onPageInputChange(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') onJump()
          }}
          onBlur={onJump}
          className="w-14 rounded border border-slate-200 bg-white px-1 py-0.5 text-center"
          aria-label="Page number"
        />
        of {pageCount.toLocaleString()}
        {!compact && ` (${total.toLocaleString()} packages)`}
      </span>
      <button
        type="button"
        onClick={onNext}
        disabled={loading || page >= pageCount - 1}
        className="rounded border border-slate-200 px-2 py-1 font-medium text-[#0071c5] hover:bg-[#eef4fb] disabled:opacity-50"
      >
        Next
      </button>
    </div>
  )
}
