// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Command ict-server is the web UI's backend: the HTTP API behind the web UI,
// which it also serves.
//
// WHY THIS IS ITS OWN BINARY. The API used to be `serve`, a subcommand of the
// image-composer-tool CLI, so the service had to build the whole CLI to get it.
// That meant a network-facing service shipped the build engine too — `build`,
// `inspect`, `compare`, `cache`, the AI commands, and with them internal/image,
// internal/chroot and internal/provider. None of it is reachable over HTTP, and
// the build engine needs chroot/mount/losetup, so it was privileged code sitting
// in a process that only ever needed to answer requests.
//
// Splitting it out drops all of that. Apart from the logger, this binary imports
// only internal/api and its packages: the HTTP surface, farm dispatch, sign-in
// and the build-history store.
//
// Every build runs on a Jenkins farm, the same path everywhere: a farm's own
// Jenkins, or on one machine the local stack in docker-compose.yml
// (docs/user-guide/get-started/web-ui-quick-start.md).
//
// The flags it shares with the removed `serve` (--host, --port, --templates-dir,
// --manifest, --package-repos, --edge-pack, --work-dir) mean the same, so
// `image-composer-tool serve --port 8083` becomes `ict-server --port 8083`. The
// farm, sign-in and database settings are new.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/open-edge-platform/image-composer-tool/internal/api"
	"github.com/open-edge-platform/image-composer-tool/internal/api/auth"
	"github.com/open-edge-platform/image-composer-tool/internal/api/farm"
	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
	"github.com/open-edge-platform/image-composer-tool/internal/api/store"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/spf13/cobra"
)

