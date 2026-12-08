// @vitest-environment happy-dom
// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Artifacts-table and Compose-details tests for BuildView.
//
// The table lists the build's deliverables: its image and its bill of
// materials. A farm build records everything its pipeline published, so the
// view picks those two out by file name (lib/artifacts.ts), using the same rule
// as the CLI (internal/utils/artifact): an SBOM is an SPDX .json, an image has
// one of ICT's image formats. These tests pin what that means on screen, and
// that the template, an input to the build, stays out of the table and in the
// Compose details panel.
import { act, cleanup, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Artifact } from '../api/types'

const buildDetails = vi.fn()
const buildArtifacts = vi.fn()
const logFileText = vi.fn()
const downloadTemplate = vi.fn()

vi.mock('../api/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../api/client')>()
  return {
    ...actual,
    api: {
      ...actual.api,
      buildDetails: (...a: unknown[]) => buildDetails(...a),
      buildArtifacts: (...a: unknown[]) => buildArtifacts(...a),
      logFileText: (...a: unknown[]) => logFileText(...a),
      downloadTemplate: (...a: unknown[]) => downloadTemplate(...a),
    },
  }
})

type StreamHandlers = { onEvent: (event: string, data: string) => void }
const streams = vi.hoisted(() => ({ last: null as null | { handlers: StreamHandlers } }))
vi.mock('../api/sse', () => ({
  openEventStream: (_url: string, handlers: StreamHandlers) => {
    streams.last = { handlers }
    return { close: () => {} }
  },
}))

// Vitest globals are off here, so RTL's automatic per-test cleanup never registers.
afterEach(cleanup)

const AF = 'https://artifacts.example.com/artifactory/ict-images/worker-01/20261207-1012'

function published(name: string, type = 'image', size = '1 KB'): Artifact {
  return { name, type, path: `${AF}/${name}`, size }
}

const IMAGE = published('minimal/minimal-os-image-ubuntu-24.04.raw.gz', 'image', '1.13 GB')
const SBOM = published('minimal/spdx_manifest_deb_minimal-os-image-ubuntu_20261207_101544.json', 'sbom', '204 KB')

const SUMMARY = {
  vertical: 'fed-aero', sku: '', platform: 'ptl', os: 'ubuntu24', imageType: 'raw',
  imageName: 'minimal-os-image-ubuntu', imageVersion: '24.04', description: '', architecture: 'x86_64',
  kernelVersion: '', packageCount: 128,
}

const DETAILS = {
  buildId: 'abc',
  status: 'success',
  command: 'docker run --privileged … container-build.sh --template minimal.yml',
  template: 'ubuntu24-x86_64-minimal-raw.yml',
  templateUrl: '/api/v1/builds/abc/template',
  workDir: '/var/tmp/ict/builds/abc/work',
  cacheDir: '/var/tmp/ict/builds/abc/cache',
  hasLogFile: true,
}

async function renderBuildView(isActive: boolean) {
  const { BuildView } = await import('./BuildView')
  let result!: ReturnType<typeof render>
  await act(async () => {
    result = render(
      <BuildView
        buildId="abc"
        onRetry={async () => {}}
        retrying={false}
        retryError={null}
        onStatusChange={() => {}}
        isActive={isActive}
      />,
    )
  })
  await act(async () => { await Promise.resolve() })
  return result
}

// rows returns each table row's cells: kind, file name, size.
function rows(): string[][] {
  const table = screen.queryByRole('table')
  if (!table) return []
  return within(table).getAllByRole('row').slice(1).map((r) =>
    within(r).getAllByRole('cell').map((c) => c.textContent?.trim() ?? ''))
}

async function openDetails() {
  await act(async () => {
    screen.getByRole('button', { name: /Compose details/ }).click()
  })
}

beforeEach(() => {
  streams.last = null
  buildDetails.mockReset().mockResolvedValue({ ...DETAILS, summary: SUMMARY })
  buildArtifacts.mockReset().mockResolvedValue([IMAGE, SBOM])
  logFileText.mockReset().mockResolvedValue('')
  downloadTemplate.mockReset().mockResolvedValue(undefined)
  HTMLElement.prototype.scrollTo = () => {}
})

