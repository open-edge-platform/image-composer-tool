package sourceprovenance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/security"
)

const (
	aptRetrievalPath = "/usr/share/sbom/source-provenance"
	aptListsPath     = "/var/lib/ict/source-provenance/lists"
)

var aptRepositoryIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var aptRepositoryFieldPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_/-]*$`)
var aptComponentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]*$`)

const isolatedAptConfig = `Dir::Etc::parts "-";
Dir::Etc::main "/dev/null";

Dir::Etc::sourcelist "/dev/null";
Dir::Etc::sourceparts "/usr/share/sbom/source-provenance/sources.list.d";

Dir::Etc::preferences "/dev/null";
Dir::Etc::preferencesparts "-";

Dir::State::lists "/var/lib/ict/source-provenance/lists";

Dir::Cache::pkgcache "";
Dir::Cache::srcpkgcache "";

APT::Update::Error-Mode "any";
`

type aptSourceDefinition struct {
	Repository *ospackage.SourceRepositoryContext
	SignedBy   string
}

func stageAptRetrievalConfiguration(root string, report Report) error {
	definitions, err := verifiedAptSourceDefinitions(report)
	if err != nil {
		return err
	}
	if err := replaceAptRetrievalConfiguration(root, definitions); err != nil {
		return err
	}
	if err := replaceAptListsDirectory(root); err != nil {
		return err
	}
	return nil
}

func verifiedAptSourceDefinitions(report Report) ([]aptSourceDefinition, error) {
	byID := make(map[string]aptSourceDefinition)
	for _, pkg := range report.Packages {
		if !pkg.HasVerifiedSource() || pkg.SourceEvidence.Repository == nil {
			continue
		}
		repository := pkg.SourceEvidence.Repository
		if err := validateAptSourceRepository(repository); err != nil {
			return nil, err
		}
		definition := aptSourceDefinition{Repository: repository, SignedBy: repository.TargetKeyring}
		if current, found := byID[repository.RepositoryID]; found {
			if !sameAptSourceDefinition(current, definition) {
				return nil, fmt.Errorf("conflicting verified source repository context %q", repository.RepositoryID)
			}
			continue
		}
		byID[repository.RepositoryID] = definition
	}
	definitions := make([]aptSourceDefinition, 0, len(byID))
	for _, definition := range byID {
		definitions = append(definitions, definition)
	}
	sort.Slice(definitions, func(i, j int) bool {
		return definitions[i].Repository.RepositoryID < definitions[j].Repository.RepositoryID
	})
	unique := definitions[:0]
	seen := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		key := aptSourceDefinitionKey(definition)
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, definition)
	}
	return unique, nil
}

func sameAptSourceDefinition(left, right aptSourceDefinition) bool {
	return aptSourceDefinitionKey(left) == aptSourceDefinitionKey(right)
}

func aptSourceDefinitionKey(definition aptSourceDefinition) string {
	repository := definition.Repository
	return strings.Join([]string{
		repository.URL, repository.Suite, repository.Component, definition.SignedBy, string(repository.SigningKey),
	}, "\x00")
}

func validateAptSourceRepository(repository *ospackage.SourceRepositoryContext) error {
	if repository == nil || !aptRepositoryIDPattern.MatchString(repository.RepositoryID) {
		return fmt.Errorf("invalid source repository identity")
	}
	parsed, err := url.Parse(repository.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" || strings.IndexFunc(repository.URL, invalidAptCharacter) >= 0 {
		return fmt.Errorf("invalid source repository URL for %q", repository.RepositoryID)
	}
	if !aptRepositoryFieldPattern.MatchString(repository.Suite) || containsDotPath(repository.Suite) {
		return fmt.Errorf("invalid source repository suite for %q", repository.RepositoryID)
	}
	if !aptComponentPattern.MatchString(repository.Component) {
		return fmt.Errorf("invalid source repository component for %q", repository.RepositoryID)
	}
	if repository.TargetKeyring != "" && !validTargetKeyringPath(repository.TargetKeyring) {
		return fmt.Errorf("invalid target keyring path for %q", repository.RepositoryID)
	}
	return nil
}

