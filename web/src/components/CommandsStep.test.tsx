// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it } from 'vitest'
import { CommandsStep } from './CommandsStep'
import { useStore } from '../store'
import type { CommandSection } from '../api/types'

const sections: CommandSection[] = [
  { comment: 'Install Intel Graphics Compiler and compute runtime packages for PTL', commands: ['mkdir -p /tmp/gpu-packages', 'wget -q https://example.com/igc.deb -O /tmp/gpu-packages/igc.deb'] },
  { comment: 'Install NPU driver for PTL', commands: ['mkdir -p /tmp/npu-driver'] },
  { commands: ["echo 'ptl' > /etc/hostname"] },
]

// The section titles in the order the step lists them.
const titles = () =>
  screen
    .getAllByRole('button', { name: /^Move section / })
    .map((b) => b.getAttribute('aria-label')!.replace('Move section ', ''))

beforeEach(() => {
  useStore.setState({ commandOrder: null, undoSnapshot: null, redoSnapshot: null, lastEditAt: 0 })
})

describe('CommandsStep', () => {
  it('lists every section collapsed, named after its comment', () => {
    render(<CommandsStep sections={sections} templateName="ptl.yml" />)
    expect(titles()).toEqual([
      'Install Intel Graphics Compiler and compute runtime packages for PTL',
      'Install NPU driver for PTL',
      'Write /etc/hostname',
    ])
    expect(screen.getByText('auto-named')).toBeTruthy()
    expect(screen.getByText('3 sections, 4 commands')).toBeTruthy()
    expect(screen.queryByText('mkdir -p /tmp/gpu-packages')).toBeNull()
    expect((screen.getByRole('button', { name: 'Reset to template order' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it("shows a section's whole commands when expanded", () => {
    render(<CommandsStep sections={sections} />)
    fireEvent.click(screen.getByRole('button', { name: 'Expand Install NPU driver for PTL' }))
    expect(screen.getByText('mkdir -p /tmp/npu-driver')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Expand all' }))
    expect(screen.getByText('wget -q https://example.com/igc.deb -O /tmp/gpu-packages/igc.deb')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Collapse all' }))
    expect(screen.queryByText('mkdir -p /tmp/npu-driver')).toBeNull()
  })

  it('moves a section with Alt+arrow keys, and resets', () => {
    render(<CommandsStep sections={sections} />)
    fireEvent.keyDown(screen.getByRole('button', { name: 'Move section Write /etc/hostname' }), { key: 'ArrowUp', altKey: true })
    expect(titles()).toEqual([
      'Install Intel Graphics Compiler and compute runtime packages for PTL',
      'Write /etc/hostname',
      'Install NPU driver for PTL',
    ])
    expect(useStore.getState().commandOrder).toEqual([[0, 1], [3], [2]])
    expect(screen.getByText('Order changed')).toBeTruthy()
    // Only the section that moved, not the one it passed.
    expect(screen.getAllByText('Moved')).toHaveLength(1)
    expect(within(screen.getByText('Moved').closest('li')!).getByText('Write /etc/hostname')).toBeTruthy()
    // Without Alt the arrows do nothing, so they stay free for scrolling.
    fireEvent.keyDown(screen.getByRole('button', { name: 'Move section Install NPU driver for PTL' }), { key: 'ArrowUp' })
    expect(useStore.getState().commandOrder).toEqual([[0, 1], [3], [2]])

    fireEvent.click(screen.getByRole('button', { name: 'Reset to template order' }))
    expect(useStore.getState().commandOrder).toBeNull()
    expect(screen.queryByText('Order changed')).toBeNull()
  })

  it('drops a dragged section before the one it is dropped on', () => {
    render(<CommandsStep sections={sections} />)
    const handle = screen.getByRole('button', { name: 'Move section Install NPU driver for PTL' })
    const target = screen.getByRole('button', { name: /^Move section Install Intel/ }).closest('li')!
    const dataTransfer = { setData: () => {}, effectAllowed: '' }
    fireEvent.dragStart(handle, { dataTransfer })
    // jsdom lays nothing out, so a drop at y = 0 lands in the row's top half.
    fireEvent.dragOver(target, { dataTransfer, clientY: 0 })
    fireEvent.drop(target, { dataTransfer, clientY: 0 })
    expect(useStore.getState().commandOrder).toEqual([[2], [0, 1], [3]])
  })

  it('reorders commands within a section, which then reads as reordered', () => {
    render(<CommandsStep sections={sections} />)
    fireEvent.click(screen.getByRole('button', { name: /^Expand Install Intel/ }))
    const second = screen.getByRole('button', { name: /^Move command 2 of Install Intel/ })
    fireEvent.keyDown(second, { key: 'ArrowUp', altKey: true })
    expect(useStore.getState().commandOrder).toEqual([[1, 0], [2], [3]])
    expect(screen.getByText('Reordered')).toBeTruthy()
    const rows = within(screen.getByRole('list', { name: 'Commands, in the order they run' })).getAllByText(/gpu-packages/)
    expect(rows.map((r) => r.textContent)).toEqual([
      'wget -q https://example.com/igc.deb -O /tmp/gpu-packages/igc.deb',
      'mkdir -p /tmp/gpu-packages',
    ])
    // A single-command section has nothing to reorder, so no handle.
    fireEvent.click(screen.getByRole('button', { name: 'Expand Install NPU driver for PTL' }))
    expect(screen.queryByRole('button', { name: /^Move command 1 of Install NPU/ })).toBeNull()
  })

  it('ignores a stored order that does not fit the template', () => {
    useStore.setState({ commandOrder: [[0], [1]] })
    render(<CommandsStep sections={sections} />)
    expect(titles()[0]).toMatch(/^Install Intel/)
    expect(screen.queryByText('Order changed')).toBeNull()
  })

  it('undoes a move', () => {
    render(<CommandsStep sections={sections} />)
    fireEvent.keyDown(screen.getByRole('button', { name: 'Move section Install NPU driver for PTL' }), { key: 'ArrowDown', altKey: true })
    expect(useStore.getState().commandOrder).not.toBeNull()
    act(() => useStore.getState().undo())
    expect(useStore.getState().commandOrder).toBeNull()
  })

  it('says when the template runs no commands, and while they load', () => {
    const { rerender } = render(<CommandsStep sections={undefined} />)
    expect(screen.getByText(/Loading the template's commands/)).toBeTruthy()
    rerender(<CommandsStep sections={[]} templateName="plain.yml" />)
    expect(screen.getByText('This template runs no commands of its own')).toBeTruthy()
  })
})
