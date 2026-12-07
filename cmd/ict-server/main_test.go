// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

func TestEnvHelpers(t *testing.T) {
	t.Setenv("ICT_TEST_STR", "set")
	t.Setenv("ICT_TEST_EMPTY", "")
	t.Setenv("ICT_TEST_BOOL", "true")
	t.Setenv("ICT_TEST_BAD_BOOL", "maybe")
	t.Setenv("ICT_TEST_INT", "7")
	t.Setenv("ICT_TEST_BAD_INT", "seven")

	if got := envOrDefault("ICT_TEST_STR", "def"); got != "set" {
		t.Errorf("envOrDefault set = %q", got)
	}
	if got := envOrDefault("ICT_TEST_EMPTY", "def"); got != "def" {
		t.Errorf("envOrDefault empty = %q, want the default", got)
	}
	if got := envOr("ICT_TEST_UNSET_XYZ", "def"); got != "def" {
		t.Errorf("envOr unset = %q, want the default", got)
	}
	if !envBool("ICT_TEST_BOOL", false) || !envBool("ICT_TEST_BAD_BOOL", true) || envBool("ICT_TEST_BAD_BOOL", false) {
		t.Error("envBool: want the parsed value, or the default when it does not parse")
	}
	if envInt("ICT_TEST_INT", 1) != 7 || envInt("ICT_TEST_BAD_INT", 4) != 4 {
		t.Error("envInt: want the parsed value, or the default when it does not parse")
	}
}

func TestRootCommandDefaults(t *testing.T) {
	t.Setenv("JENKINS_WORKERS_PATH", "")
	t.Setenv("JENKINS_MAX_CONCURRENT", "")
	cmd := newRootCommand()
	for flag, want := range map[string]string{
		"host":                   "127.0.0.1",
		"port":                   "8080",
		"templates-dir":          "image-templates",
		"manifest":               "",
		"package-repos":          "",
		"edge-pack":              "",
		"jenkins-workers-path":   "ict-farm/workers",
		"jenkins-max-concurrent": "4",
		"sso":                    "false",
		"database-schema":        "ict",
	} {
		f := cmd.Flags().Lookup(flag)
		if f == nil {
			t.Errorf("--%s is missing", flag)
			continue
		}
		if f.DefValue != want {
			t.Errorf("--%s default = %q, want %q", flag, f.DefValue, want)
		}
	}
}

// executeServe refuses to start on each of these before it opens a database or
// a listener.
func TestExecuteServeRefusesIncompleteConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"no farm", nil, nil, "no build farm configured"},
		{"bad environment", nil, []string{"--jenkins-url=http://jenkins.invalid", "--jenkins-user=u", "--jenkins-token=t", "--environment=Not Valid"}, "invalid --environment"},
		{"no database", map[string]string{"PGHOST": ""}, []string{"--jenkins-url=http://jenkins.invalid", "--jenkins-user=u", "--jenkins-token=t", "--database-url="}, "no build-history database configured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"JENKINS_URL", "JENKINS_USER", "JENKINS_TOKEN", "ICT_ENVIRONMENT", "DATABASE_URL", "SSO_AUTH"} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cmd := newRootCommand()
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
