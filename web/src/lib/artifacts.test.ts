import { describe, it, expect } from 'vitest'
import type { Artifact } from '../api/types'
import { displayName, imageFormat, isBillOfMaterials, isRemote, pickDeliverables } from './artifacts'

const AF = 'https://artifacts.example.com/artifactory/images-local/worker-04/20260817-1612'

// An artifact the way an older farm record has it: everything typed "image",
// because the pipeline only knew to look for "sbom" in a name.
function legacy(name: string, size = '1 KB'): Artifact {
  return { name, type: 'image', path: `${AF}/${name}`, size }
}

// What a real raw build's publish stage uploaded (fed-aero-ptl-ubuntu24-raw.log).
const RAW_BUILD = [
  'UPLOAD-MANIFEST.txt',
  'bash.bashrc',
  'chrootpkgs-pkgCache.dot',
  'clone-attempt.err',
  'image-composer-tool.log',
  'ld.so.cache',
  'minimal-desktop-ubuntu-24.04.raw.gz',
  'passwd',
  'resolv.conf',
  'spdx_manifest_deb_minimal-desktop-ubuntu_20260817_082824.json',
  'xattr.conf',
].map((n) => legacy(n))

// And an ISO build's (retail-arl-debian13-iso.log): the ISO, the root
// filesystem it was assembled from, the kernel, and a template dump.
const ISO_BUILD = [
  'UPLOAD-MANIFEST.txt',
  'debian13-x86_64-desktop-virtualization-13.0.iso',
  'image-composer-tool.log',
  'minimal-os-image-debian-13.0.img',
  'spdx_manifest_deb_debian13_20260817_082005.json',
  'template-dump.yaml',
  'vmlinuz-6.12.101+deb13-amd64',
].map((n) => legacy(n))

describe('imageFormat', () => {
  it('recognises the formats ICT writes, compressed or not', () => {
    expect(imageFormat('minimal-desktop-ubuntu-24.04.raw.gz')).toBe('raw')
    expect(imageFormat('edge.raw.zst')).toBe('raw')
    expect(imageFormat('edge.raw.gzip')).toBe('raw')
    expect(imageFormat('debian13-x86_64-desktop-virtualization-13.0.iso')).toBe('iso')
    expect(imageFormat('minimal-os-image-debian-13.0.img')).toBe('img')
    expect(imageFormat('edge.qcow2')).toBe('qcow2')
    expect(imageFormat('edge.vhdx')).toBe('vhdx')
    expect(imageFormat('rootfs.tar.gz')).toBe('tar')
  })

  it('rejects everything else the upload glob sweeps in', () => {
    for (const n of [
      'image-composer-tool.log',
      'UPLOAD-MANIFEST.txt',
      'vmlinuz-6.12.101+deb13-amd64',
      'ld.so.cache',
      'passwd',
      'template-dump.yaml',
      'chrootpkgs-pkgCache.dot',
      'debug-state.tar.gz',
      'Default_ISO/debug-state.tar.gz',
      'notes.gz',
    ]) {
      expect(imageFormat(n), n).toBeNull()
    }
  })
})

describe('isBillOfMaterials', () => {
  it('matches the SPDX document and the older sbom naming', () => {
    expect(isBillOfMaterials('spdx_manifest.json')).toBe(true)
    expect(isBillOfMaterials('spdx_manifest_deb_x_20260817.json')).toBe(true)
    expect(isBillOfMaterials('minimal.sbom.json')).toBe(true)
    expect(isBillOfMaterials('edge-1.0.delta.spdx.json')).toBe(true)
    expect(isBillOfMaterials('edge-1.0.complete.spdx.json')).toBe(true)
    expect(isBillOfMaterials('Default_ISO/spdx_manifest_deb_x_20261116_135148.json')).toBe(true)
    expect(isBillOfMaterials('minimal-desktop-ubuntu-24.04.raw.gz')).toBe(false)
  })

  // An ISO build writes the installer's package metadata next to the SPDX
  // document. It is YAML, not the bill of materials.
  it('rejects anything that is not JSON, whatever its name', () => {
    expect(isBillOfMaterials('sbom-metadata.yaml')).toBe(false)
    expect(isBillOfMaterials('Default_ISO/sbom-metadata.yaml')).toBe(false)
    expect(isBillOfMaterials('robotics-sbom.raw.gz')).toBe(false)
    expect(isBillOfMaterials('my-spdx-image.iso')).toBe(false)
  })

  it('looks at the file name, not the directory it was published under', () => {
    expect(isBillOfMaterials('sbom/edge.composition.json')).toBe(false)
  })
})

