// @vitest-environment happy-dom
// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Retry compose resubmits the failed build on the server (POST /builds/{id}/retry),
// which keeps its logins, added users and other overrides. It must not rebuild
// the request client-side or ask for logins again.
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'
import type { BuildDetails, Manifest } from './api/types'

// Vitest globals are off here, so RTL's automatic per-test cleanup never registers.
afterEach(cleanup)

vi.mock('./api/sse', () => ({ openEventStream: () => ({ close: () => {} }) }))

const mockApi = vi.hoisted(() => ({
  getManifest: vi.fn(),
  // The Help menu in the nav asks for the server's version.
  getVersion: vi.fn(() => new Promise(() => {})),
  listBuilds: vi.fn(),
  buildDetails: vi.fn(),
  buildArtifacts: vi.fn(async () => []),
  logFileText: vi.fn(async () => 'build log'),
  logsUrl: (id: string) => `/api/v1/builds/${id}/logs`,
  compose: vi.fn(),
  startBuild: vi.fn(),
  retryBuild: vi.fn(),
  cancelBuild: vi.fn(),
  // What the Packages step loads.
  listPackageRepos: vi.fn(async () => ({ repos: [] })),
  getEdgePack: vi.fn(async () => null),
  searchPackages: vi.fn(async () => []),
  searchStreamUrl: () => '',
}))
vi.mock('./api/client', () => ({ api: mockApi }))

const TEMPLATE = 'ubuntu24/ubuntu24-x86_64-edgepack-unattended-iso.yml'

const manifest: Manifest = {
  combinations: [
    { vertical: 'platform-enablement', sku: 'edgepack-desktop', platform: 'ptl', os: 'ubuntu24', imageType: 'iso', template: TEMPLATE },
  ],
  verticals: [{ id: 'platform-enablement', displayName: 'Platform Enablement' }],
  skus: [{ id: 'edgepack-desktop', displayName: 'EdgePack Minimal Desktop' }],
  platforms: [{ id: 'ptl', displayName: 'PTL (Panther Lake)' }],
  targets: [{ id: 'ubuntu24', displayName: 'Ubuntu 24.04', os: 'ubuntu', arch: 'x86_64' }],
}

const selection = { vertical: 'platform-enablement', sku: 'edgepack-desktop', platform: 'ptl', os: 'ubuntu24', imageType: 'iso' }

const summary = {
  ...selection,
  imageName: 'edgepack', imageVersion: '24.04', description: '', architecture: 'x86_64', kernelVersion: '',
  packageCount: 1, diskSize: '', partitionCount: 0, partitionTable: '', hostname: '',
}

beforeEach(() => {
  mockApi.getManifest.mockReset().mockResolvedValue(manifest)
  mockApi.listBuilds.mockReset().mockResolvedValue({
    builds: [{ id: 'b1', status: 'failed', template: TEMPLATE, createdAt: new Date().toISOString(), summary }],
    maxConcurrent: 4,
    clockOffsetMs: 0,
  })
  mockApi.buildDetails.mockReset().mockImplementation(async (id: string) =>
    ({ buildId: id, status: 'failed', template: TEMPLATE, errMsg: 'boom', summary }) as unknown as BuildDetails,
  )
  mockApi.startBuild.mockReset()
  mockApi.compose.mockReset()
  mockApi.retryBuild.mockReset().mockResolvedValue({ buildId: 'b2', status: 'not-started', logsUrl: '' })
})

// Opens the Compose Image tab, where the failed build is shown, and clicks Retry.
async function retryFailedBuild() {
  render(<App />)
  fireEvent.click((await screen.findAllByRole('button', { name: 'Compose Image' }))[0])
  fireEvent.click(await screen.findByRole('button', { name: /Retry compose/ }))
}

describe('Retry compose', () => {
  it('resubmits the failed build by id without asking for logins again', async () => {
    await retryFailedBuild()

    await waitFor(() => expect(mockApi.retryBuild).toHaveBeenCalledWith('b1'))
    expect(mockApi.compose).not.toHaveBeenCalled()
    expect(mockApi.startBuild).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('shows why a retry could not start', async () => {
    mockApi.retryBuild.mockReset().mockRejectedValue(new Error('this build predates retry support'))
    await retryFailedBuild()

    expect(await screen.findByText(/Could not start a new compose: this build predates retry support/)).toBeTruthy()
  })
})
