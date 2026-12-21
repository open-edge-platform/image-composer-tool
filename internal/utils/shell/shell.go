package shell

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

const HostPath string = "/"

var log = logger.Logger()

// currentCtx is the ctx bound by SetContext for the lifetime of a run.
// Reads happen at every command spawn; writes happen only from executeBuild
// on the main goroutine before any worker starts, so atomic.Value is sufficient.
// When unset, ctxOrBackground returns context.Background so the four Exec*
// entry points continue to work for non-build commands (validate, inspect, etc.)
// and for tests that never call SetContext.
//
// The value is wrapped in ctxHolder so atomic.Value always sees a single
// concrete type — bare context.Context values are interface-typed and stem
// from different concrete implementations (*emptyCtx, *cancelCtx, *timerCtx,
// *valueCtx), which would trip atomic.Value's identical-type invariant.
type ctxHolder struct{ ctx context.Context }

var currentCtx atomic.Value // holds ctxHolder

// SetContext binds ctx as the ambient context used by every subsequent shell
// command. The returned restore function reverts to whatever ctx was bound
// before (or unbound state) — call it via defer.
//
// Concurrency: the returned restore closure captures the previous binding at
// call time, so nested SetContext/restore pairs must be strictly LIFO on a
// single goroutine. The current build path (executeBuild → PostProcess
// wrapper → cleanup coordinator callbacks) satisfies this — only the main
// build goroutine invokes SetContext at any given time. If a future in-process
// caller invokes SetContext from multiple goroutines concurrently (e.g. an
// HTTP handler that dispatches a build in-process), the restore-chain will
// clobber and this needs to be replaced with a ctx-holder passed explicitly
// through the call graph instead of stored in an atomic global.
func SetContext(ctx context.Context) (restore func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	prev := currentCtx.Load()
	currentCtx.Store(ctxHolder{ctx: ctx})
	return func() {
		if prev == nil {
			currentCtx.Store(ctxHolder{ctx: context.Background()})
			return
		}
		currentCtx.Store(prev)
	}
}

// ctxOrBackground returns the currently bound context, or context.Background
// if SetContext has never been called.
func ctxOrBackground() context.Context {
	if v := currentCtx.Load(); v != nil {
		return v.(ctxHolder).ctx
	}
	return context.Background()
}

// applyExecAttrs configures a spawned command so that (a) it runs in its own
// process group so a single kill(-pgid) reaps every descendant (bash, sudo, and
// the real tool), and (b) ctx cancellation sends SIGTERM to that whole group.
// All four spawn sites use this to keep the pgid/kill semantics identical
// across ExecCmd, ExecCmdSilent, ExecCmdWithStream, and ExecCmdWithInput.
//
// Privilege note: the kill(-pgid) in Cancel is issued by this Go process. ICT
// is expected to run as root (the documented `sudo -E image-composer-tool
// build …`), so the parent and the root-owned sudo/tool children share the
// privilege needed for the signal to land. If ICT is ever run as a non-root
// user relying only on the per-command `sudo` prefix, the signal to the
// root-owned children would fail with EPERM and they would orphan — that path
// is unsupported.
//
// WaitDelay bounds how long cmd.Wait blocks after Cancel before the runtime
// force-kills. Note the runtime's WaitDelay SIGKILL targets cmd.Process (the
// bash group leader) only, not the whole group — the group is expected to exit
// on the SIGTERM that Cancel already delivered to -pgid (every tool ICT spawns
// terminates on SIGTERM). WaitDelay is the leader-level backstop for a wedged
// pipe, not a group-wide SIGKILL escalation.
const execCmdWaitDelay = 5 * time.Second

func applyExecAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = execCmdWaitDelay
}

// sleepCtx sleeps for d unless ctx is cancelled first; returns ctx.Err on
// cancel so the caller's retry loop can exit early.
func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

var (
	aptLockRetryAttempts = 20
	aptLockRetryDelay    = 3 * time.Second
)

var aptLockErrorMarkers = []string{
	"could not get lock",
	"unable to lock directory",
	"unable to acquire the dpkg frontend lock",
	"is another process using it",
}

