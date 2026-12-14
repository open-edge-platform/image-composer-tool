// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// The Advanced tab's CMD Config step: the matched template's own commands,
// grouped by the comments that describe them, in an accordion the user can
// reorder. Sections move as a whole; a command moves within its section.
// Drag and drop for the mouse, Alt+Up/Down on a drag handle for the keyboard.

import { useEffect, useMemo, useState, type DragEvent, type KeyboardEvent } from 'react'
import { useStore } from '../store'
import type { CommandSection } from '../api/types'
import {
  isReordered,
  labelSection,
  move,
  movedItems,
  orderFits,
  sectionOf,
  templateOrder,
  type CommandOrder,
} from '../lib/commands'

// What is being dragged: a section by its position, or a command by its
// section's position and its own within it.
type Drag = { section: number; command?: number }
// Where it would land: before or after the row at this position.
type Drop = Drag & { after: boolean }

export function CommandsStep({
  sections,
  templateName,
}: {
  // The template's own commands, in its own order. Undefined until a compose
  // lands.
  sections: CommandSection[] | undefined
  templateName?: string
}) {
  const stored = useStore((s) => s.commandOrder)
  const setCommandOrder = useStore((s) => s.setCommandOrder)
  const resetCommandOrder = useStore((s) => s.resetCommandOrder)

  const original = useMemo(() => templateOrder(sections ?? []), [sections])
  // A stored order that no longer fits the template (it changed under it) is
  // ignored rather than half-applied.
  const order: CommandOrder = sections && stored && orderFits(sections, stored) ? stored : original
  const owner = useMemo(() => sectionOf(sections ?? []), [sections])
  const labels = useMemo(() => (sections ?? []).map(labelSection), [sections])
  const reordered = isReordered(order)
  // What the user has moved this visit: sections by their index in the
  // template, commands by their index in its flat list. Only breaks ties in
  // which rows read as moved (see movedItems), so losing it is harmless.
  const [touchedSections, setTouchedSections] = useState<Set<number>>(new Set())
  const [touchedCommands, setTouchedCommands] = useState<Set<number>>(new Set())
  const movedSections = useMemo(
    () => movedItems(order.map((entry) => owner[entry[0]]), touchedSections),
    [order, owner, touchedSections],
  )

  // Open sections, by their index in the template, so a section stays open
  // wherever it moves. Everything starts collapsed, and again for different
  // commands (a new template), not for a recompose that returns the same ones.
  const [open, setOpen] = useState<Set<number>>(new Set())
  const sectionsKey = JSON.stringify(sections ?? null)
  useEffect(() => {
    setOpen(new Set())
    setTouchedSections(new Set())
    setTouchedCommands(new Set())
  }, [sectionsKey])
  const [drag, setDrag] = useState<Drag | null>(null)
  const [drop, setDrop] = useState<Drop | null>(null)
  // Read out by screen readers after a keyboard move.
  const [announcement, setAnnouncement] = useState('')

  if (!sections) {
    return (
      <div>
        <StepHeader />
        <p className="rounded-md border border-slate-200 bg-slate-50 px-3 py-6 text-center text-sm text-slate-500">
          Loading the template's commands...
        </p>
      </div>
    )
  }

  if (sections.length === 0) {
    return (
      <div>
        <StepHeader />
        <div className="rounded-md border border-dashed border-slate-300 bg-slate-50 px-6 py-10 text-center">
          <p className="text-sm font-semibold text-[#00285a]">This template runs no commands of its own</p>
          <p className="mx-auto mt-1 max-w-md text-xs text-slate-500">
            A template can list shell commands under <span className="font-mono">systemConfig.configurations</span> to run
            inside the image while it is built. {templateName ? <span className="font-mono">{templateName}</span> : 'This one'}{' '}
            lists none, so there is nothing to arrange here.
          </p>
        </div>
      </div>
    )
  }

  const sectionIndex = (pos: number) => owner[order[pos][0]]
  const total = order.flat().length

  const moveSection = (from: number, to: number) => {
    if (from === to) return
    const s = owner[order[from][0]]
    setTouchedSections((prev) => new Set(prev).add(s))
    setCommandOrder(move(order, from, to))
  }
  const moveCommand = (section: number, from: number, to: number) => {
    if (from === to) return
    const c = order[section][from]
    setTouchedCommands((prev) => new Set(prev).add(c))
    setCommandOrder(order.map((entry, i) => (i === section ? move(entry, from, to) : entry)))
  }

  // The landing index for a drop before/after `target`, in the list without
  // the dragged item.
  const landing = (from: number, target: number, after: boolean) => {
    const to = target + (after ? 1 : 0)
    return to > from ? to - 1 : to
  }

  const onDragStart = (e: DragEvent, d: Drag) => {
    e.stopPropagation()
    e.dataTransfer.effectAllowed = 'move'
    // Firefox starts a drag only once something is set.
    e.dataTransfer.setData('text/plain', '')
    setDrag(d)
  }
  // Only the kind of row being dragged takes it: sections among sections, a
  // command among its own section's commands.
  const accepts = (d: Drag) =>
    drag !== null &&
    (drag.command === undefined ? d.command === undefined : d.command !== undefined && d.section === drag.section)
  const onDragOver = (e: DragEvent, d: Drag) => {
    if (!accepts(d)) return
    e.preventDefault()
    e.stopPropagation()
    const r = e.currentTarget.getBoundingClientRect()
    const after = e.clientY > r.top + r.height / 2
    if (drop?.section !== d.section || drop.command !== d.command || drop.after !== after) setDrop({ ...d, after })
  }
  const onDrop = (e: DragEvent, d: Drag) => {
    if (!accepts(d) || !drag) return
    e.preventDefault()
    e.stopPropagation()
    const r = e.currentTarget.getBoundingClientRect()
    const after = e.clientY > r.top + r.height / 2
    if (drag.command === undefined) moveSection(drag.section, landing(drag.section, d.section, after))
    else moveCommand(drag.section, drag.command, landing(drag.command, d.command!, after))
    setDrag(null)
    setDrop(null)
  }
  const onDragEnd = () => {
    setDrag(null)
    setDrop(null)
  }

  const onHandleKey = (e: KeyboardEvent, d: Drag) => {
    if (!e.altKey || (e.key !== 'ArrowUp' && e.key !== 'ArrowDown')) return
    e.preventDefault()
    const by = e.key === 'ArrowUp' ? -1 : 1
    if (d.command === undefined) {
      const to = d.section + by
      if (to < 0 || to >= order.length) return
      moveSection(d.section, to)
      setAnnouncement(`${labels[sectionIndex(d.section)].title} moved to position ${to + 1} of ${order.length}`)
      focusHandle({ section: to })
    } else {
      const to = d.command + by
      if (to < 0 || to >= order[d.section].length) return
      moveCommand(d.section, d.command, to)
      setAnnouncement(`Command moved to position ${to + 1} of ${order[d.section].length}`)
      focusHandle({ section: d.section, command: to })
    }
  }

  const toggle = (s: number) =>
    setOpen((prev) => {
      const next = new Set(prev)
      if (next.has(s)) next.delete(s)
      else next.add(s)
      return next
    })
  const allOpen = open.size === sections.length

  const indicator = (d: Drag) =>
    drop && drop.section === d.section && drop.command === d.command
      ? drop.after
        ? 'shadow-[0_3px_0_0_#0071c5]'
        : 'shadow-[0_-3px_0_0_#0071c5]'
      : ''

  return (
    <div>
      <div className="mb-4 flex flex-wrap items-start justify-between gap-3">
        <StepHeader />
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => setOpen(allOpen ? new Set() : new Set(sections.map((_, i) => i)))}
            className="rounded-md border border-slate-300 px-3 py-1 text-xs font-medium text-slate-600 hover:border-slate-400 hover:bg-slate-50"
          >
            {allOpen ? 'Collapse all' : 'Expand all'}
          </button>
          <button
            type="button"
            onClick={resetCommandOrder}
            disabled={!reordered}
            className="rounded-md border border-slate-300 px-3 py-1 text-xs font-medium text-slate-600 hover:border-slate-400 hover:bg-slate-50 disabled:cursor-not-allowed disabled:opacity-40"
          >
            Reset to template order
          </button>
        </div>
      </div>

      <div className="mb-3 flex flex-wrap items-center gap-2 rounded-md border border-slate-200 bg-slate-50 px-3 py-2 text-xs text-slate-500">
        {templateName && (
          <>
            <span className="font-mono text-[#00285a]">{templateName}</span>
            <span aria-hidden>|</span>
          </>
        )}
        <span>
          {sections.length} {sections.length === 1 ? 'section' : 'sections'}, {total} {total === 1 ? 'command' : 'commands'}
        </span>
        {reordered && (
          <span className="ml-auto rounded-full bg-amber-100 px-2 py-0.5 font-semibold text-amber-700">Order changed</span>
        )}
      </div>

      {reordered && (
        <p className="mb-3 rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
          Commands often depend on the ones before them, such as a download before the install that uses it. Check the new
          order still makes sense: a command that runs too early fails the build.
        </p>
      )}

      <ol className="space-y-2" aria-label="Commands, in the order they run">
        {order.map((entry, pos) => {
          const s = sectionIndex(pos)
          const label = labels[s]
          const isOpen = open.has(s)
          const moved = movedSections.has(s)
          const inner = entry.some((v, j) => v !== original[s][j])
          const movedCommands = inner ? movedItems(entry, touchedCommands) : new Set<number>()
          const d: Drag = { section: pos }
          return (
            <li
              key={s}
              onDragOver={(e) => onDragOver(e, d)}
              onDrop={(e) => onDrop(e, d)}
              className={
                'rounded-md border bg-white transition-shadow ' +
                (moved || inner ? 'border-amber-300 ' : 'border-slate-200 ') +
                (drag?.command === undefined && drag?.section === pos ? 'opacity-50 ' : '') +
                indicator(d)
              }
            >
              <div className="flex items-center gap-3 px-3 py-2.5">
                <DragHandle
                  label={`Move section ${label.title}`}
                  data={d}
                  onDragStart={(e) => onDragStart(e, d)}
                  onDragEnd={onDragEnd}
                  onKeyDown={(e) => onHandleKey(e, d)}
                />
                <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-[#e6f2fa] text-[11px] font-bold text-[#0071c5]">
                  {pos + 1}
                </span>
                <button
                  type="button"
                  onClick={() => toggle(s)}
                  aria-expanded={isOpen}
                  aria-controls={`cmd-section-${s}`}
                  title={sections[s].comment || label.title}
                  className="flex min-w-0 flex-1 items-center gap-2 text-left"
                >
                  <span className="truncate text-sm font-semibold text-[#00285a]">{label.title}</span>
                  {label.hint && <span className="hidden shrink-0 text-xs text-slate-400 sm:inline">{label.hint}</span>}
                  {label.autoNamed && (
                    <span
                      title="This command has no comment in the template, so its name was made from the command"
                      className="shrink-0 rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-medium text-slate-500"
                    >
                      auto-named
                    </span>
                  )}
                </button>
                {(moved || inner) && (
                  <span className="shrink-0 rounded-full bg-amber-100 px-2 py-0.5 text-[10px] font-semibold text-amber-700">
                    {moved ? 'Moved' : 'Reordered'}
                  </span>
                )}
                <span className="shrink-0 rounded-full bg-slate-100 px-2 py-0.5 text-[11px] font-medium text-slate-500">
                  {entry.length} {entry.length === 1 ? 'command' : 'commands'}
                </span>
                <button
                  type="button"
                  onClick={() => toggle(s)}
                  aria-label={`${isOpen ? 'Collapse' : 'Expand'} ${label.title}`}
                  className="rounded p-1 text-slate-400 hover:bg-slate-100 hover:text-[#0071c5]"
                >
                  <svg
                    className={'h-4 w-4 transition-transform ' + (isOpen ? 'rotate-90' : '')}
                    viewBox="0 0 20 20"
                    fill="currentColor"
                    aria-hidden
                  >
                    <path d="M7.3 4.3a1 1 0 0 1 1.4 0l5 5a1 1 0 0 1 0 1.4l-5 5a1 1 0 0 1-1.4-1.4L11.6 10 7.3 5.7a1 1 0 0 1 0-1.4z" />
                  </svg>
                </button>
              </div>
              {isOpen && (
                <div id={`cmd-section-${s}`} className="border-t border-slate-100 px-3 pb-3 pt-2">
                  {label.notes.map((n, k) => (
                    <p key={k} className="mb-2 text-xs text-slate-500">
                      {n}
                    </p>
                  ))}
                  <ol className="space-y-1.5">
                    {entry.map((i, j) => {
                      const c: Drag = { section: pos, command: j }
                      const changed = movedCommands.has(i)
                      return (
                        <li
                          key={i}
                          onDragOver={(e) => onDragOver(e, c)}
                          onDrop={(e) => onDrop(e, c)}
                          className={
                            'group flex items-start gap-2 rounded-md border p-1 hover:border-slate-200 hover:bg-slate-50 ' +
                            (changed ? 'border-amber-200 bg-amber-50/40 ' : 'border-transparent ') +
                            (drag?.section === pos && drag.command === j ? 'opacity-50 ' : '') +
                            indicator(c)
                          }
                        >
                          {entry.length > 1 ? (
                            <DragHandle
                              small
                              label={`Move command ${j + 1} of ${label.title}`}
                              data={c}
                              onDragStart={(e) => onDragStart(e, c)}
                              onDragEnd={onDragEnd}
                              onKeyDown={(e) => onHandleKey(e, c)}
                            />
                          ) : (
                            <span className="w-5 shrink-0" />
                          )}
                          <span className="mt-2 w-8 shrink-0 text-right font-mono text-[11px] text-slate-400">
                            {pos + 1}.{j + 1}
                          </span>
                          <pre className="min-w-0 flex-1 whitespace-pre-wrap break-all rounded bg-slate-900 px-3 py-2 font-mono text-xs leading-relaxed text-slate-100">
                            {sections[s].commands[original[s].indexOf(i)]}
                          </pre>
                          <CopyButton text={sections[s].commands[original[s].indexOf(i)]} />
                        </li>
                      )
                    })}
                  </ol>
                </div>
              )}
            </li>
          )
        })}
      </ol>

      <p className="mt-4 text-xs text-slate-400">
        Drag a section by its handle to change when it runs, or open it to reorder its commands. With the keyboard, focus a
        handle and press <kbd className="rounded border border-slate-300 px-1">Alt</kbd>+
        <kbd className="rounded border border-slate-300 px-1">Up</kbd> or{' '}
        <kbd className="rounded border border-slate-300 px-1">Down</kbd>.
      </p>
      <p className="sr-only" aria-live="polite">
        {announcement}
      </p>
    </div>
  )
}

