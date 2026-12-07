// @vitest-environment happy-dom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { BuildView } from './BuildView'
import type { Artifact, BuildDetails } from '../api/types'

// React refuses to run effects synchronously inside act() unless told this is
// a test environment.
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

type Handlers = {
  onEvent: (event: string, data: string) => void
  onError?: (err: unknown) => void
  onEnd?: () => void
}

// One fake stream per openEventStream call, so a test can push events and see
// whether the view closed it.
const streams = vi.hoisted(() => ({ opened: [] as Array<{ handlers: Handlers; close: ReturnType<typeof vi.fn> }> }))
vi.mock('../api/sse', () => ({
  openEventStream: (_url: string, handlers: Handlers) => {
    const close = vi.fn()
    streams.opened.push({ handlers, close })
    return { close }
  },
}))

const mockApi = vi.hoisted(() => ({
  buildDetails: vi.fn(),
  buildArtifacts: vi.fn(),
  logFileText: vi.fn(),
  logsUrl: (id: string) => `/api/v1/builds/${id}/logs`,
  cancelBuild: vi.fn(),
  downloadLogFile: vi.fn(),
  downloadTemplate: vi.fn(),
}))
vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api: mockApi,
}))

const AF = 'https://artifacts.example.com/artifactory/images-local/worker-04/20260817-1612'

// The artifact list a farm build records: the deliverables buried in the
// pipeline's whole staging directory, everything typed "image".
const FARM_ARTIFACTS: Artifact[] = [
  'UPLOAD-MANIFEST.txt',
  'image-composer-tool.log',
  'minimal-desktop-ubuntu-24.04.raw.gz',
  'passwd',
  'spdx_manifest_deb_minimal-desktop-ubuntu_20260817_082824.json',
].map((name) => ({ name, type: 'image' as const, path: `${AF}/${name}`, size: '1 KB' }))

function details(over: Partial<BuildDetails> = {}): BuildDetails {
  return {
    buildId: 'b1',
    status: 'success',
    command: '',
    template: 'ubuntu24-x86_64-minimal-ptl-pv-raw.yml',
    templateUrl: '',
    workDir: '/w',
    cacheDir: '/c',
    hasLogFile: true,
    summary: {
      vertical: 'fed-aero', sku: '', platform: 'ptl', os: 'ubuntu24', imageType: 'raw',
      imageName: 'minimal-desktop-ubuntu', imageVersion: '24.04', description: '', architecture: 'x86_64',
      kernelVersion: '', packageCount: 1,
    },
    ...over,
  } as BuildDetails
}

let container: HTMLDivElement
let root: Root

function render(isActive: boolean) {
  act(() => {
    root.render(
      <BuildView
        buildId="b1"
        onRetry={async () => {}}
        retrying={false}
        retryError={null}
        onStatusChange={() => {}}
        isActive={isActive}
      />,
    )
  })
}

// Let the effect's fetches settle.
const settle = () => act(async () => { await Promise.resolve(); await Promise.resolve() })

beforeEach(() => {
  streams.opened.length = 0
  mockApi.buildDetails.mockReset().mockResolvedValue(details())
  mockApi.buildArtifacts.mockReset().mockResolvedValue(FARM_ARTIFACTS)
  mockApi.logFileText.mockReset().mockResolvedValue('persisted line 1\npersisted line 2')
  // happy-dom has no element scrollTo; the view auto-scrolls the log on update.
  HTMLElement.prototype.scrollTo = () => {}
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  vi.useRealTimers()
})

describe('BuildView: reopening a finished build', () => {
  it('shows the persisted log and only the image and bill of materials', async () => {
    render(false)
    await settle()

    const text = container.textContent ?? ''
    expect(text).toContain('persisted line 1')
    expect(text).toContain('persisted line 2')
    expect(text).not.toContain('No log available')

    const rows = Array.from(container.querySelectorAll('tbody tr')).map((tr) =>
      Array.from(tr.querySelectorAll('td')).slice(0, 2).map((td) => td.textContent),
    )
    expect(rows).toEqual([
      ['Image', 'minimal-desktop-ubuntu-24.04.raw.gz'],
      ['Bill of Materials', 'spdx_manifest_deb_minimal-desktop-ubuntu_20260817_082824.json'],
    ])
    expect(text).not.toContain('IMAGE')
    expect(text).not.toContain('UPLOAD-MANIFEST.txt')
    // Nothing was streamed: a finished build reads its file.
    expect(streams.opened).toHaveLength(0)
  })

  // The file is written a moment after the server marks the build finished;
  // a view that opens in that gap gets the lines from the stream's replay.
  it('falls back to the stream replay when the log file is not there yet', async () => {
    mockApi.logFileText.mockRejectedValue(new Error('404'))
    vi.useFakeTimers()
    render(false)
    await settle()

    expect(streams.opened).toHaveLength(1)
    await act(async () => {
      streams.opened[0].handlers.onEvent('log', JSON.stringify({ message: 'replayed line' }))
      streams.opened[0].handlers.onEvent('complete', JSON.stringify({ status: 'success', artifacts: FARM_ARTIFACTS }))
      await Promise.resolve()
      await Promise.resolve()
    })
    act(() => { vi.advanceTimersByTime(250) })
    expect(container.textContent).toContain('replayed line')
  })
})