var commandMap = map[string][]string{
	"apt":                {"/usr/bin/apt"},
	"apt-cache":          {"/usr/bin/apt-cache"},
	"apt-get":            {"/usr/bin/apt-get"},
	"basename":           {"/usr/bin/basename"},
	"bash":               {"/usr/bin/bash"},
	"blkid":              {"/usr/sbin/blkid", "/usr/bin/blkid"},
	"bootctl":            {"/usr/bin/bootctl"},
	"bunzip2":            {"/usr/bin/bunzip2"},
	"cat":                {"/bin/cat"},
	"cd":                 {"cd"}, // 'cd' is a shell builtin, not a standalone command
	"chroot":             {"/usr/sbin/chroot", "/usr/bin/chroot", "/sbin/chroot", "/bin/chroot"},
	"chmod":              {"/usr/bin/chmod"},
	"chown":              {"/usr/bin/chown"},
	"command":            {"command"}, // 'command' is a shell builtin
	"cp":                 {"/bin/cp", "/usr/bin/cp"},
	"crontab":            {"/usr/bin/crontab"},
	"curl":               {"/usr/bin/curl"},
	"createrepo_c":       {"/usr/bin/createrepo_c"},
	"cryptsetup":         {"/usr/sbin/cryptsetup", "/usr/bin/cryptsetup"},
	"date":               {"/usr/bin/date"},
	"dd":                 {"/usr/bin/dd"},
	"df":                 {"/usr/bin/df"},
	"dirname":            {"/usr/bin/dirname"},
	"debugfs":            {"/usr/sbin/debugfs", "/usr/bin/debugfs", "/sbin/debugfs"},
	"depmod":             {"/usr/sbin/depmod", "/sbin/depmod"},
	"dkms":               {"/usr/sbin/dkms", "/usr/bin/dkms"},
	"dnf":                {"/usr/bin/dnf"},
	"dpkg":               {"/usr/bin/dpkg"},
	"dpkg-deb":           {"/usr/bin/dpkg-deb"},
	"dpkg-divert":        {"/usr/bin/dpkg-divert"},
	"dpkg-scanpackages":  {"/usr/bin/dpkg-scanpackages"},
	"echo":               {"/bin/echo", "/usr/bin/echo"},
	"e2fsck":             {"/usr/sbin/e2fsck", "/usr/bin/e2fsck"},
	"efibootmgr":         {"/usr/bin/efibootmgr", "/sbin/efibootmgr"},
	"eject":              {"/usr/bin/eject"},
	"fallocate":          {"/usr/bin/fallocate"},
	"fdisk":              {"/usr/sbin/fdisk", "/usr/bin/fdisk"},
	"find":               {"/usr/bin/find"},
	"findmnt":            {"/usr/bin/findmnt"},
	"flock":              {"/usr/bin/flock"},
	"fuser":              {"/usr/bin/fuser"},
	"getent":             {"/usr/bin/getent"},
	"gpg":                {"/usr/bin/gpg"},
	"gpgconf":            {"/usr/bin/gpgconf"},
	"groupadd":           {"/usr/sbin/groupadd", "/usr/bin/groupadd"},
	"gunzip":             {"/usr/bin/gunzip"},
	"grep":               {"/usr/bin/grep", "/bin/grep"},
	"growpart":           {"/usr/bin/growpart"},
	"grub-mkconfig":      {"/usr/sbin/grub-mkconfig", "/usr/bin/grub-mkconfig"},
	"grub2-mkconfig":     {"/usr/sbin/grub2-mkconfig", "/usr/bin/grub2-mkconfig"},
	"gzip":               {"/usr/bin/gzip"},
	"head":               {"/usr/bin/head"},
	"ln":                 {"/usr/bin/ln"},
	"ls":                 {"/bin/ls", "/usr/bin/ls"},
	"lsof":               {"/usr/bin/lsof"},
	"lsb_release":        {"/usr/bin/lsb_release"},
	"lsblk":              {"/usr/bin/lsblk"},
	"losetup":            {"/usr/sbin/losetup", "/sbin/losetup"},
	"lvcreate":           {"/usr/sbin/lvcreate", "/usr/bin/lvcreate"},
	"mformat":            {"/usr/bin/mformat"},
	"mcopy":              {"/usr/bin/mcopy"},
	"mmdebstrap":         {"/usr/bin/mmdebstrap"},
	"mkdir":              {"/bin/mkdir"},
	"mkfs":               {"/usr/sbin/mkfs", "/usr/bin/mkfs"},
	"mksquashfs":         {"/usr/bin/mksquashfs"},
	"mkswap":             {"/usr/sbin/mkswap", "/usr/bin/mkswap"},
	"mktemp":             {"/usr/bin/mktemp"},
	"modinfo":            {"/sbin/modinfo", "/usr/sbin/modinfo"},
	"mount":              {"/usr/bin/mount"},
	"opkg":               {"/usr/bin/opkg"},
	"parted":             {"/usr/sbin/parted", "/usr/bin/parted"},
	"partx":              {"/usr/bin/partx", "/sbin/partx"},
	"printf":             {"/usr/bin/printf", "/bin/printf"},
	"pvcreate":           {"/usr/sbin/pvcreate", "/usr/bin/pvcreate"},
	"qemu-img":           {"/usr/bin/qemu-img"},
	"qemu-system-x86_64": {"/usr/bin/qemu-system-x86_64"},
	"resize2fs":          {"/usr/sbin/resize2fs", "/sbin/resize2fs"},
	"rm":                 {"/bin/rm"},
	"rmdir":              {"/bin/rmdir", "/usr/bin/rmdir"},
	"rpm":                {"/usr/bin/rpm"},
	"run":                {"/usr/bin/run"},
	"sed":                {"/usr/bin/sed", "/bin/sed"},
	"sfdisk":             {"/usr/sbin/sfdisk", "/usr/bin/sfdisk"},
	"sgdisk":             {"/usr/sbin/sgdisk", "/sbin/sgdisk", "/usr/bin/sgdisk"},
	"sha256sum":          {"/usr/bin/sha256sum"},
	"sh":                 {"/bin/sh"},
	"sleep":              {"/usr/bin/sleep"},
	"snap":               {"/usr/bin/snap"},
	"sudo":               {"/usr/bin/sudo"},
	"swapon":             {"/usr/sbin/swapon", "/usr/bin/swapon"},
	"swapoff":            {"/usr/sbin/swapoff", "/usr/bin/swapoff"},
	"sync":               {"/usr/bin/sync"},
	"tail":               {"/usr/bin/tail"},
	"tar":                {"/usr/bin/tar"},
	"tdnf":               {"/usr/bin/tdnf"},
	"tee":                {"/usr/bin/tee"},
	"touch":              {"/usr/bin/touch"},
	"truncate":           {"/usr/bin/truncate"},
	"tune2fs":            {"/usr/sbin/tune2fs", "/usr/bin/tune2fs"},
	"ukify":              {"/usr/bin/ukify", "/usr/local/bin/ukify"},
	"umount":             {"/usr/bin/umount"},
	"uname":              {"/usr/bin/uname"},
	"udevadm":            {"/usr/bin/udevadm", "/bin/udevadm"},
	"update-binfmts":     {"/usr/sbin/update-binfmts", "/usr/bin/update-binfmts"},
	"uniq":               {"/usr/bin/uniq"},
	"veritysetup":        {"/usr/sbin/veritysetup", "/usr/bin/veritysetup"},
	"vgcreate":           {"/usr/sbin/vgcreate", "/usr/bin/vgcreate"},
	"wget":               {"/usr/bin/wget"},
	"wipefs":             {"/usr/sbin/wipefs", "/usr/bin/wipefs"},
	"xfs_growfs":         {"/usr/sbin/xfs_growfs", "/sbin/xfs_growfs"},
	"xorriso":            {"/usr/bin/xorriso"},
	"xz":                 {"/usr/bin/xz"},
	"yum":                {"/usr/bin/yum"},
	"zstd":               {"/usr/bin/zstd"},
	"dracut":             {"/usr/bin/dracut"},
	"useradd":            {"/usr/sbin/useradd", "/usr/bin/useradd"},
	"usermod":            {"/usr/sbin/usermod", "/usr/bin/usermod"},
	"groups":             {"/usr/bin/groups"},
	"passwd":             {"/usr/bin/passwd"},
	// openssl hashes account passwords (`openssl passwd -6`): in the chroot for
	// a template's plain-text password, and on the host for one supplied through
	// the Web UI, which must never reach disk unhashed.
	"openssl":          {"/usr/bin/openssl", "/bin/openssl"},
	"mv":               {"/bin/mv"},
	"grub-mkimage":     {"/usr/bin/grub-mkimage"},
	"grub-install":     {"/usr/sbin/grub-install", "/usr/bin/grub-install"},
	"sbsign":           {"/usr/bin/sbsign"},
	"systemctl":        {"/usr/bin/systemctl"},
	"test":             {"/bin/test"},
	"awk":              {"/usr/bin/awk"},
	"update-initramfs": {"/usr/sbin/update-initramfs", "/usr/bin/update-initramfs"},
	"update-grub":      {"/usr/sbin/update-grub", "/usr/bin/update-grub"},
	// Add more mappings as needed
}

