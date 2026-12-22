package config

import "github.com/open-edge-platform/image-composer-tool/internal/utils/network"

// A download can carry credentials: custom headers (an API key, say), a signed query
// string in its URL, and the host path of a private CA. They are needed only while
// the build fetches the file, so a copy of the template that is shown or shipped
// must not repeat them.

// redactedDownload returns d as it can be shown: the header values and the URL's
// query are hidden.
func redactedDownload(d PackageDownload) PackageDownload {
	d.URL = network.RedactURL(d.URL)
	if len(d.Headers) > 0 {
		headers := make(map[string]string, len(d.Headers))
		for name := range d.Headers {
			headers[name] = RedactedValue
		}
		d.Headers = headers
	}
	return d
}

// shippedDownload returns d as it can travel inside an image: only what describes
// the file is left.
func shippedDownload(d PackageDownload) PackageDownload {
	d = redactedDownload(d)
	d.Headers, d.TokenEnv, d.CACert = nil, "", ""
	return d
}

// redactedBaseline returns b with the URL of its source reduced to its location: a
// signed query or credentials in it must not be shown or shipped. b itself is not
// changed.
func redactedBaseline(b *Baseline) *Baseline {
	if b == nil || b.Source == nil || b.Source.URL == "" {
		return b
	}
	source := *b.Source
	source.URL = network.RedactURL(source.URL)
	out := *b
	out.Source = &source
	return &out
}

// mapDownloads returns a copy of the template's package repositories and
// additionalFiles whose downloads went through fn. The template's own slices are
// not touched.
func (t *ImageTemplate) mapDownloads(fn func(PackageDownload) PackageDownload) ([]PackageRepository, []AdditionalFileInfo) {
	repos, copiedRepos := t.PackageRepositories, false
	for i, r := range t.PackageRepositories {
		if len(r.Downloads) == 0 {
			continue
		}
		if !copiedRepos {
			repos, copiedRepos = append([]PackageRepository(nil), t.PackageRepositories...), true
		}
		repos[i].Downloads = make([]PackageDownload, len(r.Downloads))
		for j, d := range r.Downloads {
			repos[i].Downloads[j] = fn(d)
		}
	}
	files, copiedFiles := t.SystemConfig.AdditionalFiles, false
	for i, f := range t.SystemConfig.AdditionalFiles {
		if f.Download == nil {
			continue
		}
		if !copiedFiles {
			files, copiedFiles = append([]AdditionalFileInfo(nil), t.SystemConfig.AdditionalFiles...), true
		}
		d := *f.Download
		d.PackageDownload = fn(d.PackageDownload)
		files[i].Download = &d
	}
	return repos, files
}

// DropDownloadSecrets removes from the template what only the build needed to fetch
// its downloads (headers, token variable name, CA path, URL query), so a template
// written into an image does not carry credentials.
func (t *ImageTemplate) DropDownloadSecrets() {
	t.PackageRepositories, t.SystemConfig.AdditionalFiles = t.mapDownloads(shippedDownload)
	t.Baseline = redactedBaseline(t.Baseline)
}