func invalidAptCharacter(character rune) bool {
	return unicode.IsSpace(character) || unicode.IsControl(character)
}

func containsDotPath(value string) bool {
	for _, component := range strings.Split(value, "/") {
		if component == "." || component == ".." {
			return true
		}
	}
	return false
}

func validTargetKeyringPath(path string) bool {
	return targetAptKeyringPath(path) && !strings.HasPrefix(path, aptRetrievalPath+string(filepath.Separator))
}

func replaceAptRetrievalConfiguration(root string, definitions []aptSourceDefinition) error {
	finalPath := targetPath(root, aptRetrievalPath)
	parent := filepath.Dir(finalPath)
	if err := prepareSafeDirectory(root, parent); err != nil {
		return fmt.Errorf("preparing source provenance directory: %w", err)
	}
	if err := rejectExistingSymlink(finalPath); err != nil {
		return err
	}
	if len(definitions) == 0 {
		if err := os.RemoveAll(finalPath); err != nil {
			return fmt.Errorf("removing stale source retrieval configuration: %w", err)
		}
		return nil
	}

	temporary, err := os.MkdirTemp(parent, ".source-provenance-")
	if err != nil {
		return fmt.Errorf("creating temporary source retrieval configuration: %w", err)
	}
	defer os.RemoveAll(temporary)
	if err := os.Chmod(temporary, 0o755); err != nil {
		return fmt.Errorf("setting source retrieval configuration permissions: %w", err)
	}
	if err := writeAptRetrievalConfiguration(root, temporary, definitions); err != nil {
		return err
	}
	backup := finalPath + ".previous"
	if err := rejectExistingSymlink(backup); err != nil {
		return err
	}
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("removing stale source retrieval backup: %w", err)
	}
	hadPrevious := false
	if _, err := os.Lstat(finalPath); err == nil {
		hadPrevious = true
		if err := os.Rename(finalPath, backup); err != nil {
			return fmt.Errorf("backing up source retrieval configuration: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("checking source retrieval configuration: %w", err)
	}
	if err := os.Rename(temporary, finalPath); err != nil {
		if hadPrevious {
			if restoreErr := os.Rename(backup, finalPath); restoreErr != nil {
				return fmt.Errorf("publishing source retrieval configuration: %w; restoring previous configuration: %v", err, restoreErr)
			}
		}
		return fmt.Errorf("publishing source retrieval configuration: %w", err)
	}
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("removing source retrieval backup: %w", err)
	}
	return nil
}

func writeAptRetrievalConfiguration(root, directory string, definitions []aptSourceDefinition) error {
	if err := security.SafeWriteFile(filepath.Join(directory, "apt.conf"), []byte(isolatedAptConfig), 0o644,
		security.RejectSymlinks); err != nil {
		return fmt.Errorf("writing isolated APT configuration: %w", err)
	}
	sourcesDirectory := filepath.Join(directory, "sources.list.d")
	if err := os.MkdirAll(sourcesDirectory, 0o755); err != nil {
		return fmt.Errorf("creating source repository directory: %w", err)
	}
	keyByHash := make(map[string]string)
	for index := range definitions {
		definition := &definitions[index]
		signedBy, err := resolveSourceSigningKey(root, directory, definition.Repository, keyByHash)
		if err != nil {
			return err
		}
		definition.SignedBy = signedBy
		data := renderAptSourceDefinition(definition)
		filename := filepath.Join(sourcesDirectory, definition.Repository.RepositoryID+".sources")
		if err := security.SafeWriteFile(filename, []byte(data), 0o644, security.RejectSymlinks); err != nil {
			return fmt.Errorf("writing source repository definition %q: %w", definition.Repository.RepositoryID, err)
		}
	}
	return nil
}