type Executor interface {
	ExecCmd(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error)
	ExecCmdSilent(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error)
	ExecCmdWithStream(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error)
	ExecCmdWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error)
	ExecCmdSilentWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error)
}

type DefaultExecutor struct{}

var Default Executor = &DefaultExecutor{}

// GetOSEnvirons returns the system environment variables
func GetOSEnvirons() map[string]string {
	// Convert os.Environ() to a map
	environ := make(map[string]string)
	for _, env := range os.Environ() {
		parts := strings.SplitN(env, "=", 2)
		if len(parts) == 2 {
			environ[parts[0]] = parts[1]
		}
	}
	return environ
}

// GetOSProxyEnvirons retrieves the HTTP, HTTPS, and FTP proxy environment
// variables and the no_proxy exclusion list, so build commands honour the
// same proxy exceptions as the host (e.g. an internal package mirror).
func GetOSProxyEnvirons() map[string]string {
	osEnv := GetOSEnvirons()
	proxyEnv := make(map[string]string)

	// Match the variable names exactly (either case), so unrelated variables
	// such as HTTP_PROXY_PASSWORD are never forwarded into build commands.
	for key, value := range osEnv {
		switch strings.ToLower(key) {
		case "http_proxy", "https_proxy", "ftp_proxy", "no_proxy":
			proxyEnv[key] = value
		}
	}

	// Mirror each proxy setting into BOTH spellings. Tools disagree about which
	// they read, and the disagreement is silent: GNU wget consults only the
	// lowercase http_proxy/https_proxy/ftp_proxy and ignores the uppercase forms
	// entirely, while Go's http.ProxyFromEnvironment accepts either. An
	// environment that exports only HTTPS_PROXY therefore proxies ICT's own
	// downloads correctly and sends a `wget` inside a configurations: block
	// straight out to the internet, where a transparent middlebox terminates TLS
	// and wget exits 4 without retrying. Copying the value across closes that
	// gap for every consumer.
	for _, lower := range []string{"http_proxy", "https_proxy", "ftp_proxy", "no_proxy"} {
		upper := strings.ToUpper(lower)
		lowerVal, hasLower := proxyEnv[lower]
		upperVal, hasUpper := proxyEnv[upper]
		switch {
		case hasLower && !hasUpper:
			proxyEnv[upper] = lowerVal
		case hasUpper && !hasLower:
			proxyEnv[lower] = upperVal
		case !hasLower && !hasUpper:
			// Only a mixed-case spelling (Http_Proxy), which few tools read.
			if v, ok := caseVariant(proxyEnv, lower); ok {
				proxyEnv[lower], proxyEnv[upper] = v, v
			}
		}
	}

	return proxyEnv
}