describe('BuildView: a build that finishes while it streams', () => {
  it('keeps its log when the parent stops calling it active', async () => {
    vi.useFakeTimers()
    render(true)
    await settle()
    expect(streams.opened).toHaveLength(1)
    const stream = streams.opened[0]

    act(() => {
      stream.handlers.onEvent('log', JSON.stringify({ message: 'streamed line 1' }))
      stream.handlers.onEvent('log', JSON.stringify({ message: 'streamed line 2' }))
    })
    act(() => { vi.advanceTimersByTime(250) })
    expect(container.textContent).toContain('streamed line 2')

    // The build finishes: the history poll now reports it terminal, so the
    // parent re-renders with isActive=false before or after `complete` lands.
    await act(async () => {
      stream.handlers.onEvent('complete', JSON.stringify({ status: 'success', artifacts: FARM_ARTIFACTS }))
      await Promise.resolve()
      await Promise.resolve()
    })
    render(false)
    await settle()
    act(() => { vi.advanceTimersByTime(250) })

    const text = container.textContent ?? ''
    expect(text).toContain('streamed line 1')
    expect(text).toContain('streamed line 2')
    expect(text).not.toContain('No log available')
    expect(text).toContain('Completed')
    // The finished view was not torn down and re-read from disk.
    expect(mockApi.logFileText).not.toHaveBeenCalled()
    expect(streams.opened).toHaveLength(1)
    // And the artifacts it was handed are reduced the same way.
    expect(text).toContain('Bill of Materials')
    expect(text).not.toContain('UPLOAD-MANIFEST.txt')
  })
})