func resolveSourceSigningKey(root, directory string, repository *ospackage.SourceRepositoryContext,
	keyByHash map[string]string,
) (string, error) {
	if repository.TargetKeyring != "" {
		keyPath := targetPath(root, repository.TargetKeyring)
		if err := rejectSymlinkParents(root, keyPath); err != nil {
			return "", fmt.Errorf("checking target keyring for %q: %w", repository.RepositoryID, err)
		}
		info, err := os.Lstat(keyPath)
		switch {
		case err == nil:
			if info.Mode().IsRegular() && info.Mode().Perm()&0o444 != 0 {
				key, readErr := security.SafeReadFile(keyPath, security.RejectSymlinks)
				if readErr == nil && keyringPreservesSigningTrust(key, repository) {
					return repository.TargetKeyring, nil
				}
			}
		case !os.IsNotExist(err):
			return "", fmt.Errorf("checking target keyring for %q: %w", repository.RepositoryID, err)
		}
	}
	if len(repository.SigningKey) == 0 {
		return "", fmt.Errorf("verified signing key unavailable for %q", repository.RepositoryID)
	}

	digest := fmt.Sprintf("%x", sha256.Sum256(repository.SigningKey))
	if existing, found := keyByHash[digest]; found {
		return existing, nil
	}
	extension := ".gpg"
	if bytes.Contains(repository.SigningKey, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		extension = ".asc"
	}
	filename := "key-" + digest[:16] + extension
	keyDirectory := filepath.Join(directory, "keyrings")
	if err := os.MkdirAll(keyDirectory, 0o755); err != nil {
		return "", fmt.Errorf("creating source keyring directory: %w", err)
	}
	if err := security.SafeWriteFile(filepath.Join(keyDirectory, filename), repository.SigningKey, 0o644,
		security.RejectSymlinks); err != nil {
		return "", fmt.Errorf("staging source signing key for %q: %w", repository.RepositoryID, err)
	}
	absolute := filepath.Join(aptRetrievalPath, "keyrings", filename)
	keyByHash[digest] = absolute
	return absolute, nil
}

func keyringPreservesSigningTrust(key []byte, repository *ospackage.SourceRepositoryContext) bool {
	if bytes.Equal(key, repository.SigningKey) {
		return true
	}
	if repository.SigningKeyFingerprint == "" {
		return false
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(key))
	if err != nil {
		entities, err = openpgp.ReadKeyRing(bytes.NewReader(key))
	}
	if err != nil {
		return false
	}
	for _, entity := range entities {
		if hex.EncodeToString(entity.PrimaryKey.Fingerprint[:]) == strings.ToLower(repository.SigningKeyFingerprint) {
			return true
		}
	}
	return false
}

func renderAptSourceDefinition(definition *aptSourceDefinition) string {
	repository := definition.Repository
	return fmt.Sprintf("Types: deb-src\nURIs: %s\nSuites: %s\nComponents: %s\nSigned-By: %s\n",
		repository.URL, repository.Suite, repository.Component, definition.SignedBy)
}

func replaceAptListsDirectory(root string) error {
	path := targetPath(root, aptListsPath)
	if err := rejectSymlinkParents(root, path); err != nil {
		return fmt.Errorf("checking source APT lists directory: %w", err)
	}
	if err := rejectExistingSymlink(path); err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("removing stale source APT lists: %w", err)
	}
	if err := prepareSafeDirectory(root, path); err != nil {
		return fmt.Errorf("creating source APT lists directory: %w", err)
	}
	return nil
}

func prepareSafeDirectory(root, directory string) error {
	if err := rejectSymlinkParents(root, directory); err != nil {
		return err
	}
	if err := rejectExistingSymlink(directory); err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	if err := rejectSymlinkParents(root, directory); err != nil {
		return err
	}
	return rejectExistingSymlink(directory)
}

func rejectExistingSymlink(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink in source provenance destination: %s", path)
	}
	return nil
}

func targetPath(root, absolute string) string {
	return filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(absolute, "/")))
}
