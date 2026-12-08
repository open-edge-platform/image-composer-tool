// @vitest-environment happy-dom
import { afterEach, describe, expect, it } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { BuildProgress } from './BuildProgress'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLElement | null = null

afterEach(() => {
  act(() => root?.unmount())
  host?.remove()
  root = null
  host = null
})

function render(phase: string, failed = false): HTMLElement {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() =>
    root!.render(
      <BuildProgress phase={phase} install={{ done: 0, total: 0 }} failed={failed} startedAt={Date.now()} />,
    ),
  )
  return host
}

const steps = (el: HTMLElement) => Array.from(el.querySelectorAll('li')).map((li) => li.textContent ?? '')

describe('BuildProgress', () => {
  it.each(['dispatching', 'preparing'])('shows the %s phase as the one Preparing Infra step', (phase) => {
    const el = render(phase)
    expect(steps(el)).toEqual([
      '1Preparing Infra',
      '2Resolving & downloading packages',
      '3Installing packages',
      '4Generating image',
      '5Publishing artifacts',
      '6Done',
    ])
    expect(el.querySelector('.animate-pulse')?.textContent).toBe('1')
  })

  it('shows the dispatch progress bar only while dispatching', () => {
    expect(render('dispatching').textContent).toContain('Claiming a worker and pulling the builder image')
  })

  it('hides the dispatch progress bar once preparing', () => {
    expect(render('preparing').textContent).not.toContain('Claiming a worker')
  })

  it('marks Preparing Infra done once packages start', () => {
    const el = render('packages')
    expect(steps(el).slice(0, 2)).toEqual(['✓Preparing Infra', '2Resolving & downloading packages'])
  })

  it('marks Preparing Infra failed when the build fails there', () => {
    expect(steps(render('preparing', true))[0]).toBe('✕Preparing Infra')
  })
})
