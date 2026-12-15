// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// The CMD Config step's model: a template's own systemConfig.configurations
// commands, grouped by the comments that describe them (the server groups
// them; see CommandSection), and the order the user put them in.

import type { CommandSection } from '../api/types'

// The user's order: one entry per section, in the order the sections run, each
// listing its commands by their index in the template's own flat list, in the
// order they run. A command stays in its section: moving one elsewhere would
// put it under a comment that doesn't describe it.
export type CommandOrder = number[][]

// templateOrder is the order the template itself runs its commands in.
export function templateOrder(sections: CommandSection[]): CommandOrder {
  let next = 0
  return sections.map((s) => s.commands.map(() => next++))
}

// orderFits says whether order rearranges exactly these sections: each entry
// holds all of one section's commands and nothing else. A stored order stops
// fitting when the template behind it changes, and is then ignored.
export function orderFits(sections: CommandSection[], order: CommandOrder): boolean {
  const owner = sectionOf(sections)
  if (order.length !== sections.length) return false
  const seen = new Set<number>()
  for (const entry of order) {
    if (entry.length === 0) return false
    const section = owner[entry[0]]
    if (section === undefined || entry.length !== sections[section].commands.length) return false
    for (const i of entry) {
      if (owner[i] !== section || seen.has(i)) return false
      seen.add(i)
    }
  }
  return true
}

// sectionOf maps each flat command index to the index of its section.
export function sectionOf(sections: CommandSection[]): number[] {
  return sections.flatMap((s, i) => s.commands.map(() => i))
}

// isReordered says whether order runs anything differently from the template.
export function isReordered(order: CommandOrder): boolean {
  return order.flat().some((v, i) => v !== i)
}

// orderedCommands lists the commands as order runs them: what a compose request
// sends as `commands`.
export function orderedCommands(sections: CommandSection[], order: CommandOrder): string[] {
  const flat = sections.flatMap((s) => s.commands)
  return order.flat().map((i) => flat[i])
}

// sameSections says whether two section lists are the same commands under the
// same comments, so a recompose returning what is already on screen can keep
// the old list (and with it the step's open sections).
export function sameSections(a: CommandSection[] | undefined, b: CommandSection[] | undefined): boolean {
  return JSON.stringify(a) === JSON.stringify(b)
}

// movedItems is which items a reorder moved: the fewest whose moving explains
// the new order, i.e. every item outside the longest run still in its original
// relative order. Moving one section to the top marks that section, not every
// section it pushed down a place. items are original indices, in the new order.
//
// When several answers are as small (an adjacent swap is "a moved up" and
// equally "b moved down"), the one marking more of `touched` (the items the
// user actually moved) wins, then the one keeping the run that ends latest.
export function movedItems(items: number[], touched: Set<number> = new Set()): Set<number> {
  // Heaviest increasing subsequence, O(n^2): a template has tens of commands.
  // Keeping an item is worth more than anything touched can add, so the run
  // kept is always a longest one.
  const weight = (v: number) => items.length + 1 + (touched.has(v) ? 0 : 1)
  const score = items.map(weight)
  const prev = items.map(() => -1)
  let best = -1
  items.forEach((v, i) => {
    for (let j = 0; j < i; j++) {
      if (items[j] < v && score[j] + weight(v) >= score[i]) {
        score[i] = score[j] + weight(v)
        prev[i] = j
      }
    }
    if (best < 0 || score[i] >= score[best]) best = i
  })
  const kept = new Set<number>()
  for (let i = best; i >= 0; i = prev[i]) kept.add(items[i])
  return new Set(items.filter((v) => !kept.has(v)))
}

// move returns list with the item at `from` moved to `to` (an index into the
// list without it).
export function move<T>(list: T[], from: number, to: number): T[] {
  const out = [...list]
  const [item] = out.splice(from, 1)
  out.splice(to, 0, item)
  return out
}

export interface SectionLabel {
  // What the step calls the section.
  title: string
  // A parenthetical the comment ends its title line with, shown quieter.
  hint?: string
  // The comment's other lines, one entry per paragraph.
  notes: string[]
  // True when no comment describes the section and the title was made from
  // its first command instead.
  autoNamed: boolean
}

