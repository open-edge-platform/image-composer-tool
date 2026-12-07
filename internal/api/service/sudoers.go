// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// resolveSudoHelper returns the absolute path a sudo invocation of the given
// helper (kill/cat) will resolve to. In sudo mode (Config.Sudo) the service
// runs `sudo -n kill ...`, and sudo resolves a bare command name against *its
// own* secure_path — set in /etc/sudoers, independent of the caller's $PATH — so
// a sudoers rule for it must name the path sudo will pick, not one found on the
// invoker's $PATH (which could point at a writable/unsafe directory).
//
// We therefore query sudo's effective secure_path and probe it in order, falling
// back to the compiled-in default (the sudo default is
// /usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin). We deliberately
// do NOT fall back to exec.LookPath: matching the caller's $PATH is exactly the
// mismatch (and the unsafe-directory risk) this function exists to avoid. If the
// helper isn't found on any secure_path entry we return /usr/bin/<name> so the
// rule still names a concrete absolute path (sudoers rules require one) and a
// genuinely missing helper surfaces at runtime rather than silently.
func resolveSudoHelper(name string) string {
	for _, dir := range sudoSecurePath() {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return filepath.Join("/usr/bin", name)
}

// sudoSecurePath returns the directories sudo searches for a bare command name,
// in order. It asks the local sudo for its effective secure_path
// (`sudo -n -l`), which reflects any site override, and falls back to sudo's
// compiled-in default when that can't be read (no passwordless sudo, sudo
// absent, or secure_path not printed).
func sudoSecurePath() []string {
	// sudo's compiled-in default secure_path.
	def := []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

	out, err := exec.Command("sudo", "-n", "-l").CombinedOutput()
	if err != nil {
		return def
	}
	if dirs := parseSecurePath(string(out)); len(dirs) > 0 {
		return dirs
	}
	return def
}

// parseSecurePath extracts the secure_path directory list from `sudo -l` output,
// or nil if none is present. Split out from sudoSecurePath so it can be tested
// against real sudo formatting without invoking sudo.
func parseSecurePath(out string) []string {
	// Look for a line like: "Matching Defaults entries ... secure_path=/usr/bin:/bin"
	// or "    secure_path=...". Parse the value after "secure_path=".
	for _, line := range strings.Split(out, "\n") {
		i := strings.Index(line, "secure_path=")
		if i < 0 {
			continue
		}
		val := line[i+len("secure_path="):]
		// `sudo -l` escapes the ':' path separators as '\:' and lists the value
		// among other comma-separated Defaults tokens (e.g.
		//   secure_path=/usr/local/bin\:/usr/bin\:/bin, use_pty
		// ). Unescape the '\:' first, then cut at the first delimiter that ends the
		// value (a space or an *unescaped* comma) so trailing tokens like
		// "use_pty" don't leak in.
		val = strings.ReplaceAll(val, `\:`, ":")
		val = strings.Trim(val, `" `)
		if c := strings.IndexAny(val, " ,"); c >= 0 {
			val = val[:c]
		}
		var dirs []string
		for _, d := range strings.Split(val, ":") {
			// Strip any stray leading backslash (some sudo builds escape other
			// characters too) and surrounding space.
			d = strings.TrimSpace(strings.TrimPrefix(d, `\`))
			if d != "" {
				dirs = append(dirs, d)
			}
		}
		if len(dirs) > 0 {
			return dirs
		}
	}
	return nil
}
