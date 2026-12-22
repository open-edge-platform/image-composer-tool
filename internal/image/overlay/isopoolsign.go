package overlay

import (
	"fmt"
	"os"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// The pool is only trusted by apt if its Release file is signed by a key apt
// knows. Canonical signs an ISO's pool with a one-time key whose public half is
// embedded in the squashfs, and an overlay that changes the pool has to re-sign it.
// It does the same: a fresh key per build, never stored, so there is no signing
// secret to manage. Its public half goes into the overlay layer (see isolayer.go).

const poolSigningKeyUID = "ICT overlay ISO signing key <iso-overlay@image-composer-tool.invalid>"

// poolSignerAPI is what the builder needs of the signing key; the builder's tests
// replace it so they do not need gpg.
type poolSignerAPI interface {
	signDetached(file, sig string) error
	publicKey() (string, error)
	discard() error
	close()
}

// newPoolSignerFn creates the signing key; a seam for the builder's tests.
var newPoolSignerFn = func() (poolSignerAPI, error) { return newPoolSigner() }

// poolSigner signs with a throwaway key in a private gpg home.
type poolSigner struct {
	home string
}

// newPoolSigner creates the key. The gpg home is under the system temp directory
// because gpg-agent's socket path has a short length limit that a deep build
// workspace could exceed.
func newPoolSigner() (*poolSigner, error) {
	home, err := os.MkdirTemp("", "ict-gpg-")
	if err != nil {
		return nil, fmt.Errorf("create a gpg home: %w", err)
	}
	s := &poolSigner{home: home}
	cmd := fmt.Sprintf("gpg --homedir %s --batch --pinentry-mode loopback --passphrase '' --quick-generate-key %s ed25519 sign never",
		shell.QuoteArg(home), shell.QuoteArg(poolSigningKeyUID))
	if _, err := shell.ExecCmd(cmd, false, shell.HostPath, nil); err != nil {
		s.close()
		return nil, fmt.Errorf("generate the pool signing key: %w", err)
	}
	return s, nil
}

// signDetached writes an ASCII-armored detached signature of file to sig. apt
// rejects a binary signature in Release.gpg as an unsupported format.
func (s *poolSigner) signDetached(file, sig string) error {
	cmd := fmt.Sprintf("gpg --homedir %s --batch --yes --pinentry-mode loopback --passphrase '' --armor --detach-sign -o %s %s",
		shell.QuoteArg(s.home), shell.QuoteArg(sig), shell.QuoteArg(file))
	if _, err := shell.ExecCmd(cmd, false, shell.HostPath, nil); err != nil {
		return fmt.Errorf("sign %s: %w", file, err)
	}
	return nil
}

// publicKey returns the ASCII-armored public key.
func (s *poolSigner) publicKey() (string, error) {
	out, err := shell.ExecCmd("gpg --homedir "+shell.QuoteArg(s.home)+" --armor --export", false, shell.HostPath, nil)
	if err != nil {
		return "", fmt.Errorf("export the pool signing key: %w", err)
	}
	if !strings.Contains(out, "BEGIN PGP PUBLIC KEY BLOCK") {
		return "", fmt.Errorf("export the pool signing key: gpg returned no key")
	}
	return out, nil
}

// discard stops the key's agent and deletes the key. It reports a key that could not
// be deleted, and keeps the directory so that a later call tries again.
func (s *poolSigner) discard() error {
	if s.home == "" {
		return nil
	}
	if _, err := shell.ExecCmd("gpgconf --homedir "+shell.QuoteArg(s.home)+" --kill gpg-agent", false, shell.HostPath, nil); err != nil {
		log.Debugf("ISO overlay: stopping the signing agent: %v", err)
	}
	if err := os.RemoveAll(s.home); err != nil {
		return fmt.Errorf("delete the pool signing key in %s: %w", s.home, err)
	}
	s.home = ""
	return nil
}

// close discards the key, for a build that ends before it did.
func (s *poolSigner) close() {
	if err := s.discard(); err != nil {
		log.Warnf("ISO overlay: %v", err)
	}
}