// caseVariant returns the value of a spelling of name in another case, taking
// the first in sorted order so the result does not depend on map iteration.
func caseVariant(env map[string]string, name string) (string, bool) {
	var keys []string
	for k := range env {
		if strings.ToLower(k) == name {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "", false
	}
	sort.Strings(keys)
	return env[keys[0]], true
}

// proxyEnvAssignments renders proxy variables as "KEY='value' " prefixes for a
// shell command line. Values come from the host environment, so they are
// quoted: a no_proxy containing spaces or shell syntax stays data rather than
// becoming part of a root-run command. Keys are sorted for a stable command.
func proxyEnvAssignments(proxyEnv map[string]string) string {
	keys := make([]string, 0, len(proxyEnv))
	for key := range proxyEnv {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, key := range keys {
		b.WriteString(key + "=" + QuoteArg(proxyEnv[key]) + " ")
	}
	return b.String()
}

// IsBashAvailable checks if bash is available in the given chroot environment
func IsBashAvailable(chrootPath string) bool {
	if bashPathList, ok := commandMap["bash"]; ok {
		for _, bashPath := range bashPathList {
			if _, err := os.Stat(filepath.Join(chrootPath, bashPath)); err == nil {
				return true
			}
		}
		log.Debugf("bash not found in chroot path %s", chrootPath)
	} else {
		log.Debugf("bash path not found in commandMap")
	}
	return false
}

// IsCommandExist checks if a command exists in the system or in a chroot environment
func IsCommandExist(cmd string, chrootPath string) (bool, error) {
	var cmdStr string
	if chrootPath == HostPath {
		cmdStr = "command -v " + cmd
	} else {
		cmdStr = "bash -c 'command -v " + cmd + "'"
	}

	output, err := ExecCmdSilent(cmdStr, false, chrootPath, nil)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return false, nil
		}
		trimmed := strings.TrimSpace(output)
		if len(trimmed) == 0 {
			return false, nil
		}
		return false, fmt.Errorf("failed to execute command %s: output %s, err %w", cmdStr, trimmed, err)
	}

	return strings.TrimSpace(output) != "", nil
}

// QuoteArg returns s wrapped as a single shell argument that bash -c will pass
// through literally, neutralizing every shell metacharacter it may contain.
//
// Commands in this tool are assembled as strings and run via `bash -c`, so any
// interpolated value that is (even partially) attacker-influenced — e.g. an
// artifact filename derived from a package URL basename, or a workspace path —
// must be quoted here before being concatenated into a command. Single-quote
// wrapping is used deliberately (not strconv.Quote / double quotes): inside
// double quotes bash still expands $(...), backticks and $var, whereas nothing
// is special inside single quotes. An embedded single quote is emitted as the
// standard close-quote, escaped-quote, reopen-quote sequence (see the
// ReplaceAll below), so the result is safe for arbitrary input including
// quotes themselves.
func QuoteArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func extractSedPattern(command string) (string, error) {
	// This regex handles common sed patterns:
	// - sed -i 's/pattern/replacement/'
	// - sed -i 's/pattern/replacement/g'
	// - sed -i '/pattern/d'
	// - sed -i '/pattern/c\replacement'
	// - sed -i '1,10 d'
	// - sed -i '10 i\text to insert'
	// - sed -E -i 's|pattern|replacement|g' file
	// - sed -E -i "s|pattern|replacement|g" file

	// First try single quotes
	singleRe := regexp.MustCompile(`(?s)sed\s+(?:-[^\s'"]*\s*)*'(.*?)'`)
	matches := singleRe.FindStringSubmatch(command)

	if len(matches) >= 2 {
		return matches[1], nil
	}

	// Then try double quotes
	doubleRe := regexp.MustCompile(`(?s)sed\s+(?:-[^\s'"]*\s*)*"(.*?)"`)
	matches = doubleRe.FindStringSubmatch(command)
	if len(matches) >= 2 {
		return matches[1], nil
	}
	return "", fmt.Errorf("no quoted string found in sed command")
}

