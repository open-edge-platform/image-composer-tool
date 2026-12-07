package farm

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/artifact"
)

// runRegistry maps a build id to the Jenkins build URL once one exists, so a
// cancel arriving after dispatch can stop the right job.
type runRegistry struct {
	mu sync.Mutex
	m  map[string]string
}

func newRunRegistry() *runRegistry { return &runRegistry{m: make(map[string]string)} }

func (r *runRegistry) set(id, buildURL string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[id] = buildURL
}

func (r *runRegistry) get(id string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.m[id]
	return u, ok
}

func (r *runRegistry) clear(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, id)
}

// publishedFile is one artifact the pipeline echoed as it uploaded.
type publishedFile struct {
	Name   string
	Size   int64
	SHA256 string
}

// artifactScraper recovers the published artifacts from the worker's console
// output. The farm uploads to Artifactory itself, so there are no files on this
// host to stat — the log is the only record, which is why the pipeline echoes
// each file with its size and digest.
type artifactScraper struct {
	mu    sync.Mutex
	dir   string
	files []publishedFile
}

func newArtifactScraper() *artifactScraper { return &artifactScraper{} }

// observe inspects one console line for publish markers.
func (a *artifactScraper) observe(line string) {
	// Cheap early-out: these markers are unique, so we avoid running three
	// regexes over the tens of thousands of unrelated lines a build produces.
	lower := strings.ToLower(line)
	hasDir := strings.Contains(lower, "published to:") || strings.Contains(lower, "==> target:")
	hasFile := strings.Contains(lower, "sha256=")
	if !hasDir && !hasFile {
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if hasDir {
		m := artifactoryEcho.FindStringSubmatch(line)
		if m == nil {
			m = artifactoryTarget.FindStringSubmatch(line)
		}
		if m != nil {
			a.dir = m[1]
		}
	}
	if hasFile {
		if m := publishedFileEcho.FindStringSubmatch(line); m != nil {
			// The regex's \d+ guarantees ParseInt only fails on overflow, which no
			// real artifact can reach.
			if size, err := strconv.ParseInt(m[2], 10, 64); err == nil {
				a.files = append(a.files, publishedFile{Name: m[1], Size: size, SHA256: m[3]})
			}
		}
	}
}

// artifactoryURL is the directory the build published to, if it announced one.
func (a *artifactScraper) artifactoryURL() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dir
}

// artifacts renders what was scraped as service artifacts. Path carries the
// absolute Artifactory URL, since these files do not exist on this host.
//
// Only the deliverables are kept. The pipeline uploads its whole staging
// directory, and that holds far more than the outputs: the ICT log, the upload
// manifest, dependency graphs, a template dump, the kernel, and whatever else
// the staging glob swept up out of the build workspace. Recording all of it
// gave the UI forty rows per build, every one labelled as an image.
func (a *artifactScraper) artifacts() []service.Artifact {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.files) == 0 {
		return nil
	}
	out := make([]service.Artifact, 0, 2)
	for _, f := range a.files {
		typ, ok := classifyPublished(f.Name)
		if !ok {
			continue
		}
		loc := f.Name
		if a.dir != "" {
			loc = strings.TrimRight(a.dir, "/") + "/" + f.Name
		}
		out = append(out, service.Artifact{
			Name: f.Name,
			Type: typ,
			Path: loc,
			Size: humanSize(f.Size),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// classifyPublished says what a published file is to the user: the image, its
// bill of materials, or neither. name may carry the directory it was published
// under (Default_ISO/spdx_manifest_….json). The rules are the CLI's own
// (internal/utils/artifact), so a farm build and the CLI agree on what is an
// image and what is an SBOM: an SBOM is an SPDX .json (not the installer's
// sbom-metadata.yaml, which an ISO build publishes beside it), an image has one
// of ICT's image formats, optionally compressed.
func classifyPublished(name string) (typ string, deliverable bool) {
	// The entrypoint's failure-diagnostics bundle is a .tar.gz, which the rules
	// read as a root-filesystem archive, but it is not an output of the build.
	if strings.EqualFold(path.Base(name), "debug-state.tar.gz") {
		return "", false
	}
	switch t := artifact.Classify(name); t {
	case artifact.TypeImage, artifact.TypeSBOM:
		return string(t), true
	default:
		return "", false
	}
}

// humanSize matches the "1.13 GB" style the local path reports, so the UI
// renders both backends identically.
func humanSize(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}
