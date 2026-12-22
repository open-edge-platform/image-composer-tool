package overlay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// Producing the output ISO: the overlay's upper directory becomes a squashfs layer,
// and the ISO is written again from the original's files plus the staged additions.
// The original's boot setup (BIOS and UEFI El Torito entries, the hybrid MBR/GPT
// and its appended EFI partition) is replayed from what xorriso reports for the
// original, so the new ISO boots from a CD and from a USB stick as the original does.

// squashLayer writes the directory srcDir as a squashfs image. Ownership and
// extended attributes are kept: the upper directory holds overlayfs whiteouts and
// opaque-directory markers that hide files of the layers below it.
//
// The layer's root directory takes rootMode, not the mode of srcDir: the upper
// directory is private scratch space, and a root that is not traversable would stop
// every user but root from reaching anything in the installed system. rootMode is the
// mode of the baseline's top layer root.
func squashLayer(srcDir, dst string, rootMode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dst), err)
	}
	cmd := squashCommand(srcDir, dst, rootMode)
	if _, err := shell.ExecCmd(cmd, true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("build the overlay layer: %w", err)
	}
	return nil
}

// squashCommand is the mksquashfs command line for squashLayer.
func squashCommand(srcDir, dst string, rootMode os.FileMode) string {
	return fmt.Sprintf("mksquashfs %s %s -comp xz -noappend -no-progress -root-mode %04o",
		shell.QuoteArg(srcDir), shell.QuoteArg(dst), rootMode.Perm())
}

// isoBootRecipe returns, as separate arguments, the xorriso options that recreate
// the boot setup of the ISO at isoPath.
func isoBootRecipe(isoPath string) ([]string, error) {
	if err := checkISOPathChars(isoPath); err != nil {
		return nil, err
	}
	out, err := shell.ExecCmd("xorriso -indev "+shell.QuoteArg(isoPath)+" -report_el_torito as_mkisofs", false, shell.HostPath, nil)
	if err != nil {
		return nil, fmt.Errorf("read the boot setup of %s: %w", filepath.Base(isoPath), err)
	}
	args, err := parseBootRecipe(out)
	if err != nil {
		return nil, fmt.Errorf("read the boot setup of %s: %w", filepath.Base(isoPath), err)
	}
	return args, nil
}

// parseBootRecipe turns the report of xorriso -report_el_torito as_mkisofs into
// arguments for the new ISO.
func parseBootRecipe(report string) ([]string, error) {
	// The recipe is the lines of options; xorriso's own notes are the other lines.
	// The fixed date is dropped by line, before the words are split: a fixed date
	// would make the new ISO claim the original's build time, and a word that only
	// looks like it (a volume ID of "--modification-date=x" after -V) is a value.
	var recipe []string
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "--modification-date=") {
			recipe = append(recipe, line)
		}
	}
	args, err := splitShellWords(strings.Join(recipe, "\n"))
	if err != nil {
		return nil, err
	}
	hasBoot := false
	for _, a := range args {
		hasBoot = hasBoot || a == "-b" || a == "-e"
	}
	if !hasBoot {
		return nil, errors.New("no El Torito boot image, so it is not a bootable installer ISO")
	}
	return args, nil
}

// isoBootFilesFn is the seam over reading which files of the ISO xorriso writes itself.
var isoBootFilesFn = isoBootFiles

// isoBootFiles returns the files of the ISO at isoPath that repacking regenerates.
func isoBootFiles(isoPath string) ([]string, error) {
	recipe, err := isoBootRecipe(isoPath)
	if err != nil {
		return nil, err
	}
	return bootFilesOf(recipe), nil
}

// bootFilesOf returns the paths, relative to the ISO's root, of the boot catalog (-c)
// and the boot images (-b) a recipe names: xorriso writes the catalog and patches the
// images (-boot-info-table) while it repacks, so their content is not the original's.
func bootFilesOf(recipe []string) []string {
	var files []string
	for i := 0; i+1 < len(recipe); i++ {
		switch recipe[i] {
		case "-b", "-c", "-eltorito-boot", "-eltorito-catalog":
			if name := strings.TrimLeft(recipe[i+1], "/"); name != "" && !strings.HasPrefix(name, "-") {
				files = append(files, name)
			}
		}
	}
	return files
}

// repackISO writes the ISO out from the tree at treeDir, with the boot setup of
// the ISO at origISO.
func repackISO(origISO, treeDir, out string) error {
	recipe, err := isoBootRecipe(origISO)
	if err != nil {
		return err
	}
	args := append([]string{"-as", "mkisofs"}, recipe...)
	args = append(args, "-r", "-J", "-joliet-long", "-l", "-iso-level", "3", "-o", out, treeDir)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shell.QuoteArg(a)
	}
	if _, err := shell.ExecCmd("xorriso "+strings.Join(quoted, " "), true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("write the ISO: %w", err)
	}
	return nil
}

// splitShellWords splits text the way a POSIX shell splits a command line into
// words, for the quoting xorriso uses (single quotes, with '"'"' for a quote). It
// does no expansion of any kind.
func splitShellWords(text string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == '"' && r == '\\' && i+1 < len(runes) && strings.ContainsRune("\\\"$`", runes[i+1]):
			// In double quotes a backslash escapes only these characters.
			i++
			cur.WriteRune(runes[i])
		case quote != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == '\\' && i+1 < len(runes):
			i++
			cur.WriteRune(runes[i])
			inWord = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in %q", text)
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}