describe('BuildView: a dropped stream while sign-in is being renewed', () => {
  // The regression behind a successful build shown as Failed at "Publishing
  // artifacts": the status check after a dropped stream got a 401.
  it('checks again instead of reporting the build as Failed', async () => {
    vi.useFakeTimers()
    render(true)
    await settle()
    expect(streams.opened).toHaveLength(1)

    mockApi.buildDetails.mockRejectedValueOnce(Object.assign(new Error('invalid or expired token'), { status: 401 }))
    await act(async () => {
      streams.opened[0].handlers.onError?.(new Error('401 Unauthorized'))
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(container.textContent).not.toContain('Failed')

    act(() => { vi.advanceTimersByTime(5000) })
    expect(streams.opened).toHaveLength(2)
  })
})

describe('BuildView: a dropped stream whose status check gets no answer', () => {
  // The regression behind a successful build shown as Failed after an idle tab:
  // the network was still coming back when the status check ran, and any error
  // from it was taken for a failed build.
  const dropStream = async (i: number) => {
    await act(async () => {
      streams.opened[i].handlers.onError?.(new TypeError('network error'))
      await Promise.resolve()
      await Promise.resolve()
    })
  }

  it('reconnects instead of reporting Failed, and shows the real result', async () => {
    vi.useFakeTimers()
    render(true)
    await settle()
    mockApi.buildDetails.mockRejectedValueOnce(new TypeError('Failed to fetch'))
    await dropStream(0)
    expect(container.textContent).not.toContain('Failed')

    act(() => { vi.advanceTimersByTime(2000) })
    expect(streams.opened).toHaveLength(2)
    await act(async () => {
      streams.opened[1].handlers.onEvent('complete', JSON.stringify({ status: 'success', artifacts: FARM_ARTIFACTS }))
      await Promise.resolve()
    })
    expect(container.textContent).toContain('Completed')
  })

  it('waits longer each time the server stays out of reach', async () => {
    vi.useFakeTimers()
    render(true)
    await settle()
    mockApi.buildDetails.mockRejectedValue(new TypeError('Failed to fetch'))

    await dropStream(0)
    act(() => { vi.advanceTimersByTime(2000) })
    expect(streams.opened).toHaveLength(2)

    await dropStream(1)
    act(() => { vi.advanceTimersByTime(3999) })
    expect(streams.opened).toHaveLength(2)
    act(() => { vi.advanceTimersByTime(1) })
    expect(streams.opened).toHaveLength(3)
    expect(container.textContent).not.toContain('Failed')
  })

  it('still reports Failed when the server answers that it does not know the build', async () => {
    const { ApiError } = await import('../api/client')
    render(true)
    await settle()
    mockApi.buildDetails.mockRejectedValueOnce(new ApiError(404, 'build not found', 'NOT_FOUND'))
    await dropStream(0)
    expect(container.textContent).toContain('Failed')
  })
})

describe('BuildView: a stream that ends without a result', () => {
  // A proxy or a restarting backend can close the stream cleanly mid-build. The
  // view used to wait on it for good, still "Composing…" after the build finished.
  it('asks the server and shows the real result', async () => {
    render(true)
    await settle()
    mockApi.buildDetails.mockResolvedValue(details({ status: 'success' }))

    await act(async () => {
      streams.opened[0].handlers.onEnd?.()
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(container.textContent).toContain('Completed')
  })

  it('reconnects while the build is still running', async () => {
    vi.useFakeTimers()
    render(true)
    await settle()
    mockApi.buildDetails.mockResolvedValue(details({ status: 'running' }))

    await act(async () => {
      streams.opened[0].handlers.onEnd?.()
      await Promise.resolve()
      await Promise.resolve()
    })
    act(() => { vi.advanceTimersByTime(1000) })
    expect(streams.opened).toHaveLength(2)
    expect(container.textContent).not.toContain('Failed')
  })
})

describe('BuildView: the Artifacts table', () => {
  // How a farm ISO build records its deliverables: under the folder the build
  // wrote them to, at their Artifactory URL.
  const FOLDERED: Artifact[] = [
    { name: 'Default_ISO/fedaero-ubuntu-unattended-24.04.iso', type: 'image', path: `${AF}/Default_ISO/fedaero-ubuntu-unattended-24.04.iso`, size: '2.40 GB' },
    { name: 'Default_ISO/spdx_manifest_deb_fedaero_20261118_050503.json', type: 'sbom', path: `${AF}/Default_ISO/spdx_manifest_deb_fedaero_20261118_050503.json`, size: '1.27 MB' },
  ]
  const ISO = details({ summary: { ...details().summary!, imageType: 'iso' } })

  const headers = () => Array.from(container.querySelectorAll('thead th')).map((th) => th.textContent)
  const rows = () => Array.from(container.querySelectorAll('tbody tr')).map((tr) => Array.from(tr.querySelectorAll('td')))

  it('has just the Artifact, Name and Size columns', async () => {
    mockApi.buildDetails.mockResolvedValue(ISO)
    mockApi.buildArtifacts.mockResolvedValue(FOLDERED)
    render(false)
    await settle()

    expect(headers()).toEqual(['Artifact', 'Name', 'Size'])
    expect(rows().map((tds) => tds.map((td) => td.textContent))).toEqual([
      ['Image', 'fedaero-ubuntu-unattended-24.04.iso', '2.40 GB'],
      ['Bill of Materials', 'spdx_manifest_deb_fedaero_20261118_050503.json', '1.27 MB'],
    ])
    // Neither the folder nor the Artifactory URL is printed any more.
    const table = container.querySelector('table')?.textContent ?? ''
    expect(table).not.toContain('Default_ISO/')
    expect(table).not.toContain('artifactory')
  })

  it('links each name to its Artifactory download, in a new tab', async () => {
    mockApi.buildDetails.mockResolvedValue(ISO)
    mockApi.buildArtifacts.mockResolvedValue(FOLDERED)
    render(false)
    await settle()

    const links = rows().map((tds) => tds[1].querySelector('a'))
    expect(links.map((a) => a?.getAttribute('href'))).toEqual(FOLDERED.map((a) => a.path))
    for (const a of links) {
      expect(a?.getAttribute('target')).toBe('_blank')
      expect(a?.getAttribute('rel')).toContain('noopener')
      // The download tile is decoration: a screen reader announces the link
      // by its file name alone.
      expect(a?.querySelector('[aria-hidden="true"] svg')).not.toBeNull()
    }
    expect(links.map((a) => a?.textContent)).toEqual([
      'fedaero-ubuntu-unattended-24.04.iso',
      'spdx_manifest_deb_fedaero_20261118_050503.json',
    ])
  })

  it('labels what a failed build left behind as partial, still downloadable', async () => {
    mockApi.buildDetails.mockResolvedValue(details({ status: 'failed', summary: ISO.summary }))
    mockApi.buildArtifacts.mockResolvedValue(FOLDERED)
    render(false)
    await settle()

    const text = container.textContent ?? ''
    expect(text).toContain('Partial artifacts')
    expect(text).toContain('Click a name to download it.')
    expect(text).not.toContain('location is shown below')
    expect(headers()).toEqual(['Artifact', 'Name', 'Size'])
    expect(rows()[0][1].querySelector('a')?.getAttribute('href')).toBe(FOLDERED[0].path)
  })

  it("links a local build's file to this server, by its full recorded name", async () => {
    mockApi.buildArtifacts.mockResolvedValue([
      { name: 'Default_RAW/img.raw.gz', type: 'image', path: '/srv/builds/b1/work/Default_RAW/img.raw.gz', size: '1.13 GB' },
    ])
    render(false)
    await settle()

    const a = rows()[0][1].querySelector('a')
    expect(a?.textContent).toBe('img.raw.gz')
    expect(a?.getAttribute('href')).toBe('/api/v1/builds/b1/artifacts/Default_RAW%2Fimg.raw.gz')
    expect(a?.getAttribute('download')).toBe('img.raw.gz')
    expect(a?.hasAttribute('target')).toBe(false)
  })
})
