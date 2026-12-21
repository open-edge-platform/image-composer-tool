package overlay

import (
	"fmt"
	"io"
	"os"
)

// The ISO's files are read by root on the build host. The ISO is the image owner's
// choice, but its names and links are still data: a link in it must lead to a file of
// the ISO, never to one of the host. These helpers read through the same confined
// walk the rest of the overlay uses for an image root.

// Limits for the metadata read from an ISO.
const (
	maxISOCatalogSize  = 8 << 20
	maxISORelease      = 16 << 20
	maxISOChecksumFile = 64 << 20
	maxISOSourcesFile  = 1 << 20
	// maxISOAutoinstallFile bounds the baseline's /autoinstall.yaml.
	maxISOAutoinstallFile = 1 << 20
)

// readConfinedFile reads the regular file rel of the tree at root, resolving links
// inside root, and fails when it is larger than limit. A file that is not there
// reports an error that satisfies errors.Is(err, fs.ErrNotExist).
func readConfinedFile(root, rel string, limit int64) ([]byte, error) {
	host, err := resolveInRoot(root, "/"+rel)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(host)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rel, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", rel, limit)
	}
	return data, nil
}