describe('pickDeliverables', () => {
  it('reduces a raw build to its image and bill of materials', () => {
    const rows = pickDeliverables(RAW_BUILD, 'raw')
    expect(rows.map((r) => [r.label, r.artifact.name])).toEqual([
      ['Image', 'minimal-desktop-ubuntu-24.04.raw.gz'],
      ['Bill of Materials', 'spdx_manifest_deb_minimal-desktop-ubuntu_20260817_082824.json'],
    ])
  })

  // The .img is the root filesystem the ISO was built from, not an output.
  it('shows the ISO, not the intermediate disk, for an iso build', () => {
    const rows = pickDeliverables(ISO_BUILD, 'iso')
    expect(rows.map((r) => [r.label, r.artifact.name])).toEqual([
      ['Image', 'debian13-x86_64-desktop-virtualization-13.0.iso'],
      ['Bill of Materials', 'spdx_manifest_deb_debian13_20260817_082005.json'],
    ])
  })

  // What the ICT image's ISO builds publish now (farm-1 worker-01 #20), typed the
  // way the server recorded them before it stopped counting sbom-metadata.yaml
  // as an SBOM. That file sorts first, and it used to be the one offered.
  it('offers the SPDX document, not sbom-metadata.yaml, for an ISO build', () => {
    const dir = 'Default_ISO'
    const recorded: Artifact[] = [
      { ...legacy(`${dir}/fedaero-handheld-blueprint-docker-ubuntu-unattended-26.04.iso`), type: 'image' },
      { ...legacy(`${dir}/sbom-metadata.yaml`), type: 'sbom' },
      {
        ...legacy(`${dir}/spdx_manifest_deb_fedaero-handheld-blueprint-docker-ubuntu-unattended_20261116_135148.json`),
        type: 'sbom',
      },
    ]
    const rows = pickDeliverables(recorded, 'iso')
    expect(rows.map((r) => [r.label, r.artifact.name])).toEqual([
      ['Image', `${dir}/fedaero-handheld-blueprint-docker-ubuntu-unattended-26.04.iso`],
      ['Bill of Materials', `${dir}/spdx_manifest_deb_fedaero-handheld-blueprint-docker-ubuntu-unattended_20261116_135148.json`],
    ])
  })

  it('still prefers the ISO when the image type is unknown', () => {
    const rows = pickDeliverables(ISO_BUILD)
    expect(rows[0].artifact.name).toBe('debian13-x86_64-desktop-virtualization-13.0.iso')
    expect(rows).toHaveLength(2)
  })

  // A template may ask for its disk in more than one format; each one is a
  // requested output, so each is shown.
  it('keeps every requested disk format of a raw build', () => {
    const rows = pickDeliverables(
      [legacy('edge.raw.gz'), legacy('edge.vhdx'), legacy('spdx_manifest.json')],
      'raw',
    )
    expect(rows.map((r) => r.artifact.name)).toEqual(['edge.raw.gz', 'edge.vhdx', 'spdx_manifest.json'])
    expect(rows.filter((r) => r.label === 'Image')).toHaveLength(2)
  })

  it('falls back to whatever image exists when none matches the image type', () => {
    const rows = pickDeliverables([legacy('only.img')], 'iso')
    expect(rows).toEqual([{ label: 'Image', artifact: legacy('only.img') }])
  })

  it('returns nothing for a publish that carried no deliverables', () => {
    expect(pickDeliverables([legacy('UPLOAD-MANIFEST.txt'), legacy('image-composer-tool.log')])).toEqual([])
  })

  // The local backend already records only the image and the SBOM, typed
  // correctly; the reduction must be a no-op for it.
  it('passes a clean local list through unchanged', () => {
    const local: Artifact[] = [
      { name: 'img.raw.gz', type: 'image', path: '/srv/builds/1/work/img.raw.gz', size: '1.13 GB' },
      { name: 'img.spdx.json', type: 'sbom', path: '/srv/builds/1/work/img.spdx.json' },
    ]
    expect(pickDeliverables(local, 'raw').map((r) => r.artifact)).toEqual(local)
  })
})

describe('isRemote', () => {
  it('tells an Artifactory URL from a path on the server', () => {
    expect(isRemote(legacy('x.iso'))).toBe(true)
    expect(isRemote({ name: 'x.iso', type: 'image', path: '/srv/builds/1/work/x.iso' })).toBe(false)
  })
})

describe('displayName', () => {
  it('drops the folder a farm build published the file under', () => {
    expect(displayName('Default_ISO/fedaero-mission-decision-support-blueprint-k3s-ubuntu-unattended-24.04.iso'))
      .toBe('fedaero-mission-decision-support-blueprint-k3s-ubuntu-unattended-24.04.iso')
    expect(displayName('Debian13-Desktop-Virtualization/spdx_manifest_deb_debian13_20261117_104429.json'))
      .toBe('spdx_manifest_deb_debian13_20261117_104429.json')
  })

  it('keeps only what follows the last slash of a deeper path', () => {
    expect(displayName('a/b/c/img.raw.gz')).toBe('img.raw.gz')
  })

  it('leaves a bare file name alone', () => {
    expect(displayName('img.raw.gz')).toBe('img.raw.gz')
  })

  it('shows a name ending in a slash whole, rather than nothing', () => {
    expect(displayName('Default_ISO/')).toBe('Default_ISO/')
  })
})