function StepHeader() {
  return (
    <div>
      <h2 className="mb-1 text-lg font-bold text-[#00285a]">CMD Config</h2>
      <p className="max-w-2xl text-sm text-slate-500">
        The commands this template runs inside the image while it is built, top to bottom. Drag a section, or a command
        within one, to change when it runs.
      </p>
    </div>
  )
}

// focusHandle puts focus back on a handle after a keyboard move re-renders the
// list, so repeated Alt+Up/Down keep moving the same row.
function focusHandle(d: Drag) {
  requestAnimationFrame(() => {
    const sel = `[data-drag-section="${d.section}"]` + (d.command === undefined ? ':not([data-drag-command])' : `[data-drag-command="${d.command}"]`)
    document.querySelector<HTMLElement>(sel)?.focus()
  })
}

function DragHandle({
  label,
  data,
  small = false,
  onDragStart,
  onDragEnd,
  onKeyDown,
}: {
  label: string
  data: Drag
  small?: boolean
  onDragStart: (e: DragEvent) => void
  onDragEnd: () => void
  onKeyDown: (e: KeyboardEvent) => void
}) {
  return (
    <button
      type="button"
      draggable
      aria-label={label}
      title="Drag to reorder, or press Alt+Up or Alt+Down"
      data-drag-section={data.section}
      data-drag-command={data.command}
      onDragStart={onDragStart}
      onDragEnd={onDragEnd}
      onKeyDown={onKeyDown}
      className={
        'shrink-0 cursor-grab rounded text-slate-300 hover:bg-slate-100 hover:text-slate-500 focus:outline-none focus:ring-1 focus:ring-[#0071c5] active:cursor-grabbing ' +
        (small ? 'mt-1.5 p-0.5' : 'p-1')
      }
    >
      <svg width="12" height="16" viewBox="0 0 12 16" fill="currentColor" aria-hidden>
        <circle cx="3" cy="3" r="1.4" />
        <circle cx="9" cy="3" r="1.4" />
        <circle cx="3" cy="8" r="1.4" />
        <circle cx="9" cy="8" r="1.4" />
        <circle cx="3" cy="13" r="1.4" />
        <circle cx="9" cy="13" r="1.4" />
      </svg>
    </button>
  )
}

function CopyButton({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)
  useEffect(() => {
    if (!copied) return
    const t = setTimeout(() => setCopied(false), 1500)
    return () => clearTimeout(t)
  }, [copied])
  return (
    <button
      type="button"
      title="Copy this command"
      onClick={() => void navigator.clipboard?.writeText(text).then(() => setCopied(true))}
      className="mt-1 shrink-0 rounded-md border border-slate-300 bg-white px-2 py-1 text-[11px] font-medium text-slate-500 opacity-0 shadow-sm hover:text-[#0071c5] focus:opacity-100 group-hover:opacity-100"
    >
      {copied ? 'Copied' : 'Copy'}
    </button>
  )
}
