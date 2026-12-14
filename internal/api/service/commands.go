// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxCommands bounds how many commands one selection may reorder, matching the
// OpenAPI maxItems. A request-size guard: the order must name exactly the
// template's own commands anyway, so no template near it could be built.
const maxCommands = 1024

// errBadCommandOrder marks a command order the matched template can't take, a
// client error.
var errBadCommandOrder = errors.New("bad command order")

// CommandSection is one run of a template's own systemConfig.configurations
// commands, as the Advanced tab's CMD Config step shows them: a comment and the
// commands it describes. Template authors comment a group of commands rather
// than each one ("# Install NPU driver for PTL" above five), so the comment is
// what names the group.
type CommandSection struct {
	// Comment is the comment above the section's first command (or after it on
	// the same line), with the '#' markers stripped and a blank comment line
	// kept as an empty line. Empty for a command no comment describes, which is
	// then a section of its own.
	Comment  string
	Commands []string
}

// configurationsNode returns the systemConfig.configurations sequence of a
// parsed template, or nil when the template declares none.
func configurationsNode(doc *yaml.Node) *yaml.Node {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	seq := mappingValue(mappingValue(doc.Content[0], "systemConfig"), "configurations")
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	return seq
}

// mappingValue returns the value under key in a mapping node, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// itemCommand returns a configurations entry's cmd value.
func itemCommand(item *yaml.Node) string {
	if v := mappingValue(item, "cmd"); v != nil {
		return v.Value
	}
	return ""
}

// itemComment returns the comment describing a configurations entry: the one
// above it, else one trailing it on the same line. yaml.v3 attaches the whole
// comment block above an entry to it, blank comment lines included, and never
// to the entry before.
func itemComment(item *yaml.Node) string {
	c := item.HeadComment
	if c == "" && len(item.Content) > 0 {
		c = item.Content[0].HeadComment
	}
	if c == "" {
		c = item.LineComment
		if v := mappingValue(item, "cmd"); c == "" && v != nil {
			c = v.LineComment
		}
	}
	lines := strings.Split(c, "\n")
	for i, l := range lines {
		l = strings.TrimSpace(l)
		l = strings.TrimPrefix(l, "#")
		lines[i] = strings.TrimSpace(l)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// commandSections groups a template's own systemConfig.configurations commands
// by the comments that describe them. A commented command starts a section,
// and the uncommented commands after it join that section; an uncommented
// command with no comment above it stands alone. Nil when the template runs no
// commands of its own (commands an extends parent or the OS defaults add are
// not in this file, and not reorderable).
func commandSections(text []byte) ([]CommandSection, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, err
	}
	seq := configurationsNode(&doc)
	if seq == nil {
		return nil, nil
	}
	var out []CommandSection
	for _, item := range seq.Content {
		comment := itemComment(item)
		cmd := itemCommand(item)
		if comment == "" && len(out) > 0 && out[len(out)-1].Comment != "" {
			last := &out[len(out)-1]
			last.Commands = append(last.Commands, cmd)
			continue
		}
		out = append(out, CommandSection{Comment: comment, Commands: []string{cmd}})
	}
	return out, nil
}

// reorderCommands returns the template text with its own
// systemConfig.configurations entries in the given order, and whether that
// differs from the order it had. order must name exactly the template's
// commands - the same strings, each as many times as the template runs it -
// so a reorder can never add, drop or change a command. Each entry keeps its
// own comment, and nothing else in the template changes.
func reorderCommands(text []byte, order []string) ([]byte, bool, error) {
	if len(order) > maxCommands {
		return nil, false, fmt.Errorf("%w: at most %d commands can be reordered", errBadCommandOrder, maxCommands)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, false, fmt.Errorf("parsing template: %w", err)
	}
	seq := configurationsNode(&doc)
	if seq == nil {
		return nil, false, fmt.Errorf("%w: the template runs no commands of its own", errBadCommandOrder)
	}
	if len(order) != len(seq.Content) {
		return nil, false, fmt.Errorf("%w: the template runs %d commands, the order names %d",
			errBadCommandOrder, len(seq.Content), len(order))
	}
	// Entries by command, in template order, so identical commands keep their
	// relative order and each entry is used once.
	byCmd := make(map[string][]*yaml.Node, len(seq.Content))
	for _, item := range seq.Content {
		cmd := itemCommand(item)
		byCmd[cmd] = append(byCmd[cmd], item)
	}
	reordered := make([]*yaml.Node, 0, len(order))
	changed := false
	for i, cmd := range order {
		items := byCmd[cmd]
		if len(items) == 0 {
			return nil, false, fmt.Errorf("%w: %q is not one of the template's commands, or is named more often than the template runs it",
				errBadCommandOrder, truncate(cmd, 80))
		}
		byCmd[cmd] = items[1:]
		if items[0] != seq.Content[i] {
			changed = true
		}
		reordered = append(reordered, items[0])
	}
	if !changed {
		return text, false, nil
	}
	seq.Content = reordered
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, false, fmt.Errorf("writing reordered template: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, false, fmt.Errorf("writing reordered template: %w", err)
	}
	return buf.Bytes(), true, nil
}

// truncate shortens s to at most n runes for an error message.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