func extractEchoString(command string) (string, error) {
	// First try single quotes
	singleRe := regexp.MustCompile(`(?s)echo\s+(?:-e\s+)?'(.*?)'`)
	matches := singleRe.FindStringSubmatch(command)

	if len(matches) >= 2 {
		return matches[1], nil
	}

	// Then try double quotes
	doubleRe := regexp.MustCompile(`echo\s+(?:-e\s+)?"(.*?)"`)
	matches = doubleRe.FindStringSubmatch(command)
	if len(matches) >= 2 {
		return matches[1], nil
	}

	// Check with need manual parsing
	// This handles cases like: echo 'hello "world" good morning'
	return extractEchoStringManual(command)
}

// extractEchoStringManual uses manual parsing to ensure opening and closing quotes match
// This handles cases like: echo 'hello "world" good morning'
func extractEchoStringManual(command string) (string, error) {
	// Find the echo command and optional -e flag
	echoRe := regexp.MustCompile(`echo\s+(?:-e\s+)?`)
	loc := echoRe.FindStringIndex(command)
	if loc == nil {
		return "", fmt.Errorf("no echo command found")
	}

	// Get the rest of the string after 'echo' and optional '-e'
	rest := command[loc[1]:]
	rest = strings.TrimSpace(rest)

	if len(rest) == 0 {
		return "", fmt.Errorf("no quoted string found in echo command")
	}

	// Check if it starts with a quote
	if rest[0] != '\'' && rest[0] != '"' {
		return "", fmt.Errorf("echo string must start with a quote")
	}

	quoteChar := rest[0]

	// Find the matching closing quote (same type as opening)
	escaped := false
	for i := 1; i < len(rest); i++ {
		if escaped {
			escaped = false
			continue
		}
		if rest[i] == '\\' {
			escaped = true
			continue
		}
		if rest[i] == quoteChar {
			// Found the matching closing quote - return WITH quotes
			return rest[0 : i+1], nil
		}
	}

	return "", fmt.Errorf("no matching closing quote found")
}

// findSeparatorOutsideQuotes finds the index of a separator that is not within quotes
func findSeparatorOutsideQuotes(cmd string, sep string) int {
	inSingleQuote := false
	inDoubleQuote := false
	escaped := false

	for i := 0; i < len(cmd); i++ {
		if escaped {
			escaped = false
			continue
		}

		// Backslash escaping only applies outside single quotes: POSIX shells
		// give backslash no special meaning at all inside single quotes (the
		// only way out is a literal closing quote), so treating it as an
		// escape unconditionally desynchronizes the quote-state tracking for
		// whatever follows. This matters for QuoteArg's own output: its
		// close-quote/backslash/quote/quote/reopen-quote sequence relies on
		// the backslash at that point being outside any quote, and a
		// backslash the caller's own script places just before an embedded
		// quote (still inside the outer single-quoted region at that point)
		// must not be treated as an escape either.
		if cmd[i] == '\\' && !inSingleQuote {
			escaped = true
			continue
		}

		// Toggle quote states
		if cmd[i] == '\'' && !inDoubleQuote {
			inSingleQuote = !inSingleQuote
		} else if cmd[i] == '"' && !inSingleQuote {
			inDoubleQuote = !inDoubleQuote
		}

		// Check if we found the separator outside quotes
		if !inSingleQuote && !inDoubleQuote {
			if i+len(sep) <= len(cmd) && cmd[i:i+len(sep)] == sep {
				return i
			}
		}
	}

	return -1
}

