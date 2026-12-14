// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// The CMD Config step's order reaches the compose request and the build, and
// the template's own order is never sent.

import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AdvancedPage } from './AdvancedPage'
import { useStore } from '../store'
import type { ComposeRequest, ComposeResponse, Manifest } from '../api/types'

const mockApi = vi.hoisted(() => ({
  compose: vi.fn(),
  startBuild: vi.fn(async () => ({ buildId: 'b1' })),
  listPackageRepos: vi.fn(async () => ({ repos: [] })),
  getEdgePack: vi.fn(async () => null),
  searchPackages: vi.fn(async () => []),
  lookupPackages: vi.fn(async () => ({ packages: [], unavailableRepos: [] })),
  searchStreamUrl: () => '',
}))
vi.mock('../api/client', () => ({ api: mockApi }))

const TEMPLATE = 'ubuntu24-x86_64-minimal-ptl-pv-raw.yml'

const manifest: Manifest = {
  combinations: [{ vertical: 'platform-enablement', sku: 'ptl', platform: 'ptl', os: 'ubuntu24', imageType: 'raw', template: TEMPLATE }],
  verticals: [{ id: 'platform-enablement', displayName: 'Platform Enablement' }],
  skus: [{ id: 'ptl', displayName: 'PTL' }],
  platforms: [{ id: 'ptl', displayName: 'PTL' }],
  targets: [{ id: 'ubuntu24', displayName: 'Ubuntu 24.04', os: 'ubuntu', arch: 'x86_64' }],
}

function composeResponse(req: ComposeRequest): ComposeResponse {
  return {
    template: TEMPLATE,
    yaml: 'image:\n  name: ptl\n',
    summary: {
      vertical: req.vertical, sku: req.sku ?? '', platform: req.platform, os: req.os, imageType: req.imageType,
      imageName: 'ptl', imageVersion: '24.04', description: '', architecture: 'x86_64', kernelVersion: '',
      packageCount: 1, diskSize: '', partitionCount: 0, partitionTable: '', hostname: '',
      advanced: req.commands ? { commandsReordered: true } : undefined,
    },
    // Always the template's own order, whatever the request asked for.
    commandSections: [
      { comment: 'Install Intel Graphics Compiler', commands: ['mkdir -p /tmp/gpu', 'dpkg -i /tmp/gpu/*.deb'] },
      { comment: 'Install NPU driver for PTL', commands: ['mkdir -p /tmp/npu'] },
    ],
  }
}

beforeEach(() => {
  mockApi.compose.mockReset().mockImplementation(async (req: ComposeRequest) => composeResponse(req))
  mockApi.startBuild.mockClear()
  useStore.setState({
    manifest,
    commandOrder: null,
    selection: { vertical: 'platform-enablement', sku: 'ptl', platform: 'ptl', os: 'ubuntu24', kernel: '', imageType: 'raw' },
  })
})

describe('AdvancedPage CMD Config', () => {
  it('sends the new order with the compose and the build', async () => {
    render(<AdvancedPage active onBuildStarted={() => {}} buildInProgress={false} />)
    await waitFor(() => expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Next' }).disabled).toBe(false))
    expect(mockApi.compose.mock.calls.every(([req]) => req.commands === undefined)).toBe(true)

    // The step sits after Disk.
    for (let i = 0; i < 3; i++) fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    expect(screen.getByRole('heading', { name: 'CMD Config' })).toBeTruthy()
    fireEvent.keyDown(screen.getByRole('button', { name: 'Move section Install NPU driver for PTL' }), {
      key: 'ArrowUp',
      altKey: true,
    })
    await waitFor(() =>
      expect(mockApi.compose).toHaveBeenLastCalledWith(
        expect.objectContaining({ commands: ['mkdir -p /tmp/npu', 'mkdir -p /tmp/gpu', 'dpkg -i /tmp/gpu/*.deb'] }),
      ),
    )

    fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    expect(await screen.findByText('command order', { exact: false })).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: 'Compose Image' }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Compose Image' }))
    await waitFor(() => expect(mockApi.startBuild).toHaveBeenCalledTimes(1))
    expect((mockApi.startBuild.mock.calls[0] as unknown[])[0]).toMatchObject({
      commands: ['mkdir -p /tmp/npu', 'mkdir -p /tmp/gpu', 'dpkg -i /tmp/gpu/*.deb'],
    })
  })

  it('keeps a section open through the recompose a move triggers', async () => {
    render(<AdvancedPage active onBuildStarted={() => {}} buildInProgress={false} />)
    await waitFor(() => expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Next' }).disabled).toBe(false))
    for (let i = 0; i < 3; i++) fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    fireEvent.click(screen.getByRole('button', { name: 'Expand Install Intel Graphics Compiler' }))
    const calls = mockApi.compose.mock.calls.length
    fireEvent.keyDown(screen.getByRole('button', { name: 'Move section Install NPU driver for PTL' }), {
      key: 'ArrowUp',
      altKey: true,
    })
    await waitFor(() => expect(mockApi.compose.mock.calls.length).toBeGreaterThan(calls))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Next' })).toBeTruthy())
    expect(screen.getByText('dpkg -i /tmp/gpu/*.deb')).toBeTruthy()
  })

  it("sends nothing once the order is back to the template's", async () => {
    render(<AdvancedPage active onBuildStarted={() => {}} buildInProgress={false} />)
    await waitFor(() => expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Next' }).disabled).toBe(false))
    for (let i = 0; i < 3; i++) fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    const handle = () => screen.getByRole('button', { name: 'Move section Install NPU driver for PTL' })
    fireEvent.keyDown(handle(), { key: 'ArrowUp', altKey: true })
    await waitFor(() => expect(mockApi.compose).toHaveBeenLastCalledWith(expect.objectContaining({ commands: expect.any(Array) })))
    fireEvent.keyDown(handle(), { key: 'ArrowDown', altKey: true })
    await waitFor(() => expect(mockApi.compose).toHaveBeenLastCalledWith(expect.objectContaining({ commands: undefined })))
  })
})
