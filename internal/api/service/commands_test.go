// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"gopkg.in/yaml.v3"
)

// commandsTemplate is minimalTemplate with commands of its own: two commented
// sections, an uncommented command before them, and one with a line comment.
const commandsTemplate = minimalTemplate + `systemConfig:
  name: test
  configurations:
    - cmd: "echo first"
    # Install the tools
    # (two lines of comment)
    - cmd: "mkdir -p /tmp/tools"
    - cmd: "touch /tmp/tools/a"

    # == Set hostname ==
    - cmd: "echo host > /etc/hostname"
    - cmd: "echo last" # trailing note
`

var commandsTemplateOrder = []string{
	"echo first", "mkdir -p /tmp/tools", "touch /tmp/tools/a", "echo host > /etc/hostname", "echo last",
}

func TestCommandSections(t *testing.T) {
	got, err := commandSections([]byte(commandsTemplate))
	if err != nil {
		t.Fatalf("commandSections: %v", err)
	}
	want := []CommandSection{
		{Comment: "", Commands: []string{"echo first"}},
		{Comment: "Install the tools\n(two lines of comment)", Commands: []string{"mkdir -p /tmp/tools", "touch /tmp/tools/a"}},
		{Comment: "== Set hostname ==", Commands: []string{"echo host > /etc/hostname"}},
		{Comment: "trailing note", Commands: []string{"echo last"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sections =\n%#v\nwant\n%#v", got, want)
	}

	// Uncommented commands with no comment above them stand alone, rather than
	// becoming one section no comment names.
	got, err = commandSections([]byte(minimalTemplate + "systemConfig:\n  configurations:\n    - cmd: a\n    - cmd: b\n"))
	if err != nil {
		t.Fatalf("commandSections: %v", err)
	}
	if want := []CommandSection{{Commands: []string{"a"}}, {Commands: []string{"b"}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("uncommented sections = %#v, want %#v", got, want)
	}

	if got, err := commandSections([]byte(minimalTemplate)); err != nil || got != nil {
		t.Errorf("template without commands: sections = %#v, err = %v; want nil, nil", got, err)
	}
}

// The catalog's templates with commands, read back in full: every command is
// in exactly one section, in the order the template runs them, and the
// comments that name sections are the ones the authors wrote.
func TestCommandSectionsCatalogTemplates(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "image-templates")
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".yml" {
			files = append(files, p)
		}
		return err
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("no catalog templates under %s: %v", dir, err)
	}
	withCommands := 0
	sawPTL := false
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), ".") {
			continue // a server-written leftover (.ict-adv-*, .ict-open-*)
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sections, err := commandSections(raw)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
			continue
		}
		if filepath.Base(f) == "ubuntu24-x86_64-minimal-ptl-pv-raw.yml" {
			sawPTL = true
			// Found by its comment: a copy of the catalog may add sections around it.
			npu := -1
			for i, s := range sections {
				if s.Comment == "Install NPU driver for PTL" {
					npu = i
				}
			}
			if npu < 0 || len(sections[npu].Commands) != 5 {
				t.Errorf("PTL sections = %#v; want an NPU driver section with 5 commands", sections)
			}
		}
		tmpl, err := config.LoadTemplate(f, false)
		if err != nil {
			continue // not a standalone template this test can compare against
		}
		var want, got []string
		for _, c := range tmpl.SystemConfig.Configurations {
			want = append(want, c.Cmd)
		}
		for _, s := range sections {
			if len(s.Commands) == 0 {
				t.Errorf("%s: empty section %q", filepath.Base(f), s.Comment)
			}
			got = append(got, s.Commands...)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: sections hold\n%q\nwant the template's commands\n%q", filepath.Base(f), got, want)
		}
		if len(sections) > 0 {
			withCommands++
		}
	}
	t.Logf("%d catalog templates, %d with commands of their own", len(files), withCommands)
	if withCommands == 0 || !sawPTL {
		t.Errorf("checked %d catalog templates with commands, PTL seen: %v; want some, PTL among them", withCommands, sawPTL)
	}
}