describe('BuildView: what the Artifacts table lists', () => {
  it('shows each row as kind, file name, then size, image first', async () => {
    buildArtifacts.mockResolvedValue([SBOM, IMAGE])
    await renderBuildView(false)
    expect(rows()).toEqual([
      ['Image', 'minimal-os-image-ubuntu-24.04.raw.gz', '1.13 GB'],
      ['Bill of Materials', 'spdx_manifest_deb_minimal-os-image-ubuntu_20261207_101544.json', '204 KB'],
    ])
  })

  // A farm build's files are in the farm's artifact store, which serves them
  // itself; this server has no copy.
  it('links each file name to where the farm published it, in a new tab', async () => {
    await renderBuildView(false)
    const links = within(screen.getByRole('table')).getAllByRole('link')
    expect(links.map((a) => a.getAttribute('href'))).toEqual([IMAGE.path, SBOM.path])
    for (const a of links) {
      expect(a.getAttribute('target')).toBe('_blank')
      expect(a.getAttribute('rel')).toBe('noopener noreferrer')
    }
    expect(links[0].getAttribute('title')).toBe('Download minimal-os-image-ubuntu-24.04.raw.gz from Artifactory')
  })

  it('links a file with no published URL through the server, by its full recorded name', async () => {
    const local: Artifact = {
      name: 'minimal/minimal-os-image-ubuntu-24.04.raw.gz', type: 'image', size: '1.13 GB',
      path: '/var/tmp/ict/builds/abc/work/minimal/minimal-os-image-ubuntu-24.04.raw.gz',
    }
    buildArtifacts.mockResolvedValue([local])
    await renderBuildView(false)
    const link = within(screen.getByRole('table')).getByRole('link')
    expect(link.getAttribute('href')).toBe('/api/v1/builds/abc/artifacts/minimal%2Fminimal-os-image-ubuntu-24.04.raw.gz')
    expect(link.getAttribute('download')).toBe('minimal-os-image-ubuntu-24.04.raw.gz')
    expect(link.getAttribute('target')).toBeNull()
  })

  it('lists the same rows when a build completes live as when it is reopened', async () => {
    const reopened = await renderBuildView(false)
    const fromHistory = rows()
    reopened.unmount()

    buildDetails.mockResolvedValue({ ...DETAILS, status: 'running', summary: SUMMARY })
    buildArtifacts.mockResolvedValue([])
    await renderBuildView(true)
    expect(streams.last).not.toBeNull()
    // On completion the view also refreshes the list from the server, which by
    // then has the build's artifacts.
    buildDetails.mockResolvedValue({ ...DETAILS, summary: SUMMARY })
    buildArtifacts.mockResolvedValue([IMAGE, SBOM])
    await act(async () => {
      streams.last!.handlers.onEvent('complete', JSON.stringify({ status: 'success', artifacts: [IMAGE, SBOM] }))
      await Promise.resolve()
    })
    expect(rows()).toEqual(fromHistory)
    expect(fromHistory.map((r) => r[0])).toEqual(['Image', 'Bill of Materials'])
  })

  it('does not relabel an SBOM as an image when it is the only artifact', async () => {
    buildArtifacts.mockResolvedValue([SBOM])
    await renderBuildView(false)
    expect(rows()).toEqual([['Bill of Materials', expect.stringContaining('spdx_manifest_'), '204 KB']])
  })

  // The pipeline publishes its whole staging directory, and records made before
  // the server classified what it published type all of it "image". Neither
  // that type nor a name containing "sbom" makes a file a deliverable.
  it('leaves out files that are neither an image nor an SPDX document, whatever their recorded type', async () => {
    buildArtifacts.mockResolvedValue([
      published('UPLOAD-MANIFEST.txt'),
      published('image-composer-tool.log', 'unknown'),
      published('debug-state.tar.gz'),
      published('minimal/sbom-metadata.yaml', 'sbom'),
      IMAGE,
      SBOM,
    ])
    await renderBuildView(false)
    expect(rows().map((r) => r[1])).toEqual([
      'minimal-os-image-ubuntu-24.04.raw.gz',
      'spdx_manifest_deb_minimal-os-image-ubuntu_20261207_101544.json',
    ])
  })

  // Why the table goes by file name: an ISO build also publishes the root
  // filesystem .img it assembled the ISO from, and both are images by format.
  // The build's imageType says which one the user asked for.
  it("shows an ISO build's .iso as its image, not the root filesystem it was built from", async () => {
    buildDetails.mockResolvedValue({ ...DETAILS, summary: { ...SUMMARY, imageType: 'iso' } })
    buildArtifacts.mockResolvedValue([
      published('Default_ISO/edge-os-1.0.0.iso', 'image', '2.4 GB'),
      published('Default_ISO/edge-os-rootfs.img', 'image', '6.1 GB'),
      published('Default_ISO/spdx_manifest_deb_edge-os_20261207_101544.json', 'sbom'),
    ])
    await renderBuildView(false)
    expect(rows().map((r) => r.slice(0, 2))).toEqual([
      ['Image', 'edge-os-1.0.0.iso'],
      ['Bill of Materials', 'spdx_manifest_deb_edge-os_20261207_101544.json'],
    ])
  })

  it('is headed Partial artifacts after a failed build', async () => {
    buildDetails.mockResolvedValue({ ...DETAILS, status: 'failed', errMsg: 'boom', summary: SUMMARY })
    await renderBuildView(false)
    expect(screen.getByRole('heading', { name: 'Partial artifacts' })).toBeTruthy()
    expect(screen.getAllByRole('columnheader').map((h) => h.textContent?.trim())).toEqual(['Artifact', 'Name', 'Size'])
  })
})

