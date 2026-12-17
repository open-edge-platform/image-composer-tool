// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package ictapi

import (
	"path/filepath"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		compare func(a, b string) (int, error)
		a, b    string
		wantNeg bool
	}{
		{name: "debian", compare: CompareDebianVersions, a: "1.0-1", b: "1.0-2", wantNeg: true},
		{name: "debian tilde sorts first", compare: CompareDebianVersions, a: "1.0~rc1", b: "1.0", wantNeg: true},
		{name: "rpm", compare: CompareRPMVersions, a: "1.10", b: "1.9", wantNeg: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.compare(tc.a, tc.b)
			if err != nil {
				t.Fatalf("compare(%q, %q): %v", tc.a, tc.b, err)
			}
			if (got < 0) != tc.wantNeg {
				t.Errorf("compare(%q, %q) = %d, want negative=%v", tc.a, tc.b, got, tc.wantNeg)
			}
		})
	}
}

func TestClassifyArtifact(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want ArtifactType
	}{
		{name: "image.raw.gz", want: ArtifactImage},
		{name: "image.iso", want: ArtifactImage},
		{name: "build.log", want: ArtifactUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ClassifyArtifact(tc.name); got != tc.want {
				t.Errorf("ClassifyArtifact(%q) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

func TestValidateUserTemplateIssuesReportsErrors(t *testing.T) {
	t.Parallel()
	issues := ValidateUserTemplateIssues([]byte(`{"image": 1}`))
	if len(issues) == 0 || issues[0].Severity != SeverityError {
		t.Fatalf("ValidateUserTemplateIssues(bad) = %+v, want an error issue", issues)
	}
}

func TestDefaultsAreUsable(t *testing.T) {
	t.Parallel()
	if Logger() == nil {
		t.Error("Logger() = nil")
	}
	if NewSecureHTTPClient() == nil {
		t.Error("NewSecureHTTPClient() = nil")
	}
	if err := ValidateStructStrings(&struct{ S string }{S: "ok"}, DefaultInputLimits()); err != nil {
		t.Errorf("ValidateStructStrings(ok) = %v", err)
	}
	if ver, _, _ := BuildInfo(); ver == "" {
		t.Error("BuildInfo() version is empty")
	}
}

// Not parallel: it changes the engine's global configuration directory.
func TestSetConfigDir(t *testing.T) {
	saved, err := ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { SetConfigDir(saved) })
	dir := t.TempDir()
	SetConfigDir(dir)
	got, err := ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.Abs(dir); got != want {
		t.Errorf("ConfigDir() = %q after SetConfigDir(%q), want %q", got, dir, want)
	}
}