func TestReorderCommands(t *testing.T) {
	order := []string{"echo host > /etc/hostname", "echo first", "touch /tmp/tools/a", "mkdir -p /tmp/tools", "echo last"}
	out, changed, err := reorderCommands([]byte(commandsTemplate), order)
	if err != nil || !changed {
		t.Fatalf("reorderCommands: changed = %v, err = %v", changed, err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "t.yml")
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
	tmpl, err := config.LoadTemplate(p, false)
	if err != nil {
		t.Fatalf("reordered template does not load: %v\n%s", err, out)
	}
	var got []string
	for _, c := range tmpl.SystemConfig.Configurations {
		got = append(got, c.Cmd)
	}
	if !reflect.DeepEqual(got, order) {
		t.Errorf("reordered commands = %q, want %q", got, order)
	}
	if tmpl.Image.Name != "test-image" || tmpl.SystemConfig.Name != "test" {
		t.Errorf("reorder changed the rest of the template: image %q, systemConfig %q", tmpl.Image.Name, tmpl.SystemConfig.Name)
	}
	// Each command keeps its own comment.
	sections, _ := commandSections(out)
	if sections[0].Comment != "== Set hostname ==" || sections[0].Commands[0] != "echo host > /etc/hostname" {
		t.Errorf("comment did not travel with its command: %#v", sections[0])
	}

	// The order the template already has changes nothing, byte for byte.
	out, changed, err = reorderCommands([]byte(commandsTemplate), commandsTemplateOrder)
	if err != nil || changed || string(out) != commandsTemplate {
		t.Errorf("same order: changed = %v, err = %v, text changed = %v", changed, err, string(out) != commandsTemplate)
	}

	// Identical commands are interchangeable, but each is used once.
	dup := minimalTemplate + "systemConfig:\n  configurations:\n    - cmd: a\n    - cmd: b\n    - cmd: a\n"
	if _, changed, err := reorderCommands([]byte(dup), []string{"b", "a", "a"}); err != nil || !changed {
		t.Errorf("reorder with a duplicate: changed = %v, err = %v", changed, err)
	}

	bad := map[string][]string{
		"too few":          commandsTemplateOrder[:4],
		"a new command":    append(append([]string{}, commandsTemplateOrder[:4]...), "rm -rf /"),
		"a command twice":  append(append([]string{}, commandsTemplateOrder[:4]...), "echo first"),
		"an edited one":    append(append([]string{}, commandsTemplateOrder[:4]...), "echo last "),
		"over the maximum": make([]string, maxCommands+1),
	}
	for name, order := range bad {
		if _, _, err := reorderCommands([]byte(commandsTemplate), order); !errors.Is(err, errBadCommandOrder) {
			t.Errorf("%s: err = %v, want errBadCommandOrder", name, err)
		}
	}
	if _, _, err := reorderCommands([]byte(minimalTemplate), []string{"a"}); !errors.Is(err, errBadCommandOrder) {
		t.Errorf("template without commands: err = %v, want errBadCommandOrder", err)
	}
}

// newCommandsService is newTestService with commandsTemplate behind the
// robotics combination.
func newCommandsService(t *testing.T) (*Service, Selection) {
	t.Helper()
	s := newTestService(t)
	if err := os.WriteFile(filepath.Join(s.cfg.TemplatesDir, "robotics.yml"), []byte(commandsTemplate), 0o644); err != nil {
		t.Fatal(err)
	}
	return s, Selection{Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso"}
}

// mergedCommands returns the commands a template's text runs, in order.
func mergedCommands(t *testing.T, yamlText string) []string {
	t.Helper()
	var doc struct {
		SystemConfig struct {
			Configurations []struct {
				Cmd string `yaml:"cmd"`
			} `yaml:"configurations"`
		} `yaml:"systemConfig"`
	}
	if err := yaml.Unmarshal([]byte(yamlText), &doc); err != nil {
		t.Fatalf("parsing %s: %v", yamlText, err)
	}
	var out []string
	for _, c := range doc.SystemConfig.Configurations {
		out = append(out, c.Cmd)
	}
	return out
}

// templateCommands returns the commands a template file on disk runs, in order.
func templateCommands(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return mergedCommands(t, string(data))
}

func TestComposeCommandOrder(t *testing.T) {
	s, sel := newCommandsService(t)
	s.cfg.Authoring = true
	order := []string{"echo last", "echo first", "mkdir -p /tmp/tools", "touch /tmp/tools/a", "echo host > /etc/hostname"}

	plain, err := s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if len(plain.CommandSections) != 4 || plain.Summary.Advanced != nil {
		t.Errorf("unreordered compose: %d sections, advanced = %+v; want 4, nil", len(plain.CommandSections), plain.Summary.Advanced)
	}

	sel.Commands = order
	res, err := s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose with a reorder: %v", err)
	}
	if got := mergedCommands(t, res.YAML); !reflect.DeepEqual(got, order) {
		t.Errorf("resolved commands = %q, want %q", got, order)
	}
	if got := mergedCommands(t, res.BaseYAML); !reflect.DeepEqual(got, commandsTemplateOrder) {
		t.Errorf("baseline commands = %q, want the template's order", got)
	}
	// The sections, and the text Author mode edits, stay the template's own.
	if !reflect.DeepEqual(res.CommandSections, plain.CommandSections) {
		t.Errorf("sections followed the reorder: %#v", res.CommandSections)
	}
	if res.TemplateYAML != commandsTemplate {
		t.Errorf("TemplateYAML is not the template as written:\n%s", res.TemplateYAML)
	}
	if res.Summary.Advanced == nil || !res.Summary.Advanced.CommandsReordered {
		t.Errorf("summary does not report the reorder: %+v", res.Summary.Advanced)
	}
	if res.DeltaYAML != "" {
		t.Errorf("a reorder alone generated a delta:\n%s", res.DeltaYAML)
	}

	// With an override too, the delta extends the reordered template.
	sel.Packages = []string{"htop"}
	res, err = s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose with a reorder and a package: %v", err)
	}
	if got := mergedCommands(t, res.YAML); !reflect.DeepEqual(got, order) || !strings.Contains(res.YAML, "htop") {
		t.Errorf("resolved commands = %q (htop present: %v), want %q and the package", got, strings.Contains(res.YAML, "htop"), order)
	}
	sel.Packages = nil

	// An opened template is reordered the same way.
	sel.TemplateYAML = strings.Replace(commandsTemplate, "name: test-image", "name: opened-image", 1)
	res, err = s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose of an opened template with a reorder: %v", err)
	}
	if got := mergedCommands(t, res.YAML); !reflect.DeepEqual(got, order) || res.Summary.ImageName != "opened-image" {
		t.Errorf("opened: commands = %q, image %q; want %q, opened-image", got, res.Summary.ImageName, order)
	}
	sel.TemplateYAML = ""

	// The template's own order is no reorder at all.
	sel.Commands = commandsTemplateOrder
	res, err = s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose with the template's order: %v", err)
	}
	if res.Summary.Advanced != nil {
		t.Errorf("the template's own order reads as a change: %+v", res.Summary.Advanced)
	}

	sel.Commands = append(append([]string{}, order[:4]...), "rm -rf /")
	_, err = s.Compose(sel)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Errorf("an order with a foreign command: err = %v, want a 400", err)
	}

	if leftovers, _ := filepath.Glob(filepath.Join(s.cfg.TemplatesDir, ".ict-*")); len(leftovers) > 0 {
		t.Errorf("files left behind: %v", leftovers)
	}
}

