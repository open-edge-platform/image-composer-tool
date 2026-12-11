// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/ai/provider"
	"github.com/open-edge-platform/image-composer-tool/internal/api"
	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
	globalconfig "github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/spf13/cobra"
)

var (
	serveHost         string
	servePort         string
	serveTemplates    string
	serveBinary       string
	serveWorkDir      string
	serveSudo         bool
	serveManifest     string
	servePackageRepos string
	serveEdgePack     string
	servePrintSudoers bool
	serveAuthoring    bool
	serveAI           bool
)

// authoringEnv turns on --enable-authoring when set to true, for container
// deployments that configure the server through the environment.
const authoringEnv = "ICT_WEBUI_AUTHORING"

// aiEnv turns on --enable-ai the same way.
const aiEnv = "ICT_WEBUI_AI"

// aiTokenPages maps an AI service's host to the page where a user gets a new
// token, which the UI points to when the service rejects the server's one.
var aiTokenPages = map[string]string{
	"gnai.intel.com": "https://gnai.intel.com/auth/oauth2/sso",
}

// createServeCommand creates the `serve` subcommand that runs the web UI API.
func createServeCommand() *cobra.Command {
	serveCmd := &cobra.Command{
		Use:   "serve [flags]",
		Short: "Run the web UI backend API server",
		Long: `Start the HTTP API that backs the ICT web UI.

Serves the configuration manifest, resolves pre-authored templates, and triggers
image builds via the image-composer-tool binary with streaming build logs.`,
		RunE: executeServe,
	}

	serveCmd.Flags().StringVar(&serveHost, "host", "127.0.0.1",
		"Address to bind. Defaults to localhost only; set 0.0.0.0 to expose on all "+
			"interfaces (not recommended — this API can trigger privileged builds).")
	serveCmd.Flags().StringVarP(&servePort, "port", "p", "8080", "Port to listen on")
	serveCmd.Flags().StringVar(&serveTemplates, "templates-dir", "image-templates", "Directory of pre-authored templates")
	serveCmd.Flags().StringVar(&serveBinary, "ict-binary", "",
		"Path to the image-composer-tool binary used for builds. "+
			"If empty, auto-detects ./build/image-composer-tool, then ./image-composer-tool, then $PATH.")
	serveCmd.Flags().StringVar(&serveWorkDir, "work-dir", "webui-workspace", "Base directory for per-build work/output directories")
	serveCmd.Flags().BoolVar(&serveSudo, "sudo", false,
		"Run builds under `sudo -n` (ICT requires root for chroot/mount). "+
			"Grant scoped, passwordless sudoers rules for the ICT binary only — do not "+
			"give the service blanket sudo. Three rules are needed (build, cancel, read):\n"+
			"  <svc-user> ALL=(root) NOPASSWD: /path/to/image-composer-tool build *\n"+
			"  <svc-user> ALL=(root) NOPASSWD: /usr/bin/kill -TERM -[0-9]*\n"+
			"  <svc-user> ALL=(root) NOPASSWD: /usr/bin/cat /path/to/workspace/builds/*\n"+
			"The kill rule lets the (non-root) server cancel a build by signalling the "+
			"root-owned build process group; the cat rule lets it stream root-owned "+
			"build artifacts back to the browser. Without them, cancellation and "+
			"downloads fail across the sudo boundary. Don't hand-write these: run\n"+
			"  image-composer-tool serve --print-sudoers [--ict-binary P] [--work-dir D]\n"+
			"to generate the exact rules for this host, or scripts/install-sudoers.sh to "+
			"generate + visudo-validate + install them in one step. The generator resolves "+
			"kill/cat against sudo's own secure_path — the same path sudo uses at runtime — "+
			"and the server logs the resolved kill path at startup, so a locally-installed "+
			"/usr/local/bin/kill shadowing the distro one can't silently make a hand-written "+
			"rule fail as 'sudo: a password is required'. SECURITY: the pgid "+
			"isn't known ahead of time, so the kill rule grants the service user root "+
			"SIGTERM (only TERM) to ANY process group. Accept this deliberately, or run "+
			"the server as root on an isolated build host (no rules needed). "+
			"See web/README.md.")
	serveCmd.Flags().StringVar(&serveManifest, "manifest", "",
		"Path to a manifest YAML to read from disk (live-editable, no rebuild). "+
			"When empty, the manifest embedded at build time is used.")
	serveCmd.Flags().StringVar(&servePackageRepos, "package-repos", "",
		"Path to a package-repository catalog YAML to read from disk (live-editable, "+
			"no rebuild). Backs the Advanced tab's repository picker. When empty, the "+
			"catalog embedded at build time is used.")
	serveCmd.Flags().StringVar(&serveEdgePack, "edge-pack", "",
		"Path to an Edge Pack catalog YAML to read from disk (live-editable, no "+
			"rebuild). Backs the Advanced tab's Edge Pack tab, which groups a subset "+
			"of the repository packages by capability domain. When empty, the catalog "+
			"embedded at build time is used.")
	authoringDefault, _ := strconv.ParseBool(os.Getenv(authoringEnv))
	serveCmd.Flags().BoolVar(&serveAuthoring, "enable-authoring", authoringDefault,
		"Offer the Advanced tab's Author mode, which edits a whole template and "+
			"saves it to the user's machine. Off by default; "+authoringEnv+"=true "+
			"turns it on too.")
	aiDefault, _ := strconv.ParseBool(os.Getenv(aiEnv))
	serveCmd.Flags().BoolVar(&serveAI, "enable-ai", aiDefault,
		"Offer Ask AI in Author mode, which asks an OpenAI-compatible service "+
			"(such as GNAI) for template edits. Needs --enable-authoring, and "+
			"OPENAI_API_KEY or OPENAI_API_KEY_FILE. The service and model are "+
			"ai.openai.base_url and ai.openai.chat_model in the configuration "+
			"file, or OPENAI_BASE_URL and OPENAI_MODEL. Off by default; "+aiEnv+"=true turns it on too.")
	serveCmd.Flags().BoolVar(&servePrintSudoers, "print-sudoers", false,
		"Print the scoped sudoers drop-in required for `--sudo` cancellation and "+
			"artifact reads, then exit. The rules are generated for the current user, "+
			"the resolved --ict-binary, and --work-dir. Install with:\n"+
			"  image-composer-tool serve --print-sudoers | sudo tee /etc/sudoers.d/"+service.SudoersDropInName+"\n"+
			"or run scripts/install-sudoers.sh, which validates with visudo first.")

	return serveCmd
}

