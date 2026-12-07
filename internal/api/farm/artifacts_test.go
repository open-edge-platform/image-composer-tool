package farm

import (
	"strings"
	"testing"
)

// The pipeline publishes its whole staging directory, so the scraper sees the
// ICT log, the upload manifest, the kernel and a sweep of /etc alongside the
// image and its SPDX document. Only the last two are deliverables.
func TestClassifyPublished(t *testing.T) {
	cases := []struct {
		name string
		typ  string
		keep bool
	}{
		{"minimal-desktop-ubuntu-24.04.raw.gz", "image", true},
		{"debian13-x86_64-desktop-virtualization-13.0.iso", "image", true},
		{"minimal-os-image-debian-13.0.img", "image", true},
		{"edge-image.qcow2", "image", true},
		{"edge-image.vhdx", "image", true},
		{"edge-image.raw.zst", "image", true},
		{"wsl-rootfs.tar.gz", "image", true},
		{"spdx_manifest_deb_minimal-desktop-ubuntu_20260817_082824.json", "sbom", true},
		{"spdx_manifest.json", "sbom", true},
		{"minimal.sbom.json", "sbom", true},
		{"edge-1.0.delta.spdx.json", "sbom", true},
		{"edge-1.0.complete.spdx.json", "sbom", true},
		// The ICT image publishes <systemConfig name>/<file>.
		{"Default_ISO/spdx_manifest_deb_edgepack-os-image-ubuntu-unattended_20261116_135148.json", "sbom", true},
		{"Default_ISO/edgepack-os-image-ubuntu-unattended-24.04.iso", "image", true},
		// The installer's package metadata, published beside the SPDX document
		// by every ISO build. YAML, so not the bill of materials.
		{"sbom-metadata.yaml", "", false},
		{"Default_ISO/sbom-metadata.yaml", "", false},
		{"Default_ISO/edgepack-os-image-ubuntu-unattended-24.04.composition.json", "", false},
		// An image whose name carries the marker is still an image.
		{"robotics-sbom.raw.gz", "image", true},
		{"my-spdx-image.iso", "image", true},
		// Everything else the upload glob swept in.
		{"image-composer-tool.log", "", false},
		{"UPLOAD-MANIFEST.txt", "", false},
		{"chrootpkgs-pkgCache.dot", "", false},
		{"template-dump.yaml", "", false},
		{"vmlinuz-6.12.101+deb13-amd64", "", false},
		{"debug-state.tar.gz", "", false},
		{"Default_ISO/debug-state.tar.gz", "", false},
		{"passwd", "", false},
		{"resolv.conf", "", false},
		{"ld.so.cache", "", false},
	}
	for _, c := range cases {
		typ, keep := classifyPublished(c.name)
		if typ != c.typ || keep != c.keep {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, typ, keep, c.typ, c.keep)
		}
	}
}

func TestScraperKeepsOnlyDeliverables(t *testing.T) {
	sha := strings.Repeat("a", 64)
	s := newArtifactScraper()
	s.observe("==> Target:      https://af/artifactory/core-os/worker-04/20260817-1612/")
	for _, f := range []string{
		"UPLOAD-MANIFEST.txt (3879 bytes",
		"image-composer-tool.log (553866 bytes",
		"minimal-desktop-ubuntu-24.04.raw.gz (3714479259 bytes",
		"spdx_manifest_deb_minimal-desktop-ubuntu_20260817_082824.json (1743747 bytes",
		"resolv.conf (300 bytes",
	} {
		s.observe("  + " + f + ", sha256=" + sha + ")")
	}

	arts := s.artifacts()
	if len(arts) != 2 {
		t.Fatalf("want the image and the SBOM only, got %+v", arts)
	}
	if arts[0].Type != "image" || arts[0].Name != "minimal-desktop-ubuntu-24.04.raw.gz" {
		t.Errorf("first artifact = %+v", arts[0])
	}
	if arts[1].Type != "sbom" || !strings.HasPrefix(arts[1].Name, "spdx_manifest") {
		t.Errorf("second artifact = %+v", arts[1])
	}
	if want := "https://af/artifactory/core-os/worker-04/20260817-1612/minimal-desktop-ubuntu-24.04.raw.gz"; arts[0].Path != want {
		t.Errorf("path = %q, want %q", arts[0].Path, want)
	}

	// A publish stage that uploaded nothing we care about yields no artifacts,
	// not an empty table.
	noise := newArtifactScraper()
	noise.observe("  + UPLOAD-MANIFEST.txt (3879 bytes, sha256=" + sha + ")")
	if got := noise.artifacts(); got != nil {
		t.Errorf("noise-only publish should record no artifacts, got %+v", got)
	}
}

// The PUBLISH stage of an ISO build (farm-1 worker-01 #20), verbatim apart from
// the digests. sbom-metadata.yaml is uploaded ahead of the SPDX document, so
// counting it as an SBOM made it the build's bill of materials in the UI.
func TestScraperISOBuildRecordsTheSPDXDocument(t *testing.T) {
	sha := strings.Repeat("b", 64)
	const ts = "[2026-11-16T13:52:39.056Z] "
	s := newArtifactScraper()
	s.observe(ts + "==> Target:      https://artifacts.example.com/artifactory/images-local/worker-01/20261116-2121/")
	for _, f := range []string{
		"Default_ISO/fedaero-handheld-blueprint-docker-ubuntu-unattended-26.04.composition.json (481925 bytes",
		"Default_ISO/fedaero-handheld-blueprint-docker-ubuntu-unattended-26.04.iso (2712770560 bytes",
		"Default_ISO/sbom-metadata.yaml (1989568 bytes",
		"Default_ISO/spdx_manifest_deb_fedaero-handheld-blueprint-docker-ubuntu-unattended_20261116_135148.json (1584783 bytes",
		"Default_ISO/template-dump.yaml (10475 bytes",
		"Initrd_Unattended_Kernel_42/minimal-os-image-ubuntu-26.04.img (1035949479 bytes",
		"Initrd_Unattended_Kernel_42/vmlinuz (17344904 bytes",
		"UPLOAD-MANIFEST.txt (1532 bytes",
		"image-composer-tool.log (936668 bytes",
	} {
		s.observe(ts + "  + " + f + ", sha256=" + sha + ")")
	}

	var sboms []string
	for _, a := range s.artifacts() {
		if a.Type == "sbom" {
			sboms = append(sboms, a.Path)
		}
	}
	want := "https://artifacts.example.com/artifactory/images-local/worker-01/20261116-2121/" +
		"Default_ISO/spdx_manifest_deb_fedaero-handheld-blueprint-docker-ubuntu-unattended_20261116_135148.json"
	if len(sboms) != 1 || sboms[0] != want {
		t.Errorf("SBOMs = %q, want only %q", sboms, want)
	}
}