func verifyCmdWithFullPath(cmd, chrootPath string) (string, error) {
	var ignoreStr string
	var err error
	// "\n" is a separator too: an unquoted newline terminates a shell statement
	// just like ";" does, so a payload like "allowed\nunallowlisted" must not
	// skip verification of the second line. A newline INSIDE a quoted argument
	// (e.g. a multi-line bash -c '<script>' payload) is unaffected here since
	// findSeparatorOutsideQuotes only matches occurrences outside quotes.
	separators := []string{"&&", ";", "|", "||", "\n"}

	// If the command is 'sed' or 'echo', we need to ignore the string content
	if strings.HasPrefix(cmd, "sed ") {
		ignoreStr, err = extractSedPattern(cmd)
		if err != nil {
			return "", fmt.Errorf("failed to extract sed pattern: %w", err)
		}
	} else if strings.HasPrefix(cmd, "echo ") {
		ignoreStr, err = extractEchoString(cmd)
		if err != nil {
			return "", fmt.Errorf("failed to extract echo string: %w", err)
		}
	}

	if ignoreStr != "" {
		// Remove the ignore string from the command
		cmd = strings.ReplaceAll(cmd, ignoreStr, "<ignored>")
	}

	sepIdx := -1
	sep := ""
	for _, s := range separators {
		if idx := findSeparatorOutsideQuotes(cmd, s); idx != -1 && (sepIdx == -1 || idx < sepIdx) {
			sepIdx = idx
			sep = s
		}
	}
	if sepIdx != -1 {
		left := strings.TrimSpace(cmd[:sepIdx])
		right := strings.TrimSpace(cmd[sepIdx+len(sep):])
		leftCmdStr, err := verifyCmdWithFullPath(left, chrootPath)
		if err != nil {
			return "", fmt.Errorf("failed to verify command: %w", err)
		}
		rightCmdStr, err := verifyCmdWithFullPath(right, chrootPath)
		if err != nil {
			return "", fmt.Errorf("failed to verify command: %w", err)
		}
		updatedCmdStr := leftCmdStr + " " + sep + " " + rightCmdStr
		if ignoreStr != "" && ignoreStr != "<ignored>" {
			updatedCmdStr = strings.ReplaceAll(updatedCmdStr, "<ignored>", ignoreStr)
		}
		return updatedCmdStr, nil
	}

	// Resolve only the leading command-name token to its full/allowlisted path,
	// leaving everything after it untouched: cmd's tail may be a quoted argument
	// (e.g. a bash -c '<script>' payload) whose internal whitespace — including
	// real newlines a multi-line script needs as statement separators for
	// if/then/fi, for/do/done, etc. — must survive byte-for-byte. Reassembling
	// via strings.Fields/strings.Join (as this used to) is blind to quoting and
	// collapses any such whitespace run to a single space, corrupting the script.
	trimmedCmd := strings.TrimLeft(cmd, " \t\n\r\v\f")
	idx := strings.IndexAny(trimmedCmd, " \t\n\r\v\f")
	var bin, rest string
	if idx == -1 {
		bin, rest = trimmedCmd, ""
	} else {
		bin, rest = trimmedCmd[:idx], trimmedCmd[idx:]
	}
	if bin == "" {
		return cmd, nil
	}

	var resolvedBin string
	fullPathList, ok := commandMap[bin]
	if ok {
		var foundPath bool = false
		for _, fullPath := range fullPathList {
			if fullPath == bin {
				// This handles shell built-in commands like 'cd' and 'command'
				resolvedBin = bin
				foundPath = true
				break
			}
			fullHostPath := filepath.Join(chrootPath, fullPath)
			if _, err := os.Stat(fullHostPath); err == nil {
				resolvedBin = fullPath
				foundPath = true
				break
			}
		}
		if !foundPath {
			return "", fmt.Errorf("command %s full path recorded in [%s] not exist in %s",
				bin, strings.Join(fullPathList, ", "), chrootPath)
		}
	} else {
		return "", fmt.Errorf("command %s not found in commandMap", bin)
	}

	updatedCmdStr := resolvedBin + rest
	if ignoreStr != "" && ignoreStr != "<ignored>" {
		updatedCmdStr = strings.ReplaceAll(updatedCmdStr, "<ignored>", ignoreStr)
	}
	return updatedCmdStr, nil
}

// geteuid is indirected through a package variable so tests can exercise the
// root and non-root branches of sudoPrefix without actually running as root.
// Production always uses os.Geteuid.
var geteuid = os.Geteuid

// sudoPrefix returns the "sudo " command prefix only when elevation is actually
// needed — i.e. when the process is not already root.
//
// ICT is documented to run as root (`sudo -E image-composer-tool build …`), and
// a program that starts builds runs it the same way, with `sudo -n`. In both
// cases the ICT process itself is already euid 0, so an inner `sudo` prepended
// to each spawned command is a redundant root→root elevation that only forks an
// extra sudo process per command (and, for a program whose sudoers rule admits
// only that build command, would otherwise need a sudoers entry of its own).
// When euid == 0 we omit it and the command runs directly as the already-root
// process.
//
// When euid != 0 the prefix is kept so a non-root invocation still elevates each
// command through sudo (the per-command sudo model). Note kill/kill semantics
// for signal delivery still assume the documented already-root model — see the
// privilege note on applyExecAttrs.
func sudoPrefix() string {
	if geteuid() == 0 {
		return ""
	}
	return "sudo "
}

