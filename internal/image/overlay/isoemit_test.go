package overlay

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

func TestSplitShellWords(t *testing.T) {
	t.Parallel()
	recipe := `-V 'Ubuntu 26.04.1 LTS amd64'
--modification-date='2026082606314300'
--grub2-mbr --interval:local_fs:0s-15s:zero_mbrpt,zero_gpt:'/data/it'"'"'s.iso'
-c '/boot.catalog'
-no-emul-boot
`
	got, err := splitShellWords(recipe)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-V", "Ubuntu 26.04.1 LTS amd64",
		"--modification-date=2026082606314300",
		"--grub2-mbr", "--interval:local_fs:0s-15s:zero_mbrpt,zero_gpt:/data/it's.iso",
		"-c", "/boot.catalog", "-no-emul-boot",
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("words = %q\nwant %q", got, want)
	}
}

func TestSplitShellWordsDoesNoExpansion(t *testing.T) {
	t.Parallel()
	got, err := splitShellWords(`-V '$(touch /tmp/x) ; rm -rf /'`)
	if err != nil || len(got) != 2 || got[1] != "$(touch /tmp/x) ; rm -rf /" {
		t.Fatalf("words = %q, err = %v", got, err)
	}
}

func TestSplitShellWordsKeepsAnEscapedQuoteInsideDoubleQuotes(t *testing.T) {
	t.Parallel()
	got, err := splitShellWords(`-V "say \"hi\" \\ \x"`)
	if err != nil || len(got) != 2 || got[1] != `say "hi" \ \x` {
		t.Fatalf("words = %q, err = %v", got, err)
	}
}

func TestSplitShellWordsRejectsAnUnterminatedQuote(t *testing.T) {
	t.Parallel()
	if _, err := splitShellWords(`-V 'oops`); err == nil {
		t.Fatal("want an error")
	}
}

func TestIsoBootRecipeRejectsAPathItCannotCarry(t *testing.T) {
	t.Parallel()
	if _, err := isoBootRecipe("/data/a:b.iso"); err == nil {
		t.Fatal("a colon would end the interval path of the recipe")
	}
}

func TestSquashCommandSetsTheModeOfTheLayersRoot(t *testing.T) {
	t.Parallel()
	cmd := squashCommand("/work/upper dir", "/work/layer.squashfs", 0o755)
	for _, want := range []string{"-root-mode 0755", "'/work/upper dir'", "-noappend"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command %q lacks %q", cmd, want)
		}
	}
	if got := squashCommand("/a", "/b", os.FileMode(0o750)|os.ModeDir); !strings.Contains(got, "-root-mode 0750") {
		t.Errorf("command %q: the file type bits must not reach the mode", got)
	}
}

func TestParseBootRecipeDropsOnlyTheModificationDateOption(t *testing.T) {
	t.Parallel()
	report := `xorriso 1.5.6 : RockRidge filesystem manipulator
-V '--modification-date=custom'
--modification-date='2026082606314300'
-b '/boot/grub/i386-pc/eltorito.img'
-no-emul-boot
`
	got, err := parseBootRecipe(report)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-V", "--modification-date=custom", "-b", "/boot/grub/i386-pc/eltorito.img", "-no-emul-boot"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("args = %q\nwant %q (the volume ID is a value, the date option is dropped)", got, want)
	}
}

func TestParseBootRecipeNeedsABootImage(t *testing.T) {
	t.Parallel()
	if _, err := parseBootRecipe("-V 'data disc'\n"); err == nil || !strings.Contains(err.Error(), "El Torito") {
		t.Fatalf("err = %v", err)
	}
}

// recordingShell stands in for the shell layer: it records each command and answers
// the xorriso report and the xorriso write separately.
type recordingShell struct {
	cmds      []string
	sudo      []bool
	report    string
	reportErr error
	writeErr  error
}

