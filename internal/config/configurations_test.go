package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestJoinedConfigurationLines(t *testing.T) {
	cases := []struct {
		name     string
		entries  string
		wantLine []int // lines a warning names
	}{
		{"plain continued", "    - cmd: echo a >> /tmp/f\n        echo b >> /tmp/f\n", []int{3}},
		{"double-quoted continued", "    - cmd: \"echo a >> /tmp/f\n        echo b >> /tmp/f\"\n", []int{3}},
		{"single-quoted continued", "    - cmd: 'echo a >> /tmp/f\n        echo b >> /tmp/f'\n", []int{3}},
		{"folded block", "    - cmd: >\n        echo a\n        echo b\n", []int{3}},
		{"literal block", "    - cmd: |\n        echo a\n        echo b\n", nil},
		{"one line each", "    - cmd: echo a\n    - cmd: \"echo 'b' \\\" c\"\n    - cmd: 'it''s'\n", nil},
		{"followed by stage", "    - cmd: echo a\n      stage: post-bootloader\n", nil},
		{"followed by a comment", "    - cmd: echo a\n      # a note\n    - cmd: echo b\n", nil},
		{"named and described", "    - name: A\n      description: B\n      cmd: echo a\n", nil},
		{"second of two", "    - cmd: echo a\n    - cmd: echo b\n        echo c\n", []int{4}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := joinedConfigurationLines([]byte("systemConfig:\n  configurations:\n" + tc.entries))
			if len(got) != len(tc.wantLine) {
				t.Fatalf("got %d warnings %q, want lines %v", len(got), got, tc.wantLine)
			}
			for i, line := range tc.wantLine {
				if want := "(line " + strconv.Itoa(line) + ")"; !strings.Contains(got[i], want) {
					t.Errorf("warning %q does not name %s", got[i], want)
				}
				if !strings.Contains(got[i], `"cmd: |"`) {
					t.Errorf("warning %q does not say to use cmd: |", got[i])
				}
			}
		})
	}
}

func TestJoinedConfigurationLinesIgnoresOtherShapes(t *testing.T) {
	for _, data := range []string{"", "not: [valid", "systemConfig: x\n", "systemConfig:\n  configurations: {}\n"} {
		if got := joinedConfigurationLines([]byte(data)); got != nil {
			t.Errorf("joinedConfigurationLines(%q) = %q, want none", data, got)
		}
	}
}

func TestConfigurationNameAndDescription(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.yml")
	data := `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: t
  configurations:
    - name: ROS 2 setup
      description: Source ROS 2 in every shell
      cmd: |
        set -e
        echo a
`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	tmpl, err := LoadTemplate(path, false)
	if err != nil {
		t.Fatalf("LoadTemplate: %v", err)
	}
	want := ConfigurationInfo{Name: "ROS 2 setup", Description: "Source ROS 2 in every shell", Cmd: "set -e\necho a\n"}
	if got := tmpl.SystemConfig.Configurations; len(got) != 1 || got[0] != want {
		t.Fatalf("configurations = %+v, want [%+v]", got, want)
	}

	// An extends layer's commands follow the parent's, names and all.
	merged := mergeConfigurations([]ConfigurationInfo{{Name: "parent", Cmd: "echo p"}}, tmpl.SystemConfig.Configurations)
	if len(merged) != 2 || merged[0].Name != "parent" || merged[1] != want {
		t.Errorf("merged = %+v, want the parent's then %+v", merged, want)
	}
}