// GetFullCmdStr prepares a command string with necessary prefixes
func GetFullCmdStr(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	var fullCmdStr string
	envValStr := ""
	for _, env := range envVal {
		envValStr += env + " "
	}

	fullPathCmdStr, err := verifyCmdWithFullPath(cmdStr, chrootPath)
	if err != nil {
		return fullPathCmdStr, fmt.Errorf("failed to verify command with full path: %w", err)
	}

	if chrootPath != HostPath {
		if _, err := os.Stat(chrootPath); os.IsNotExist(err) {
			return fullPathCmdStr, fmt.Errorf("chroot path %s does not exist", chrootPath)
		}

		proxyEnv := GetOSProxyEnvirons()
		ReportProxyEnvOnce(proxyEnv)
		envValStr += proxyEnvAssignments(proxyEnv)

		// chroot always requires elevation; sudoPrefix drops the redundant inner
		// sudo when the process is already root (see sudoPrefix docstring).
		fullCmdStr = sudoPrefix() + envValStr + "chroot " + chrootPath + " " + fullPathCmdStr
		chrootDir := filepath.Base(chrootPath)
		// log.Debugf("Chroot " + chrootDir + " Exec: [" + fullPathCmdStr + "]")
		// Avoid logging full command string to prevent leaking sensitive data.
		log.Debugf("Chroot %s Exec: [command executed]", chrootDir)

	} else {
		if sudo {
			proxyEnv := GetOSProxyEnvirons()
			ReportProxyEnvOnce(proxyEnv)
			envValStr += proxyEnvAssignments(proxyEnv)

			// sudoPrefix drops the redundant inner sudo when already root
			// (see sudoPrefix docstring); otherwise elevates per command.
			fullCmdStr = sudoPrefix() + envValStr + fullPathCmdStr
			// log.Debugf("Exec: [sudo " + fullPathCmdStr + "]")
			// Avoid logging full command string to prevent leaking sensitive data.
			log.Debugf("Exec with sudo: [command executed]")
		} else {
			fullCmdStr = fullPathCmdStr
			// log.Debugf("Exec: [" + fullPathCmdStr + "]")
			// Avoid logging full command string to prevent leaking sensitive data.
			log.Debugf("Exec without sudo: [command executed]")
		}
	}

	return fullCmdStr, nil
}

// ExecCmd executes a command and returns its output
func (d *DefaultExecutor) ExecCmd(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	fullCmdStr, err := GetFullCmdStr(cmdStr, sudo, chrootPath, envVal)
	if err != nil {
		return "", fmt.Errorf("failed to get full command string: %w", err)
	}

	return d.execCmdWithRetry(cmdStr, fullCmdStr)
}

// ExecCmdSilent executes a command without logging its output
func (d *DefaultExecutor) ExecCmdSilent(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	fullCmdStr, err := GetFullCmdStr(cmdStr, sudo, chrootPath, envVal)
	if err != nil {
		return "", fmt.Errorf("failed to get full command string: %w", err)
	}

	cmd := exec.CommandContext(ctxOrBackground(), "bash", "-c", fullCmdStr)
	applyExecAttrs(cmd)
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// ExecCmdWithStream executes a command and streams its output
func (d *DefaultExecutor) ExecCmdWithStream(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	fullCmdStr, err := GetFullCmdStr(cmdStr, sudo, chrootPath, envVal)
	if err != nil {
		return "", fmt.Errorf("failed to get full command string: %w", err)
	}

	return d.execCmdWithStreamRetry(cmdStr, fullCmdStr)
}

func shouldRetryAptLock(cmdStr, output string, err error) bool {
	if err == nil || aptLockRetryAttempts <= 1 {
		return false
	}

	fields := strings.Fields(cmdStr)
	if len(fields) == 0 {
		return false
	}

	cmdName := fields[0]
	if cmdName != "apt" && cmdName != "apt-get" {
		return false
	}

	lowerOutput := strings.ToLower(output)
	for _, marker := range aptLockErrorMarkers {
		if strings.Contains(lowerOutput, marker) {
			return true
		}
	}

	return false
}

func logAptRetry(attempt int, output string) {
	trimmedOutput := strings.TrimSpace(output)
	if trimmedOutput == "" {
		log.Warnf("APT command hit a lock on attempt %d/%d; retrying in %s", attempt, aptLockRetryAttempts, aptLockRetryDelay)
		return
	}
	log.Warnf("APT command hit a lock on attempt %d/%d; retrying in %s: %s",
		attempt, aptLockRetryAttempts, aptLockRetryDelay, trimmedOutput)
}

func (d *DefaultExecutor) execCmdWithRetry(cmdStr, fullCmdStr string) (string, error) {
	ctx := ctxOrBackground()
	for attempt := 1; attempt <= aptLockRetryAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("execution cancelled before attempt %d: %w", attempt, err)
		}
		outputStr, err := d.execCmdOnce(fullCmdStr)
		if err == nil {
			return outputStr, nil
		}
		if !shouldRetryAptLock(cmdStr, outputStr, err) || attempt == aptLockRetryAttempts {
			return outputStr, err
		}
		logAptRetry(attempt, outputStr)
		if sleepErr := sleepCtx(ctx, aptLockRetryDelay); sleepErr != nil {
			return outputStr, fmt.Errorf("execution cancelled during retry backoff: %w", sleepErr)
		}
	}

	return "", fmt.Errorf("failed to execute command after retries")
}

func (d *DefaultExecutor) execCmdOnce(fullCmdStr string) (string, error) {
	cmd := exec.CommandContext(ctxOrBackground(), "bash", "-c", fullCmdStr)
	applyExecAttrs(cmd)
	output, err := cmd.CombinedOutput()
	outputStr := string(output)

	if err != nil {
		if outputStr != "" {
			trimmedOutput := strings.TrimSpace(outputStr)
			return outputStr, fmt.Errorf("failed to execute command with output %q: %w", trimmedOutput, err)
		}
		return outputStr, fmt.Errorf("failed to execute command: %w", err)
	}

	if outputStr != "" {
		log.Debugf("Command executed successfully with non-empty output")
	}
	return outputStr, nil
}

