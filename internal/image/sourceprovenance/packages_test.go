package sourceprovenance

import (
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

func TestRequested(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		template *config.ImageTemplate
		want     bool
	}{
		{name: "nil template"},
		{name: "ordinary repositories", template: &config.ImageTemplate{
			PackageRepositories: []config.PackageRepository{{Codename: "stable"}},
		}},
		{name: "disabled provenance", template: &config.ImageTemplate{
			PackageRepositories: []config.PackageRepository{{
				Codename: "stable", SourceProvenance: &config.SourceProvenanceConfig{},
			}},
		}},
		{name: "repository enabled", template: &config.ImageTemplate{
			PackageRepositories: []config.PackageRepository{{
				Codename: "stable", SourceProvenance: &config.SourceProvenanceConfig{Enabled: true},
			}},
		}, want: true},
		{name: "policy enabled", template: &config.ImageTemplate{
			SourceProvenancePolicy: &config.SourceProvenancePolicy{Mode: "advisory"},
		}, want: true},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := Requested(tt.template); got != tt.want {
				t.Errorf("Requested() = %v, want %v", got, tt.want)
			}
		})
	}
}
