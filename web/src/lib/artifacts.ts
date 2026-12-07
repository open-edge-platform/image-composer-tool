// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Reduces a build's artifact list to the two things the user came for: the
// image and its bill of materials.
//
// The list the server records is wider than that. A farm build publishes its
// whole staging directory, so older records carry the ICT log, the upload
// manifest, the kernel and a sweep of /etc, every one typed "image" because the
// pipeline only knew to look for "sbom" in a name. An ISO build also publishes
// the root-filesystem .img it was assembled from, and sbom-metadata.yaml, which
// older records type as the SBOM. Classifying by name here, rather than
// trusting the recorded type, keeps those records readable too.

import type { Artifact } from '../api/types'

export type DeliverableLabel = 'Image' | 'Bill of Materials'

export interface Deliverable {
  label: DeliverableLabel
  artifact: Artifact
}

type ImageFormat = 'iso' | 'raw' | 'img' | 'tar' | 'qcow2' | 'vhd' | 'vhdx' | 'vmdk' | 'vdi'

const IMAGE_FORMATS: ReadonlySet<string> = new Set<ImageFormat>([
  'iso', 'raw', 'img', 'tar', 'qcow2', 'vhd', 'vhdx', 'vmdk', 'vdi',
])
// The suffixes ICT's disk.artifacts compression appends (internal/utils/artifact).
const COMPRESSION = new Set(['gz', 'gzip', 'xz', 'zst', 'zstd'])

// Which formats are the deliverable for each template imageType. A raw build
// may ask for conversions of its disk (disk.artifacts), so all of those count;
// an ISO build's .img is the intermediate root filesystem, so it does not.
const PREFERRED: Record<string, ImageFormat[]> = {
  iso: ['iso'],
  raw: ['raw', 'qcow2', 'vhd', 'vhdx', 'vmdk', 'vdi'],
  img: ['img'],
  initrd: ['img'],
  wsl2: ['tar'],
}

// When the build's imageType is unknown (a raw-YAML build, or a record without
// a summary), the most finished-looking format wins: an ISO over the disk it
// was built from, a disk over a bare .img, and a tarball last.
const RANKED: ImageFormat[][] = [
  ['iso'],
  ['raw', 'qcow2', 'vhd', 'vhdx', 'vmdk', 'vdi'],
  ['img'],
  ['tar'],
]

// imageFormat returns the image format a filename denotes, or null when it is
// not an image at all.
export function imageFormat(name: string): ImageFormat | null {
  const lower = name.toLowerCase()
  // The entrypoint's failure-diagnostics bundle is a tarball, not an image.
  if (lower.split('/').pop() === 'debug-state.tar.gz') return null
  const parts = lower.split('.')
  if (parts.length < 2) return null
  let ext = parts[parts.length - 1]
  if (COMPRESSION.has(ext) && parts.length >= 3) ext = parts[parts.length - 2]
  return IMAGE_FORMATS.has(ext) ? (ext as ImageFormat) : null
}

// isBillOfMaterials matches the SPDX JSON documents ICT writes:
// spdx_manifest_*.json, overlay mode's *.delta.spdx.json and
// *.complete.spdx.json, and the older *.sbom.json. name may carry the directory
// a farm build published it under (Default_ISO/spdx_manifest_….json).
//
// A name containing "sbom" is not enough on its own. An ISO build also writes
// sbom-metadata.yaml, the installer's package metadata, next to the SPDX
// document. It sorts first, so it was offered as the bill of materials, and
// builds recorded before the server learned the difference still list it as an
// SBOM. Checking the extension here puts those builds right as well.
export function isBillOfMaterials(name: string): boolean {
  const base = name.toLowerCase().split('/').pop() ?? ''
  if (!base.endsWith('.json')) return false
  return base.includes('spdx') || base.includes('sbom')
}

// pickDeliverables returns the rows to show, image first. imageType is the
// build's template imageType when known.
export function pickDeliverables(artifacts: Artifact[], imageType?: string): Deliverable[] {
  const images = artifacts
    .map((a) => ({ a, fmt: isBillOfMaterials(a.name) ? null : imageFormat(a.name) }))
    .filter((x): x is { a: Artifact; fmt: ImageFormat } => x.fmt !== null)

  const tiers = imageType && PREFERRED[imageType] ? [PREFERRED[imageType], ...RANKED] : RANKED
  let chosen: Artifact[] = []
  for (const tier of tiers) {
    chosen = images.filter((x) => tier.includes(x.fmt)).map((x) => x.a)
    if (chosen.length > 0) break
  }

  const out: Deliverable[] = chosen.map((artifact) => ({ label: 'Image', artifact }))
  const bom = artifacts.find((a) => isBillOfMaterials(a.name))
  if (bom) out.push({ label: 'Bill of Materials', artifact: bom })
  return out
}

// isRemote reports whether an artifact lives at a URL (a farm build publishes to
// Artifactory) rather than on the server's disk.
export function isRemote(artifact: Artifact): boolean {
  return /^https?:\/\//i.test(artifact.path)
}

// displayName is the name the Artifacts table shows: the file name alone.
// Recorded names carry the folder the build wrote the file under (for example
// "Default_ISO/<image>.iso"), which says nothing to the user. A name that ends
// in "/" has no file name after the slash, so it is shown whole.
export function displayName(name: string): string {
  return name.slice(name.lastIndexOf('/') + 1) || name
}