func (r *recordingShell) ExecCmd(cmd string, sudo bool, _ string, _ []string) (string, error) {
	r.cmds = append(r.cmds, cmd)
	r.sudo = append(r.sudo, sudo)
	if strings.HasPrefix(cmd, "xorriso -indev") {
		return r.report, r.reportErr
	}
	return "", r.writeErr
}
func (r *recordingShell) ExecCmdSilent(cmd string, sudo bool, c string, e []string) (string, error) {
	return r.ExecCmd(cmd, sudo, c, e)
}
func (r *recordingShell) ExecCmdWithStream(cmd string, sudo bool, c string, e []string) (string, error) {
	return r.ExecCmd(cmd, sudo, c, e)
}
func (r *recordingShell) ExecCmdWithInput(_ string, cmd string, sudo bool, c string, e []string) (string, error) {
	return r.ExecCmd(cmd, sudo, c, e)
}
func (r *recordingShell) ExecCmdSilentWithInput(_ string, cmd string, sudo bool, c string, e []string) (string, error) {
	return r.ExecCmd(cmd, sudo, c, e)
}

func useRecordingShell(t *testing.T, r *recordingShell) {
	t.Helper()
	orig := shell.Default
	t.Cleanup(func() { shell.Default = orig })
	shell.Default = r
}

// What xorriso reports for a hybrid Ubuntu ISO: a BIOS boot image, an appended EFI
// partition that is also the UEFI boot image, and the hybrid MBR/GPT settings.
const hybridISOReport = `xorriso 1.5.6 : RockRidge filesystem manipulator, libburnia project.

Drive current: -indev '/data/ubuntu.iso'
Media current: stdio file, overwriteable
Media status : is written , is appendable
-V 'Ubuntu 26.04.1 LTS amd64'
--modification-date='2026082606314300'
--grub2-mbr --interval:local_fs:0s-15s:zero_mbrpt,zero_gpt:'/data/ubuntu.iso'
--protective-msdos-label
-partition_cyl_align off
-partition_offset 16
--mbr-force-bootable
-append_partition 2 28732ac11ff8d211ba4b00a0c93ec93b --interval:local_fs:5000s-9999s::'/data/ubuntu.iso'
-appended_part_as_gpt
-iso_mbr_part_type a2a0d0ebe5b9334487c068b6b72699c7
-c '/boot.catalog'
-b '/boot/grub/i386-pc/eltorito.img'
-no-emul-boot
-boot-load-size 4
-boot-info-table
--grub2-boot-info
-eltorito-alt-boot
-e '--interval:appended_partition_2_start_1250s_size_5000d:all::'
-no-emul-boot
-boot-load-size 5000
`

func TestIsoBootRecipeKeepsTheBiosUefiAndHybridOptions(t *testing.T) {
	r := &recordingShell{report: hybridISOReport}
	useRecordingShell(t, r)
	args, err := isoBootRecipe("/data/ubuntu.iso")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.cmds) != 1 || r.cmds[0] != "xorriso -indev '/data/ubuntu.iso' -report_el_torito as_mkisofs" || r.sudo[0] {
		t.Fatalf("commands = %q (sudo %v), want one read-only xorriso report", r.cmds, r.sudo)
	}
	joined := "\x00" + strings.Join(args, "\x00") + "\x00"
	for _, want := range [][]string{
		{"-V", "Ubuntu 26.04.1 LTS amd64"},
		{"--grub2-mbr", "--interval:local_fs:0s-15s:zero_mbrpt,zero_gpt:/data/ubuntu.iso"},
		{"--protective-msdos-label"}, {"--mbr-force-bootable"},
		{"-append_partition", "2", "28732ac11ff8d211ba4b00a0c93ec93b", "--interval:local_fs:5000s-9999s::/data/ubuntu.iso"},
		{"-appended_part_as_gpt"},
		{"-iso_mbr_part_type", "a2a0d0ebe5b9334487c068b6b72699c7"},
		{"-c", "/boot.catalog"},
		{"-b", "/boot/grub/i386-pc/eltorito.img"},
		{"-eltorito-alt-boot"},
		{"-e", "--interval:appended_partition_2_start_1250s_size_5000d:all::"},
		{"-boot-load-size", "5000"},
	} {
		if !strings.Contains(joined, "\x00"+strings.Join(want, "\x00")+"\x00") {
			t.Errorf("the recipe lost %q:\n%q", want, args)
		}
	}
	if strings.Contains(joined, "modification-date") {
		t.Errorf("the original's build date was kept:\n%q", args)
	}
	for _, a := range args {
		if strings.HasPrefix(a, "xorriso") || strings.HasPrefix(a, "Drive") || strings.HasPrefix(a, "Media") {
			t.Errorf("a note of xorriso's reached the recipe: %q", a)
		}
	}
}

