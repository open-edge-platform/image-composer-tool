package main

import (
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

// An ISO overlay has no live-installer to check, but the additional files its own template
// names must exist: a missing one would be dropped with only a warning.
func TestValidateISOInputsChecksAnISOOverlaysAdditionalFiles(t *testing.T) {
	template := &config.ImageTemplate{
		Baseline: &config.Baseline{Mode: config.BaselineModeOverlay, Source: &config.BaselineSource{Format: config.BaselineFormatISO}},
	}
	template.SystemConfig.AdditionalFiles = []config.AdditionalFileInfo{{Local: "/nonexistent/ict-test/file.conf", Final: "/etc/file.conf"}}
	err := validateISOInputs(template)
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/ict-test/file.conf") {
		t.Fatalf("err = %v, want the missing additional file named", err)
	}
	template.SystemConfig.AdditionalFiles = nil
	if err := validateISOInputs(template); err != nil {
		t.Fatalf("an ISO overlay with no additional files was refused: %v", err)
	}
}