func executeServe(cmd *cobra.Command, args []string) error {
	// --print-sudoers is a setup helper: emit the scoped drop-in for this host and
	// exit without starting the server. Printed to stdout so it can be piped to
	// `sudo tee /etc/sudoers.d/...`; diagnostics (if any) go to stderr via the
	// returned error.
	if servePrintSudoers {
		spec, err := service.ResolveSudoersSpec(serveBinary, serveWorkDir)
		if err != nil {
			return fmt.Errorf("generating sudoers rules: %w", err)
		}
		fmt.Print(spec.Render())
		return nil
	}

	// Builds run as separate processes (under sudo with --sudo), so pass them
	// the configuration file this server loaded, as an absolute path.
	configPath := actualConfigFile
	if configPath != "" {
		abs, err := filepath.Abs(configPath)
		if err != nil {
			return fmt.Errorf("resolving configuration file %s: %w", configPath, err)
		}
		configPath = abs
	}

	var aiEditor service.TemplateEditor
	var aiTokenURL string
	if serveAI {
		var err error
		if aiEditor, aiTokenURL, err = newAIEditor(); err != nil {
			return err
		}
	}

	srv, err := api.New(api.Config{
		// net.JoinHostPort brackets IPv6 hosts correctly (e.g. [::1]:8080).
		Addr:         net.JoinHostPort(serveHost, servePort),
		TemplatesDir: serveTemplates,
		ICTBinary:    serveBinary,
		WorkDir:      serveWorkDir,
		Sudo:         serveSudo,
		ManifestPath: serveManifest,
		ConfigPath:   configPath,

		PackageReposPath: servePackageRepos,
		EdgePackPath:     serveEdgePack,
		Authoring:        serveAuthoring,
		AI:               aiEditor,
		AITokenURL:       aiTokenURL,
	})
	if err != nil {
		return err
	}
	return srv.Start(cmd.Context())
}

// newAIEditor connects Ask AI to the OpenAI-compatible service the ai section
// of the configuration file names, and finds where users get a new token.
func newAIEditor() (service.TemplateEditor, string, error) {
	if !serveAuthoring {
		return nil, "", fmt.Errorf("--enable-ai needs --enable-authoring: Ask AI edits templates in Author mode")
	}
	cfg, err := aiConfigFromGlobal(globalconfig.Global().AI)
	if err != nil {
		return nil, "", err
	}
	// Ask AI speaks the OpenAI-compatible API whatever ai.provider says, so
	// a container can be pointed at a service with OPENAI_BASE_URL and
	// OPENAI_MODEL alone, and takes ai.openai.timeout. Ollama serves the same
	// API under /v1.
	cfg = mergeAIConfig(cfg, globalconfig.Global().AI)
	p, err := provider.NewOpenAIProvider(cfg.OpenAI.BaseURL, cfg.OpenAI.EmbeddingModel, cfg.OpenAI.Model,
		time.Duration(cfg.OpenAI.Timeout)*time.Second)
	if err != nil {
		return nil, "", fmt.Errorf("--enable-ai: %w", err)
	}
	tokenURL := ""
	if u, err := url.Parse(p.BaseURL()); err == nil {
		tokenURL = aiTokenPages[u.Hostname()]
	}
	return p, tokenURL, nil
}
