package sourceprovenance

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func ReadDpkgInventory(root string) ([]InstalledPackage, error) {
	statusPath := filepath.Join(filepath.Clean(root), "var", "lib", "dpkg", "status")
	data, err := os.ReadFile(statusPath)
	if err != nil {
		return nil, fmt.Errorf("reading dpkg status database: %w", err)
	}
	var packages []InstalledPackage
	for _, stanza := range strings.Split(string(data), "\n\n") {
		fields := parseDeb822Fields(stanza)
		if fields["Package"] == "" {
			continue
		}
		source, hasSource := fields["Source"]
		sourceName, sourceVersion := ParseDebSourceField(fields["Package"], fields["Version"], source, hasSource)
		packages = append(packages, InstalledPackage{
			Name: fields["Package"], Version: fields["Version"], Arch: fields["Architecture"],
			MultiArch: fields["Multi-Arch"], SourceName: sourceName, SourceVersion: sourceVersion,
			Installed: isInstalled(fields["Status"]),
		})
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("dpkg status database contained no packages")
	}
	return packages, nil
}

func ParseDebSourceField(name, version, source string, hasSource bool) (string, string) {
	if !hasSource {
		return name, version
	}
	fields := strings.Fields(source)
	if len(fields) == 1 && !strings.ContainsAny(fields[0], "()") {
		return fields[0], version
	}
	if len(fields) == 2 && !strings.ContainsAny(fields[0], "()") &&
		strings.HasPrefix(fields[1], "(") && strings.HasSuffix(fields[1], ")") {
		parsedVersion := strings.TrimSuffix(strings.TrimPrefix(fields[1], "("), ")")
		if parsedVersion != "" && !strings.ContainsAny(parsedVersion, "()") {
			return fields[0], parsedVersion
		}
	}
	return "", ""
}

func parseDeb822Fields(stanza string) map[string]string {
	fields := make(map[string]string)
	lastKey := ""
	for _, line := range strings.Split(stanza, "\n") {
		if line == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if lastKey != "" {
				fields[lastKey] += " " + strings.TrimSpace(line)
			}
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		fields[key] = strings.TrimSpace(value)
		lastKey = key
	}
	return fields
}

func isInstalled(status string) bool {
	fields := strings.Fields(status)
	return len(fields) > 0 && fields[len(fields)-1] == "installed"
}