var (
	serveWorkDir              string
	serveJenkinsMaxConcurrent int
	serveHost                 string
	servePort                 string
	serveTemplates            string
	serveManifest             string
	servePackageRepos         string
	serveEdgePack             string

	// Jenkins dispatch. Builds go to a randomly-picked idle worker in the
	// configured folder. JENKINS_URL/USER/TOKEN (or the --jenkins-* flags) are
	// required: the server does not start without them.
	serveJenkinsURL     string
	serveJenkinsUser    string
	serveJenkinsToken   string
	serveJenkinsWorkers string
	// serveEnvironment names this deployment when several share the farm, so a
	// restarted backend only recovers builds it dispatched itself.
	serveEnvironment string

	// Sign-in: the browser acquires an Entra ID token through MSAL and sends it
	// as a bearer token, which the server validates against the tenant's JWKS.
	serveSSO      bool
	serveJWKSURL  string
	serveIssuer   string
	serveAudience string
	serveDevUser  string

	// Build history lives in PostgreSQL so every replica, and every restart, sees
	// the same rows. The URL is a libpq connection string; whatever it omits is
	// read from the PG* variables psql itself honours, so PGPASSWORD can stay out
	// of the URL and out of `ps`.
	serveDatabaseURL string
	serveDBSchema    string
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newRootCommand().ExecuteContext(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

// newRootCommand builds the CLI. Unlike the monorepo's cobra tree this has no
// subcommands — running the binary runs the server — so operators do not have to
// remember a verb, and there is no surface for a `build` to be invoked by
// accident inside a service container.
func newRootCommand() *cobra.Command {
	rootCmd := &cobra.Command{
		Use:   "ict-server [flags]",
		Short: "Run the ICT web UI backend API server",
		Long: `Start the HTTP API that backs the ICT web UI.

Serves the configuration manifest, resolves pre-authored templates, and
dispatches image builds with streaming build logs.

Every build runs on a Jenkins worker farm, which JENKINS_URL, JENKINS_USER and
JENKINS_TOKEN name; the server does not start without them. To build on one
machine, run the local stack: docs/user-guide/get-started/web-ui-quick-start.md.`,
		RunE:          executeServe,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	rootCmd.Flags().StringVar(&serveHost, "host", "127.0.0.1",
		"Address to bind. Defaults to localhost only; set 0.0.0.0 to expose on all "+
			"interfaces (the container image does this deliberately — see Dockerfile.backend).")
	rootCmd.Flags().StringVarP(&servePort, "port", "p", "8080", "Port to listen on")
	rootCmd.Flags().StringVar(&serveTemplates, "templates-dir", "image-templates", "Directory of pre-authored templates")
	rootCmd.Flags().StringVar(&serveManifest, "manifest", "",
		"Path to a manifest YAML to read from disk (live-editable, no rebuild). "+
			"When empty, the manifest embedded at build time is used.")
	rootCmd.Flags().StringVar(&servePackageRepos, "package-repos", "",
		"Path to a package-repository catalog YAML to read from disk (live-editable, "+
			"no rebuild). Backs the Advanced tab's repository picker. When empty, the "+
			"catalog embedded at build time is used.")
	rootCmd.Flags().StringVar(&serveEdgePack, "edge-pack", "",
		"Path to an Edge Pack catalog YAML to read from disk (live-editable, no "+
			"rebuild). Backs the Advanced tab's Edge Pack tab, which groups a subset "+
			"of the repository packages by capability domain. When empty, the catalog "+
			"embedded at build time is used.")

	// Jenkins dispatch flags. Each defaults to the matching env var so operators
	// can plug credentials in via `JENKINS_TOKEN=... ict-server` without exposing
	// them on the command line (visible in ps output).
	rootCmd.Flags().StringVar(&serveJenkinsURL, "jenkins-url", os.Getenv("JENKINS_URL"),
		"Jenkins controller URL (env: JENKINS_URL)")
	rootCmd.Flags().StringVar(&serveJenkinsUser, "jenkins-user", os.Getenv("JENKINS_USER"),
		"Jenkins user for API token auth (env: JENKINS_USER)")
	rootCmd.Flags().StringVar(&serveJenkinsToken, "jenkins-token", os.Getenv("JENKINS_TOKEN"),
		"Jenkins API token (env: JENKINS_TOKEN). Prefer the env var; the flag is visible in ps.")
	rootCmd.Flags().StringVar(&serveJenkinsWorkers, "jenkins-workers-path", envOrDefault("JENKINS_WORKERS_PATH", "ict-farm/workers"),
		"Folder path under which the worker-* jobs live (env: JENKINS_WORKERS_PATH)")
	rootCmd.Flags().StringVar(&serveEnvironment, "environment", os.Getenv("ICT_ENVIRONMENT"),
		"Name of this deployment, e.g. dev-staging or production (env: ICT_ENVIRONMENT). "+
			"Stamped on every farm build so deployments sharing the worker pool never "+
			"recover each other's builds. Lowercase letters, digits and hyphens.")

	rootCmd.Flags().StringVar(&serveWorkDir, "work-dir", envOr("ICT_WORK_DIR", "webui-workspace"),
		"Base directory for per-build work and output directories (env: ICT_WORK_DIR).")
	rootCmd.Flags().IntVar(&serveJenkinsMaxConcurrent, "jenkins-max-concurrent",
		envInt("JENKINS_MAX_CONCURRENT", 4),
		"How many farm builds may be in flight at once (env: JENKINS_MAX_CONCURRENT). "+
			"Each occupies its own worker, so this is bounded by the farm, not this host.")

	addAuthAndHistoryFlags(rootCmd)

	return rootCmd
}

func addAuthAndHistoryFlags(rootCmd *cobra.Command) {
	rootCmd.Flags().BoolVar(&serveSSO, "sso", envBool("SSO_AUTH", false),
		"Require an Entra ID token on every request (env: SSO_AUTH). Off attributes "+
			"every request to --dev-user, which makes one person's history everyone's.")
	rootCmd.Flags().StringVar(&serveJWKSURL, "jwks-url", os.Getenv("JWKS_URL"),
		"URL serving the tenant's token-signing keys (env: JWKS_URL). Required with --sso.")
	rootCmd.Flags().StringVar(&serveIssuer, "issuer", os.Getenv("ISS"),
		"Expected `iss` claim (env: ISS). Required with --sso.")
	rootCmd.Flags().StringVar(&serveAudience, "audience", os.Getenv("CLIENT_ID"),
		"App registration's client ID, matched against `aud` (env: CLIENT_ID). "+
			"Leaving it empty accepts any token this issuer mints, including ones "+
			"issued to other applications in the tenant.")
	rootCmd.Flags().StringVar(&serveDevUser, "dev-user", envOrDefault("DEFAULT_USER", "local-dev"),
		"Identity every request is attributed to while --sso is off (env: DEFAULT_USER).")
	rootCmd.Flags().StringVar(&serveDatabaseURL, "database-url", os.Getenv("DATABASE_URL"),
		"PostgreSQL connection string for build history (env: DATABASE_URL), e.g. "+
			"postgresql://user:pass@host:5432/ict?sslmode=require. Fields it omits "+
			"come from PGHOST/PGPORT/PGUSER/PGPASSWORD/PGDATABASE/PGSSLMODE, exactly as "+
			"for psql. Prefer the env vars for the password; the flag is visible in ps.")
	rootCmd.Flags().StringVar(&serveDBSchema, "database-schema", envOrDefault("ICT_DB_SCHEMA", "ict"),
		"PostgreSQL schema holding the history tables (env: ICT_DB_SCHEMA). Created "+
			"on first start if absent; the database itself must already exist.")
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v, err := strconv.ParseBool(os.Getenv(key))
	if err != nil {
		return def
	}
	return v
}

func envInt(key string, def int) int {
	v, err := strconv.Atoi(os.Getenv(key))
	if err != nil {
		return def
	}
	return v
}

func executeServe(cmd *cobra.Command, args []string) error {
	farmCfg := farm.Config{
		JenkinsURL:         serveJenkinsURL,
		JenkinsUser:        serveJenkinsUser,
		JenkinsToken:       serveJenkinsToken,
		JenkinsWorkersPath: serveJenkinsWorkers,
		Environment:        serveEnvironment,
	}
	if !farmCfg.Enabled() {
		return fmt.Errorf("no build farm configured: set JENKINS_URL, JENKINS_USER and " +
			"JENKINS_TOKEN. To run one on this machine, see docs/user-guide/get-started/web-ui-quick-start.md")
	}
	if serveEnvironment != "" && !farm.ValidEnvironment(serveEnvironment) {
		return fmt.Errorf("invalid --environment %q: use lowercase letters, digits and hyphens", serveEnvironment)
	}
	if serveEnvironment == "" {
		logger.Logger().Warn(
			"ICT_ENVIRONMENT is not set: if other deployments share this worker pool, " +
				"a restart here can recover their builds as if they were this deployment's.")
	}
	var executor service.Executor = farm.New(farmCfg)
	// Each build occupies its own worker, so the farm, not this machine, bounds
	// how many run at once.
	maxConcurrent := serveJenkinsMaxConcurrent
	logger.Logger().Infof("Jenkins dispatch enabled; workers under %s, environment %q",
		serveJenkinsWorkers, serveEnvironment)

	authn, err := auth.New(context.Background(), auth.Config{
		Enabled:  serveSSO,
		JWKSURL:  serveJWKSURL,
		Issuer:   serveIssuer,
		Audience: serveAudience,
		DevUser:  serveDevUser,
	})
	if err != nil {
		return err
	}

	// History is per-user and has to be shared by every replica, so it lives in
	// PostgreSQL rather than beside the build directories. Refusing to start
	// without one is deliberate: a backend that silently ran without persistence
	// would look healthy right up until the first restart emptied everyone's
	// history panel.
	if serveDatabaseURL == "" && os.Getenv("PGHOST") == "" {
		return fmt.Errorf("no build-history database configured: set DATABASE_URL " +
			"(postgresql://user:pass@host:5432/db?sslmode=require) or the PGHOST/PGUSER/" +
			"PGPASSWORD/PGDATABASE variables; see .env.example section 3")
	}
	history, err := store.Open(context.Background(), store.Config{
		URL:    serveDatabaseURL,
		Schema: serveDBSchema,
	})
	if err != nil {
		return fmt.Errorf("%w (if this host cannot reach the database directly, "+
			"tunnel it or point DATABASE_URL at a local PostgreSQL; see .env.example section 3)", err)
	}
	defer history.Close()
	logger.Logger().Infof("build history: %s", history)

	srv, err := api.New(api.Config{
		// net.JoinHostPort brackets IPv6 hosts correctly (e.g. [::1]:8080).
		Addr:             net.JoinHostPort(serveHost, servePort),
		TemplatesDir:     serveTemplates,
		ManifestPath:     serveManifest,
		PackageReposPath: servePackageRepos,
		EdgePackPath:     serveEdgePack,
		WorkDir:          serveWorkDir,
		Executor:         executor,
		MaxConcurrent:    maxConcurrent,
		Auth:             authn,
		Store:            history,
	})
	if err != nil {
		return err
	}
	return srv.Start(cmd.Context())
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
