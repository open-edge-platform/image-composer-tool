// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Author mode stays on while a recompose for an override is in flight: the
// template's own text depends on the selection, not on the overrides, so a
// pending refresh must not turn Author mode (and its removals) off.

import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AdvancedPage } from './AdvancedPage'
import { useStore } from '../store'
import type { ComposeRequest, ComposeResponse, Manifest } from '../api/types'

const mockApi = vi.hoisted(() => ({
  compose: vi.fn(),
  startBuild: vi.fn(),
  listPackageRepos: vi.fn(async () => ({ repos: [] })),
  getEdgePack: vi.fn(async () => null),
  searchPackages: vi.fn(async () => []),
  lookupPackages: vi.fn(async () => ({ packages: [], unavailableRepos: [] })),
  searchStreamUrl: () => '',
}))
vi.mock('../api/client', () => ({ api: mockApi }))

const TEMPLATE = 'ubuntu24/ubuntu24-x86_64-edgepack-unattended-iso.yml'
const TEMPLATE_YAML = 'image:\n  name: edgepack\n  version: "24.04"\nsystemConfig:\n  packages:\n    - vim\n'

const manifest: Manifest = {
  combinations: [
    { vertical: 'platform-enablement', sku: 'edgepack', platform: 'wcl', os: 'ubuntu24', imageType: 'iso', template: TEMPLATE },
  ],
  verticals: [{ id: 'platform-enablement', displayName: 'Platform Enablement' }],
  skus: [{ id: 'edgepack', displayName: 'EdgePack' }],
  platforms: [{ id: 'wcl', displayName: 'WCL' }],
  targets: [{ id: 'ubuntu24', displayName: 'Ubuntu 24.04', os: 'ubuntu', arch: 'x86_64' }],
}

function composeResponse(req: ComposeRequest): ComposeResponse {
  return {
    template: TEMPLATE,
    yaml: 'image:\n  name: edgepack\n',
    templateYaml: TEMPLATE_YAML,
    basePackages: ['vim'],
    summary: {
      vertical: req.vertical, sku: req.sku ?? '', platform: req.platform, os: req.os, imageType: req.imageType,
      imageName: 'edgepack', imageVersion: '24.04', description: '', architecture: 'x86_64', kernelVersion: '',
      packageCount: 1, diskSize: '', partitionCount: 0, partitionTable: '', hostname: '',
    },
  }
}

beforeEach(() => {
  mockApi.compose.mockReset().mockImplementation(async (req: ComposeRequest) => composeResponse(req))
  useStore.setState({
    manifest,
    selection: { vertical: 'platform-enablement', sku: 'edgepack', platform: 'wcl', os: 'ubuntu24', kernel: '', imageType: 'iso' },
  })
  useStore.getState().setCapabilities({ authoring: true })
})

describe('AdvancedPage in Author mode', () => {
  it('stays in Author mode while a recompose for an override is in flight', async () => {
    render(<AdvancedPage active onBuildStarted={() => {}} buildInProgress={false} />)
    await waitFor(() => expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Next' }).disabled).toBe(false))
    for (let i = 0; i < 3; i++) fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    expect(await screen.findByRole('heading', { name: 'Review Template' })).toBeTruthy()

    // The next compose never answers: the refresh stays in flight.
    const calls = mockApi.compose.mock.calls.length
    mockApi.compose.mockImplementation(() => new Promise(() => {}))
    act(() => useStore.getState().setImageName('renamed'))
    await waitFor(() => expect(mockApi.compose.mock.calls.length).toBeGreaterThan(calls))

    expect(screen.getByRole('heading', { name: 'Review Template' })).toBeTruthy()
    expect(screen.queryByRole('heading', { name: 'Review Image Configuration' })).toBeNull()
  })
})
