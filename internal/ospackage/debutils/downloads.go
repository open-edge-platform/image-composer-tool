package debutils

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

// verifiedDownloadFn is the download seam, so the preparation is unit-testable
// without a network.
var verifiedDownloadFn = network.DownloadVerifiedContext

// PrepareLocalDownloads fetches the pinned developmental package files into the
// local repository at repoPath: a .deb is copied in, an archive has its .deb files
// extracted. Each file must match its sha256, or the build fails. A bearer token
// is read from the environment variable the download names; the build fails when
// that variable is unset rather than sending an unauthenticated request that a
// private server answers with a misleading 404. Every download is fetched into its
// own scratch directory, so two URLs that end in the same file name do not collide;
// when two of them then hold a .deb of the same name, the later one replaces the
// earlier in the repository. A Ctrl-C stops the transfer in progress.
func PrepareLocalDownloads(repoPath string, downloads []config.PackageDownload) error {
	if len(downloads) == 0 {
		return nil
	}
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		return fmt.Errorf("create repository path %s: %w", repoPath, err)
	}
	// Archives can be large: they go where the build keeps its other temporary
	// files, not in the system's /tmp.
	tempDir := config.TempDir()
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", tempDir, err)
	}
	tmpDir, err := os.MkdirTemp(tempDir, "ict-downloads-*")
	if err != nil {
		return fmt.Errorf("create a temporary directory for downloads: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	ctx := runctx.Context()
	for i, d := range downloads {
		name, err := network.FilenameFromURL(d.URL)
		if err != nil {
			// err can quote the whole URL, query included, so it is not wrapped.
			return fmt.Errorf("download %s: the URL has no usable https file name", network.RedactURL(d.URL))
		}
		spec, err := network.NewVerifiedDownload(d.URL, d.SHA256, d.TokenEnv, d.Headers, d.CACert)
		if err != nil {
			return err
		}
		scratch := filepath.Join(tmpDir, fmt.Sprintf("%03d", i))
		if err := os.Mkdir(scratch, 0o700); err != nil {
			return fmt.Errorf("create a scratch directory for %s: %w", name, err)
		}
		dst := filepath.Join(scratch, name)
		if err := verifiedDownloadFn(ctx, spec, dst); err != nil {
			return err
		}
		n, err := importOnlineFileToRepo(dst, repoPath)
		if err != nil {
			return fmt.Errorf("add %s to the local repository: %w", name, err)
		}
		if n == 0 {
			return fmt.Errorf("%s holds no .deb file", name)
		}
		// What was imported is in the repository; the download must not stay until
		// the whole list is done, or the scratch space adds up over the entries.
		if err := os.RemoveAll(scratch); err != nil {
			logger.Logger().Warnf("Failed to remove %s: %v", scratch, err)
		}
	}
	return nil
}