func TestResolveBuildTemplateCommandOrder(t *testing.T) {
	s, sel := newCommandsService(t)
	order := []string{"echo last", "echo first", "mkdir -p /tmp/tools", "touch /tmp/tools/a", "echo host > /etc/hostname"}
	sel.Commands = order

	// Reordered alone: the build runs a reordered copy, which it then owns.
	req := &BuildRequest{Compose: &sel}
	path, name, retry, opened, err := s.resolveBuildTemplate(req, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBuildTemplate: %v", err)
	}
	if path != opened || name != "robotics.yml" {
		t.Errorf("path = %q, opened = %q, name = %q; want the reordered copy under the matched name", path, opened, name)
	}
	if got := templateCommands(t, path); !reflect.DeepEqual(got, order) {
		t.Errorf("built commands = %q, want %q", got, order)
	}
	if retry == nil || retry.Compose == nil || !reflect.DeepEqual(retry.Compose.Commands, order) {
		t.Errorf("retry does not carry the order: %+v", retry)
	}
	b := &build{RootDir: t.TempDir(), DeltaPath: path, OpenedPath: opened}
	b.archiveAndCleanupDelta()
	if _, err := os.Stat(opened); !os.IsNotExist(err) {
		t.Errorf("reordered template still exists after the build: %v", err)
	}

	// With an override, the delta extends the reordered copy.
	withPkg := sel
	withPkg.Packages = []string{"htop"}
	path, _, _, opened, err = s.resolveBuildTemplate(&BuildRequest{Compose: &withPkg}, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBuildTemplate with a package: %v", err)
	}
	merged, err := config.LoadAndMergeTemplate(path)
	if err != nil {
		t.Fatalf("resolving the build's delta: %v", err)
	}
	var got []string
	for _, c := range merged.SystemConfig.Configurations {
		got = append(got, c.Cmd)
	}
	if path == opened || !reflect.DeepEqual(got, order) {
		t.Errorf("delta build: path = %q, opened = %q, commands = %q; want a delta over %q", path, opened, got, order)
	}
	b = &build{RootDir: t.TempDir(), DeltaPath: path, OpenedPath: opened}
	b.archiveAndCleanupDelta()

	// Author mode: one file carries the opened template and the order.
	s.cfg.Authoring = true
	authored := sel
	authored.TemplateYAML = strings.Replace(commandsTemplate, "name: test-image", "name: opened-image", 1)
	path, _, _, opened, err = s.resolveBuildTemplate(&BuildRequest{Compose: &authored}, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBuildTemplate of an opened template: %v", err)
	}
	if got := templateCommands(t, path); path != opened || !reflect.DeepEqual(got, order) {
		t.Errorf("opened build: path = %q, opened = %q, commands = %q", path, opened, got)
	}
	b = &build{RootDir: t.TempDir(), DeltaPath: path, OpenedPath: opened}
	b.archiveAndCleanupDelta()

	// The template's own order builds the template itself, and is dropped from
	// the request so the build does not report a reorder.
	same := sel
	same.Commands = commandsTemplateOrder
	req = &BuildRequest{Compose: &same}
	path, _, _, opened, err = s.resolveBuildTemplate(req, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBuildTemplate with the template's order: %v", err)
	}
	if opened != "" || filepath.Base(path) != "robotics.yml" || req.Compose.Commands != nil {
		t.Errorf("same order: path = %q, opened = %q, commands = %q; want the template, nothing written or kept", path, opened, req.Compose.Commands)
	}
	if same.Commands == nil {
		t.Error("the caller's selection was modified")
	}

	bad := sel
	bad.Commands = order[:4]
	if _, _, _, _, err := s.resolveBuildTemplate(&BuildRequest{Compose: &bad}, t.TempDir()); err == nil {
		t.Error("an order missing a command was accepted")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(s.cfg.TemplatesDir, ".ict-*")); len(leftovers) > 0 {
		t.Errorf("files left behind: %v", leftovers)
	}
}