func (d *DefaultExecutor) execCmdWithStreamRetry(cmdStr, fullCmdStr string) (string, error) {
	ctx := ctxOrBackground()
	for attempt := 1; attempt <= aptLockRetryAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("execution cancelled before attempt %d: %w", attempt, err)
		}
		outputStr, err := d.execCmdWithStreamOnce(fullCmdStr)
		if err == nil {
			return outputStr, nil
		}
		if !shouldRetryAptLock(cmdStr, outputStr, err) || attempt == aptLockRetryAttempts {
			return outputStr, err
		}
		logAptRetry(attempt, outputStr)
		if sleepErr := sleepCtx(ctx, aptLockRetryDelay); sleepErr != nil {
			return outputStr, fmt.Errorf("execution cancelled during retry backoff: %w", sleepErr)
		}
	}

	return "", fmt.Errorf("failed to execute streamed command after retries")
}

func (d *DefaultExecutor) execCmdWithStreamOnce(fullCmdStr string) (string, error) {
	cmd := exec.CommandContext(ctxOrBackground(), "bash", "-c", fullCmdStr)
	applyExecAttrs(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("failed to get stdout pipe for command %s: %w", fullCmdStr, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", fmt.Errorf("failed to get stderr pipe for command %s: %w", fullCmdStr, err)
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("failed to start command %s: %w", fullCmdStr, err)
	}

	outputChan := make(chan string, 128)
	var outputStr strings.Builder
	var collectWG sync.WaitGroup
	collectWG.Add(1)
	go func() {
		defer collectWG.Done()
		for output := range outputChan {
			outputStr.WriteString(output)
			outputStr.WriteString("\n")
		}
	}()

	var streamWG sync.WaitGroup
	streamWG.Add(2)

	go func() {
		defer streamWG.Done()
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			str := scanner.Text()
			if str != "" {
				outputChan <- str
				log.Debugf(str)
			}
		}
	}()

	go func() {
		defer streamWG.Done()
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			str := scanner.Text()
			if str != "" {
				outputChan <- str
				log.Debugf(str)
			}
		}
	}()

	streamWG.Wait()
	close(outputChan)
	collectWG.Wait()

	if err := cmd.Wait(); err != nil {
		return outputStr.String(), fmt.Errorf("failed to wait for command %s: %w", fullCmdStr, err)
	}

	return outputStr.String(), nil
}

// ExecCmdWithInput executes a command with input string
func (d *DefaultExecutor) ExecCmdWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	fullCmdStr, err := GetFullCmdStr(cmdStr, sudo, chrootPath, envVal)
	if err != nil {
		return "", fmt.Errorf("failed to get full command string: %w", err)
	}

	cmd := exec.CommandContext(ctxOrBackground(), "bash", "-c", fullCmdStr)
	applyExecAttrs(cmd)
	cmd.Stdin = strings.NewReader(inputStr)

	output, err := cmd.CombinedOutput()
	outputStr := string(output)

	if err != nil {
		if outputStr != "" {
			log.Infof(outputStr)
		}
		// return outputStr, fmt.Errorf("failed to exec %s with input %s: %w", fullCmdStr, inputStr, err)
		return outputStr, fmt.Errorf("failed to exec command: %w", err)
	} else {
		if outputStr != "" {
			log.Debugf(outputStr)
		}
		return outputStr, nil
	}
}

// ExecCmdSilentWithInput runs a command fed via stdin without logging its
// output under any outcome.
//
// ExecCmdWithInput logs its output on both success (debug) and failure
// (info), which is unsafe for a command whose output can itself be sensitive
// (a password hash on success, or input echoed back in an error message on
// failure, as openssl can do). Callers handling such commands must use this
// instead and decide for themselves what, if anything, is safe to log.
func (d *DefaultExecutor) ExecCmdSilentWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	fullCmdStr, err := GetFullCmdStr(cmdStr, sudo, chrootPath, envVal)
	if err != nil {
		return "", fmt.Errorf("failed to get full command string: %w", err)
	}

	cmd := exec.CommandContext(ctxOrBackground(), "bash", "-c", fullCmdStr)
	applyExecAttrs(cmd)
	cmd.Stdin = strings.NewReader(inputStr)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("failed to exec command: %w", err)
	}
	return string(output), nil
}

// Convenience functions for backward compatibility
func ExecCmd(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return Default.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

func ExecCmdSilent(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return Default.ExecCmdSilent(cmdStr, sudo, chrootPath, envVal)
}

func ExecCmdWithStream(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return Default.ExecCmdWithStream(cmdStr, sudo, chrootPath, envVal)
}

func ExecCmdWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return Default.ExecCmdWithInput(inputStr, cmdStr, sudo, chrootPath, envVal)
}

func ExecCmdSilentWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return Default.ExecCmdSilentWithInput(inputStr, cmdStr, sudo, chrootPath, envVal)
}
