// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

// The Web UI links an artifact's url as is, so only an absolute http(s) URL
// from the build service may reach it.
func TestFromArtifactPassesOnlyHTTPURLs(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want string
	}{
		{"https://artifacts.example.com/b1/image.raw.gz", "https://artifacts.example.com/b1/image.raw.gz"},
		{"http://10.0.0.5:8081/b1/image.raw.gz", "http://10.0.0.5:8081/b1/image.raw.gz"},
		{"HTTPS://artifacts.example.com/x", "HTTPS://artifacts.example.com/x"},
		{"javascript:alert(document.cookie)", ""},
		{"JavaScript:alert(1)", ""},
		{"data:text/html,<script>alert(1)</script>", ""},
		{"//evil.example.com/x", ""},
		{"/api/v1/builds/b1/artifacts/x", ""},
		{"https:///no-host", ""},
		{"ftp://artifacts.example.com/x", ""},
		{"", ""},
	} {
		got := fromArtifact(service.Artifact{Name: "x", Type: "image", URL: tc.url})
		if s := derefStr(got.Url); s != tc.want {
			t.Errorf("url %q: got %q, want %q", tc.url, s, tc.want)
		}
	}
}
