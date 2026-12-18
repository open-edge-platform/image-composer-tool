package config

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
)

// AdditionalFileDownload fetches an additionalFiles entry at build time instead of
// reading it from the host: the file is downloaded over https, checked against its
// pinned sha256 and placed at the entry's final path. Overlay builds only.
type AdditionalFileDownload struct {
	PackageDownload `yaml:",inline"`
	// Unpack extracts a .tar, .tar.gz or .tgz download into the directory named by
	// final, instead of placing the archive file there.
	Unpack *ArchiveUnpack `yaml:"unpack,omitempty"`
}

// ArchiveUnpack selects what to extract from an archive.
type ArchiveUnpack struct {
	// Path is the member to extract, as it is named in the archive: a file, or a
	// directory with everything below it. Empty extracts the whole archive.
	Path string `yaml:"path,omitempty"`
	// StripComponents drops this many leading path elements from every extracted
	// name, as tar's --strip-components does. The match against Path is made before
	// the elements are dropped.
	StripComponents int `yaml:"stripComponents,omitempty"`
}

const maxStripComponents = 16

// Validate checks the download of the additionalFiles entry that ends up at final.
func (d AdditionalFileDownload) Validate(final string) error {
	label := "additionalFiles " + final
	if err := d.PackageDownload.Validate(label); err != nil {
		return err
	}
	// The name the download is saved under, derived the way the downloader does it.
	saved, err := network.FilenameFromURL(d.URL)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if d.Unpack == nil {
		return nil
	}
	name := strings.ToLower(saved)
	if !strings.HasSuffix(name, ".tar") && !strings.HasSuffix(name, ".tar.gz") && !strings.HasSuffix(name, ".tgz") {
		return fmt.Errorf("%s: unpack supports .tar, .tar.gz and .tgz downloads, not %q", label, name)
	}
	if d.Unpack.StripComponents < 0 || d.Unpack.StripComponents > maxStripComponents {
		return fmt.Errorf("%s: unpack.stripComponents must be between 0 and %d", label, maxStripComponents)
	}
	if p := d.Unpack.Path; p != "" {
		// The member is compared with archive names that are already cleaned, so a
		// trailing slash would validate here and then match nothing.
		if p == "." || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
			return fmt.Errorf("%s: unpack.path %q must be a clean relative path inside the archive", label, p)
		}
	}
	return nil
}

// GetAdditionalFileDownloads returns the additionalFiles entries that are
// downloaded at build time. GetAdditionalFileInfo does not return them: they have
// no host file for the create-mode copy step to read.
func (t *ImageTemplate) GetAdditionalFileDownloads() []AdditionalFileInfo {
	var out []AdditionalFileInfo
	for _, f := range t.SystemConfig.AdditionalFiles {
		if f.Download != nil {
			out = append(out, f)
		}
	}
	return out
}

// validateAdditionalFileDownloads checks the entries that download their file.
func (t *ImageTemplate) validateAdditionalFileDownloads() error {
	for _, f := range t.SystemConfig.AdditionalFiles {
		if f.Download == nil {
			continue
		}
		// A layer with extends may inherit baseline.mode: overlay from its parent, so
		// its own mode is not final: the merged template is checked again.
		if !t.IsOverlayMode() && strings.TrimSpace(t.Extends) == "" {
			return fmt.Errorf("additionalFiles %s: 'download' is only supported in overlay mode (baseline.mode: overlay)", f.Final)
		}
		if strings.TrimSpace(f.Local) != "" {
			return fmt.Errorf("additionalFiles %s: set either 'local' or 'download', not both", f.Final)
		}
		if !strings.HasPrefix(f.Final, "/") {
			return fmt.Errorf("additionalFiles: final %q of a download must be an absolute path in the image", f.Final)
		}
		if err := f.Download.Validate(f.Final); err != nil {
			return err
		}
	}
	return t.validateAdditionalFileOverlap()
}

// validateAdditionalFileOverlap rejects two entries of one stage that write the same
// place when one of them downloads. Downloads are applied after the local files of
// the stage, whatever order the template lists them in, so the one that wins would
// not be the one listed last. Entries of different stages are ordered by the stage.
func (t *ImageTemplate) validateAdditionalFileOverlap() error {
	files := t.SystemConfig.AdditionalFiles
	for i, a := range files {
		if a.Download == nil {
			continue
		}
		dir := path.Clean("/" + a.Final)
		for j, b := range files {
			if i == j || strings.TrimSpace(a.Stage) != strings.TrimSpace(b.Stage) {
				continue
			}
			// Downloads are applied one after the other in the template's order, so two
			// of them do not compete the way a download and a local file do.
			if b.Download != nil {
				continue
			}
			// A local file whose final is a directory is placed in it under its source
			// name (cp semantics), so both spellings of its destination compete.
			other := path.Clean("/" + b.Final)
			destinations := []string{other}
			if b.Local != "" {
				destinations = append(destinations, path.Join(other, path.Base(filepath.ToSlash(b.Local))))
			}
			clash := false
			for _, dest := range destinations {
				if dest == dir || (a.Download.Unpack != nil && strings.HasPrefix(dest, strings.TrimSuffix(dir, "/")+"/")) {
					clash = true
				}
			}
			if clash {
				return fmt.Errorf("additionalFiles %s and %s are in the same stage and the first is a download that is applied after the local files, so which one wins is not the order of the template; "+
					"give them different stages or different destinations", a.Final, b.Final)
			}
		}
	}
	return nil
}

// validateMergedBaseline is validateBaseline plus the checks a layer could not make
// before it knew the mode it inherits: it runs on a template folded from its
// extends chain.
func (t *ImageTemplate) validateMergedBaseline() error {
	if err := t.validateBaseline(); err != nil {
		return err
	}
	// A layer can leave target.os to a parent, so whether "downloads" is allowed for
	// the repositories (deb targets only) is known only for the folded template.
	if err := t.validatePackageRepositories(); err != nil {
		return err
	}
	return t.validateAdditionalFileDownloads()
}
