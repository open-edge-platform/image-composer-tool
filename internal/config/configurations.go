package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// joinedConfigurationLines finds systemConfig.configurations commands written
// across several lines of the file in a form YAML joins into one line: a plain
// or quoted value continued on the next line, or a folded (>) block. Only a
// literal block (cmd: |) keeps its lines, so in any other form the lines after
// the first run as arguments of the first command, not as commands of their
// own, and the build doesn't notice. It returns one warning per command.
func joinedConfigurationLines(data []byte) []string {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 {
		return nil
	}
	configs := mappingValue(mappingValue(doc.Content[0], "systemConfig"), "configurations")
	if configs == nil || configs.Kind != yaml.SequenceNode {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	var warnings []string
	for i, item := range configs.Content {
		key, value := mappingPair(item, "cmd")
		if value == nil || value.Kind != yaml.ScalarNode || !spansLines(lines, key, value) {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"systemConfig.configurations[%d].cmd (line %d) spans several lines but is not a \"cmd: |\" block, "+
				"so YAML joins them into one line and only one command runs. "+
				"Use \"cmd: |\" to keep each line a separate command.", i, value.Line))
	}
	return warnings
}

// spansLines reports whether a cmd value is written over more than one line
// in a form that joins them.
func spansLines(lines []string, key, value *yaml.Node) bool {
	switch {
	case value.Style&yaml.LiteralStyle != 0:
		return false
	case value.Style&yaml.FoldedStyle != 0:
		return true
	case value.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0:
		return !closesOnLine(lines[value.Line-1], value.Column-1, value.Style&yaml.DoubleQuotedStyle != 0)
	}
	// A plain value continues on the next non-blank line when that line is
	// indented past the cmd key and isn't a comment. A sibling key (stage:)
	// sits at the key's indent, the next list item less.
	for _, next := range lines[value.Line:] {
		trimmed := strings.TrimSpace(next)
		if trimmed == "" {
			continue
		}
		indent := len(next) - len(strings.TrimLeft(next, " "))
		return indent > key.Column-1 && !strings.HasPrefix(trimmed, "#")
	}
	return false
}

// closesOnLine reports whether the quoted value opening at line[start] is
// closed on the same line.
func closesOnLine(line string, start int, double bool) bool {
	if start >= len(line) {
		return false
	}
	for i := start + 1; i < len(line); i++ {
		switch {
		case double && line[i] == '\\':
			i++
		case double && line[i] == '"':
			return true
		case !double && line[i] == '\'':
			if i+1 < len(line) && line[i+1] == '\'' {
				i++
				continue
			}
			return true
		}
	}
	return false
}

// mappingPair returns the key and value nodes of key in a mapping node.
func mappingPair(n *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i], n.Content[i+1]
		}
	}
	return nil, nil
}

func mappingValue(n *yaml.Node, key string) *yaml.Node {
	_, v := mappingPair(n, key)
	return v
}