// Decoration around a comment heading: rules drawn with box-drawing lines
// (\u2500 \u2501 \u2550), dashes (\u2013 \u2014), == or -- and the like.
const DECORATION = /^[\s\u2500\u2501\u2550\-\u2013\u2014=*#~_|]+|[\s\u2500\u2501\u2550\-\u2013\u2014=*#~_|]+$/g

// labelSection names a section after its comment, as the author wrote it,
// stripped of decoration and a trailing period. Which line is the name depends
// on how the comment is laid out:
//   - a one-line paragraph right above the commands is their own label; any
//     paragraphs before it head a run of sections or carry a note;
//   - otherwise the comment opens with its heading and goes on to explain, so
//     the name is the first line of its first paragraph.
// Every other line is kept as a note. A trailing "(...)" or a " -- " aside
// after the name becomes the hint.
export function labelSection(section: CommandSection): SectionLabel {
  const paragraphs = (section.comment ?? '')
    .split(/\n\s*\n/)
    .map((p) => p.split('\n').map((l) => l.trim()).filter((l) => l.replace(DECORATION, '')))
    .filter((p) => p.length > 0)
  const last = paragraphs.length - 1
  const at = last >= 0 && paragraphs[last].length === 1 ? last : 0
  let title = paragraphs[at]?.[0].replace(DECORATION, '').replace(/[.:]$/, '').trim() ?? ''
  if (!title) {
    return { title: autoName(section.commands[0] ?? ''), notes: [], autoNamed: true }
  }
  let hint: string | undefined
  const aside = /^(.+?)\s*\(([^()]+)\)$/.exec(title) ?? /^(.+?)\s+(?:--|\u2013|\u2014)\s+(.+)$/.exec(title)
  if (aside) {
    title = aside[1]
    hint = aside[2]
  }
  const notes = paragraphs
    .map((p, i) => (i === at ? p.slice(1) : p).map((l) => l.replace(DECORATION, '')).join(' '))
    .filter(Boolean)
  return { title: title[0].toUpperCase() + title.slice(1), hint, notes, autoNamed: false }
}

// The last path component, for naming a file without its directory.
const base = (p: string) => p.replace(/\/+$/, '').split('/').pop() || p

// Up to two names, then "+N more".
function some(names: string[]): string {
  return names.length <= 2 ? names.join(', ') : `${names.slice(0, 2).join(', ')} +${names.length - 2} more`
}

// Arguments after the command word, flags dropped.
const operands = (words: string[]) => words.slice(1).filter((w) => !w.startsWith('-'))

// autoName names a command no comment describes, from what it does. A plain
// description of the shell, not a guess at intent: "Write /etc/hostname", not
// "Set the hostname".
export function autoName(cmd: string): string {
  const text = cmd.trim()
  if (/\bdpkg\s+(-i|--install)\b/.test(text) && /\bxargs\b/.test(text)) return 'Install downloaded packages'
  if (/\|\s*debconf-set-selections\b/.test(text)) return 'Preseed a debconf answer'
  // A redirect names what the command writes, whatever produces the text.
  const redirect = /(>>?)\s*(\/[^\s;&|]+)\s*$/.exec(text)
  if (redirect && /^(echo|printf|cat)\b/.test(text)) {
    return `${redirect[1] === '>>' ? 'Append to' : 'Write'} ${redirect[2]}`
  }
  // The first command that isn't a `cd`.
  const step = text.split(/\s*(?:&&|;|\|\|)\s*/).find((s) => !/^cd\s/.test(s)) ?? text
  const words = step.split(/\s+/).filter(Boolean)
  const [word = '', sub = ''] = words
  const args = operands(words)
  switch (word) {
    case 'systemctl': {
      const units = operands(words.slice(1))
      const verb = { enable: 'Enable', disable: 'Disable', mask: 'Mask', unmask: 'Unmask', start: 'Start', restart: 'Restart', stop: 'Stop' }[sub]
      if (verb && units.length) return `${verb} ${units.length === 1 ? 'service ' : ''}${some(units)}`
      break
    }
    case 'mkdir':
      if (args.length) return `Create ${args.length === 1 ? 'directory ' : ''}${some(args)}`
      break
    case 'wget':
    case 'curl': {
      const out = /\s-(?:O|o|-output(?:-document)?)[\s=]+(\S+)/.exec(step)
      const url = args.find((a) => /^https?:\/\//.test(a))
      if (out) return `Download ${base(out[1])}`
      if (url) return `Download ${base(url)}`
      break
    }
    case 'apt-get':
    case 'apt':
    case 'dnf':
    case 'yum':
    case 'tdnf': {
      if (/--fix-broken|\s-f\b/.test(step)) return 'Fix broken packages'
      const pkgs = operands(words.slice(1))
      if (sub === 'install' && pkgs.length) return `Install ${some(pkgs)}`
      if ((sub === 'remove' || sub === 'purge') && pkgs.length) return `Remove ${some(pkgs)}`
      if (sub === 'update') return 'Refresh package lists'
      break
    }
    case 'dpkg':
      if (/--configure/.test(step)) return 'Configure unpacked packages'
      if (/\s(-i|--install)\b/.test(step) && args.length) return `Install ${some(args.map(base))}`
      if (/\s(-P|-r|--purge|--remove)\b/.test(step) && args.length) {
        return `Remove ${some(args.filter((a) => !/^\d/.test(a) && !a.includes('/')))}`
      }
      break
    case 'chmod':
      if (args.length > 1) return `Set permissions on ${some(args.slice(1).map(base))}`
      break
    case 'chown':
      if (args.length > 1) return `Set the owner of ${some(args.slice(1).map(base))}`
      break
    case 'rm':
      if (args.length) return `Remove ${some(args)}`
      break
    case 'ln':
      if (args.length > 1) return `Link ${args[args.length - 1]}`
      break
    case 'tar':
      if (/\s-?[a-zA-Z]*x/.test(step)) {
        const archive = /\s-?[a-zA-Z]*f\s+(\S+)/.exec(step)?.[1] ?? args.find((a) => /\.(tar|tgz|gz|xz|bz2|zst)/.test(a))
        if (archive) return `Extract ${base(archive)}`
      }
      break
    case 'sed':
      if (/\s-i\b/.test(step) && args.length) return `Edit ${args[args.length - 1]}`
      break
    case 'useradd':
    case 'groupadd':
    case 'usermod':
      if (args.length) return `${word === 'usermod' ? 'Change user' : word === 'useradd' ? 'Add user' : 'Add group'} ${args[args.length - 1]}`
      break
  }
  return word ? `Run ${base(word)}` : 'Command'
}

// spliceCommandOrder is the edit that makes a template's own commands run in
// order: the span of text to replace, from start to end, and what replaces it.
// It moves each command's own lines and nothing else, so every other byte of
// the template is kept. A section's comment stays at the top of the section,
// whichever of its commands now runs first. Returns null when the commands
// can't be located in the text.
//
// ranges are each systemConfig.configurations entry's source range, in
// template order, as the yaml package reports them: from the entry's first key
// (just after its "- ") to the end of its last line.
export function spliceCommandOrder(
  text: string,
  ranges: [number, number, number][],
  sections: CommandSection[],
  order: CommandOrder,
): { start: number; end: number; text: string } | null {
  if (ranges.length === 0 || ranges.length !== sections.flatMap((s) => s.commands).length) return null
  const lineStart = (pos: number) => text.lastIndexOf('\n', pos - 1) + 1
  // Each entry's own lines, and the lines above it back to the previous entry
  // (blank lines and its comment). The first entry's comment sits above the
  // list, so walk back over comment and blank lines to find it.
  let start = lineStart(ranges[0][0])
  while (start > 0) {
    const prev = lineStart(start - 1)
    if (!/^\s*(#.*)?$/.test(text.slice(prev, start - 1))) break
    start = prev
  }
  const withNewline = (s: string) => (s.endsWith('\n') ? s : s + '\n')
  const lead: string[] = []
  const body: string[] = []
  let at = start
  for (const [s, , e] of ranges) {
    const line = lineStart(s)
    if (line < at) return null
    lead.push(text.slice(at, line))
    body.push(withNewline(text.slice(line, e)))
    at = e
  }
  const firstOf = templateOrder(sections).map((entry) => entry[0])
  const owner = sectionOf(sections)
  let out = ''
  for (const entry of order) {
    const first = firstOf[owner[entry[0]]]
    out += lead[first]
    for (const i of entry) out += (i === first ? '' : lead[i]) + body[i]
  }
  if (!text.slice(start, at).endsWith('\n')) out = out.replace(/\n$/, '')
  return { start, end: at, text: out }
}
