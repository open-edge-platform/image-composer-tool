package farm

import (
	"strings"
	"testing"
)

// Jenkins' console output is CRLF and carries the timestamper's prefix. Both
// have to go before a line is fit to display, and both were regressions against
// the previous UI: the \r made every worker line render as empty (the UI treats
// text after the last \r as the survivor of a progress-bar overwrite), and the
// prefix gave every line two clocks a few hundred milliseconds apart.
func TestNormaliseConsoleLine(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{{
		name: "ICT line: strips both the Jenkins prefix and the CR",
		in:   "[2026-09-04T11:36:46.820Z] 2026-09-04T11:36:46.698Z\tINFO\tdebutils/verify.go:150\tSearching\r",
		want: "2026-09-04T11:36:46.698Z\tINFO\tdebutils/verify.go:150\tSearching",
	}, {
		name: "entrypoint line keeps its own timestamp",
		in:   "[2026-09-04T10:15:30.360Z] 2026-09-04T10:15:30Z [entrypoint] stage=clone\r",
		want: "2026-09-04T10:15:30Z [entrypoint] stage=clone",
	}, {
		name: "pipeline line with no inner timestamp",
		in:   "[2026-09-04T11:36:48.192Z] Finished: SUCCESS\r",
		want: "Finished: SUCCESS",
	}, {
		name: "a blank timestamped line collapses to empty, not to a stray prefix",
		in:   "[2026-09-04T11:36:48.192Z] \r",
		want: "",
	}, {
		name: "dispatcher lines are ours: no prefix, no CR, unchanged",
		in:   "[dispatcher] Picked worker worker-06 (blue)",
		want: "[dispatcher] Picked worker worker-06 (blue)",
	}, {
		name: "a bracketed line that is not a timestamp is left alone",
		in:   "[entrypoint] stage=tls-preflight\r",
		want: "[entrypoint] stage=tls-preflight",
	}}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := normaliseConsoleLine(c.in)
			if got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
			// Reproduce the UI's cleanLine: anything still ending in \r renders as
			// the empty string.
			if got != "" && strings.HasSuffix(got, "\r") {
				t.Errorf("would render empty in the UI: %q", got)
			}
		})
	}
}

// The artifact scraper reads normalised lines, so its markers must still match
// once the Jenkins prefix has been removed.
func TestScraperMatchesNormalisedLines(t *testing.T) {
	s := newArtifactScraper()
	s.observe(normaliseConsoleLine(
		"[2026-09-04T11:36:48.192Z] Artefacts published to: https://artifacts.example.com/artifactory/x/y/\r"))
	s.observe(normaliseConsoleLine(
		"[2026-09-04T11:36:48.192Z] + image.raw.gz (1234 bytes, sha256=" + strings.Repeat("a", 64) + ")\r"))

	if got := s.artifactoryURL(); got != "https://artifacts.example.com/artifactory/x/y/" {
		t.Errorf("artifactory url = %q", got)
	}
	arts := s.artifacts()
	if len(arts) != 1 || arts[0].Name != "image.raw.gz" {
		t.Fatalf("artifacts = %+v", arts)
	}
}