func TestIsoBootRecipeReportsAFailedOrUnbootableReport(t *testing.T) {
	r := &recordingShell{reportErr: errors.New("xorriso: cannot open the ISO")}
	useRecordingShell(t, r)
	if _, err := isoBootRecipe("/data/ubuntu.iso"); err == nil || !strings.Contains(err.Error(), "ubuntu.iso") {
		t.Fatalf("err = %v, want the failed report named after the ISO", err)
	}
	r.reportErr, r.report = nil, "-V 'data disc'\n"
	if _, err := isoBootRecipe("/data/ubuntu.iso"); err == nil || !strings.Contains(err.Error(), "not a bootable installer ISO") {
		t.Fatalf("err = %v, want an ISO without a boot image refused", err)
	}
}

func TestRepackISOWritesTheTreeWithTheOriginalsBootSetup(t *testing.T) {
	r := &recordingShell{report: hybridISOReport}
	useRecordingShell(t, r)
	if err := repackISO("/data/ubuntu.iso", "/work/tree dir", "/work/out's.iso"); err != nil {
		t.Fatal(err)
	}
	if len(r.cmds) != 2 || !r.sudo[1] {
		t.Fatalf("commands = %q (sudo %v), want the report, then the write as root", r.cmds, r.sudo)
	}
	words, err := splitShellWords(r.cmds[1])
	if err != nil {
		t.Fatal(err)
	}
	joined := "\x00" + strings.Join(words, "\x00") + "\x00"
	if words[0] != "xorriso" || words[1] != "-as" || words[2] != "mkisofs" {
		t.Fatalf("command = %q, want xorriso -as mkisofs", words)
	}
	for _, want := range []string{
		"\x00-b\x00/boot/grub/i386-pc/eltorito.img\x00",
		"\x00-eltorito-alt-boot\x00",
		"\x00-appended_part_as_gpt\x00",
		"\x00-r\x00-J\x00-joliet-long\x00-l\x00-iso-level\x003\x00-o\x00/work/out's.iso\x00/work/tree dir\x00",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the write command lost %q:\n%q", want, words)
		}
	}
	if last := words[len(words)-1]; last != "/work/tree dir" {
		t.Errorf("last word = %q, want the tree", last)
	}
}

func TestRepackISOReportsAFailedWrite(t *testing.T) {
	r := &recordingShell{report: hybridISOReport, writeErr: errors.New("exit status 5")}
	useRecordingShell(t, r)
	if err := repackISO("/data/ubuntu.iso", "/work/tree", "/work/out.iso"); err == nil || !strings.Contains(err.Error(), "write the ISO") {
		t.Fatalf("err = %v", err)
	}
	// A report that fails stops before anything is written.
	r2 := &recordingShell{reportErr: errors.New("boom")}
	useRecordingShell(t, r2)
	if err := repackISO("/data/ubuntu.iso", "/work/tree", "/work/out.iso"); err == nil || len(r2.cmds) != 1 {
		t.Fatalf("err = %v, commands = %q; want the failure and no write", err, r2.cmds)
	}
}

func TestSquashLayerCreatesTheOutputDirectoryAndRunsMksquashfsAsRoot(t *testing.T) {
	r := &recordingShell{}
	useRecordingShell(t, r)
	dst := filepath.Join(t.TempDir(), "casper", "layers", "new.squashfs")
	if err := squashLayer("/work/upper", dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Dir(dst)); err != nil || !fi.IsDir() {
		t.Fatalf("the output directory was not created: %v", err)
	}
	if len(r.cmds) != 1 || !r.sudo[0] || r.cmds[0] != squashCommand("/work/upper", dst, 0o755) {
		t.Fatalf("commands = %q (sudo %v), want mksquashfs as root", r.cmds, r.sudo)
	}

	r = &recordingShell{writeErr: errors.New("exit status 1")}
	useRecordingShell(t, r)
	if err := squashLayer("/work/upper", dst, 0o755); err == nil || !strings.Contains(err.Error(), "build the overlay layer") {
		t.Fatalf("err = %v", err)
	}
}