describe('BuildView: the template is in Compose details, not in the table', () => {
  it('does not list the template in the artifacts table', async () => {
    await renderBuildView(false)
    expect(rows().map((r) => r[1])).not.toContain(DETAILS.template)
    // Collapsed panel: the template name appears nowhere on the page yet.
    expect(screen.queryByText(DETAILS.template)).toBeNull()
  })

  it('shows no artifacts table for a build with no outputs of its own', async () => {
    buildArtifacts.mockResolvedValue([])
    await renderBuildView(false)
    expect(screen.getByRole('button', { name: /Compose details/ })).toBeTruthy()
    expect(screen.queryByRole('table')).toBeNull()
  })

  it('shows a Template line whose button downloads the template', async () => {
    await renderBuildView(false)
    expect(screen.getByText(/template, paths/)).toBeTruthy()
    await openDetails()
    const line = screen.getByText('Template').parentElement as HTMLElement
    expect(within(line).getByText(DETAILS.template)).toBeTruthy()
    await act(async () => {
      within(line).getByRole('button', { name: /Download template/ }).click()
    })
    expect(downloadTemplate).toHaveBeenCalledWith('abc', DETAILS.template)
    // The template appears once: in the panel, not in the table as well.
    expect(screen.getAllByText(DETAILS.template)).toHaveLength(1)
  })

  // A YAML-submitted build has no summary but still ran against a template, so
  // the panel is offered for the Template line alone.
  it('offers the panel and the template for a build with no summary', async () => {
    buildDetails.mockResolvedValue(DETAILS)
    await renderBuildView(false)
    await openDetails()
    expect(screen.queryByText('Basic Selection')).toBeNull()
    expect(screen.getByText(DETAILS.template)).toBeTruthy()
  })

  it('does not show the raw command in the expanded details panel', async () => {
    await renderBuildView(false)
    await openDetails()
    expect(screen.queryByText(DETAILS.command)).toBeNull()
    expect(screen.queryByText('Command')).toBeNull()
  })

  it('lists each Advanced-tab change by name, capping long lists behind Show more', async () => {
    const packages = Array.from({ length: 11 }, (_, i) => `pkg-${i}`)
    buildDetails.mockResolvedValue({
      ...DETAILS,
      summary: {
        ...SUMMARY,
        advanced: {
          imageName: 'my-image',
          packages,
          repos: ['intel-gpu'],
          disk: { size: '32GiB', partitionTable: 'gpt', partitions: [{ id: 'root', fsType: 'ext4', mountPoint: '/' }] },
          newUsers: ['alice'],
        },
      },
    })
    await renderBuildView(false)
    await openDetails()
    // Open by default: the entries are listed without expanding the card.
    const toggle = screen.getByRole('button', { name: /Advanced customization/ })
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(toggle.textContent).toContain('image name, 11 packages, 1 repo, disk layout, 1 new user')
    expect(screen.getByText('my-image')).toBeTruthy()
    expect(screen.getByText('intel-gpu')).toBeTruthy()
    expect(screen.getByText('alice')).toBeTruthy()
    expect(screen.getByText('root · ext4 · /')).toBeTruthy()
    expect(screen.getByText('pkg-7')).toBeTruthy()
    expect(screen.queryByText('pkg-8')).toBeNull()
    await act(async () => {
      screen.getByRole('button', { name: 'Show 3 more' }).click()
    })
    expect(screen.getByText('pkg-10')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Show less' })).toBeTruthy()
  })
})
