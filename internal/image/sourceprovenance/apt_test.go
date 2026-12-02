package sourceprovenance

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
)

func TestStageAptRetrievalConfigurationReusesTargetKeyring(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	keyring := "/usr/share/keyrings/example-archive.gpg"
	keyPath := targetPath(root, keyring)
	repository := testSourceRepository()
	repository.TargetKeyring = keyring
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		t.Fatalf("create target keyring directory: %v", err)
	}
	if err := os.WriteFile(keyPath, repository.SigningKey, 0o644); err != nil {
		t.Fatalf("write target keyring: %v", err)
	}

	err := stageAptRetrievalConfiguration(root, testAptReport(repository))

	if err != nil {
		t.Fatalf("stageAptRetrievalConfiguration: %v", err)
	}
	data := readTestFile(t, targetPath(root, aptRetrievalPath+"/sources.list.d/"+repository.RepositoryID+".sources"))
	want := "Types: deb-src\nURIs: https://packages.example.test/ubuntu\nSuites: resolute\n" +
		"Components: main\nSigned-By: " + keyring + "\n"
	if string(data) != want {
		t.Errorf("source definition = %q, want %q", data, want)
	}
	if _, err := os.Stat(targetPath(root, aptRetrievalPath+"/keyrings")); !os.IsNotExist(err) {
		t.Errorf("source keyring directory exists while existing keyring was reusable: %v", err)
	}
	assertEmptyDirectory(t, targetPath(root, aptListsPath))
	if got := readTestFile(t, targetPath(root, aptRetrievalPath+"/apt.conf")); string(got) != isolatedAptConfig {
		t.Errorf("apt.conf = %q, want %q", got, isolatedAptConfig)
	}
}

func TestStageAptRetrievalConfigurationStagesMissingTargetKey(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	repository := testSourceRepository()
	repository.TargetKeyring = "/usr/share/keyrings/not-persisted.gpg"
	repository.SigningKey = []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nverified source key\n")

	err := stageAptRetrievalConfiguration(root, testAptReport(repository))

	if err != nil {
		t.Fatalf("stageAptRetrievalConfiguration: %v", err)
	}
	sources := string(readTestFile(t, targetPath(root,
		aptRetrievalPath+"/sources.list.d/"+repository.RepositoryID+".sources")))
	const prefix = "Signed-By: /usr/share/sbom/source-provenance/keyrings/key-"
	if !strings.Contains(sources, prefix) || !strings.Contains(sources, ".asc\n") {
		t.Errorf("source definition does not reference staged armored key: %q", sources)
	}
	keyrings, err := os.ReadDir(targetPath(root, aptRetrievalPath+"/keyrings"))
	if err != nil {
		t.Fatalf("read staged keyrings: %v", err)
	}
	if len(keyrings) != 1 {
		t.Fatalf("staged keyrings = %d, want 1", len(keyrings))
	}
	if got := readTestFile(t, filepath.Join(targetPath(root, aptRetrievalPath+"/keyrings"), keyrings[0].Name())); string(got) != string(repository.SigningKey) {
		t.Errorf("staged signing key = %q, want %q", got, repository.SigningKey)
	}
}

func TestStageAptRetrievalConfigurationStagesWrongTargetKey(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	repository := testSourceRepository()
	repository.TargetKeyring = "/usr/share/keyrings/wrong.gpg"
	keyPath := targetPath(root, repository.TargetKeyring)
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		t.Fatalf("create target keyring directory: %v", err)
	}
	if err := os.WriteFile(keyPath, []byte("different trust"), 0o644); err != nil {
		t.Fatalf("write target keyring: %v", err)
	}

	err := stageAptRetrievalConfiguration(root, testAptReport(repository))

	if err != nil {
		t.Fatalf("stageAptRetrievalConfiguration: %v", err)
	}
	sources := string(readTestFile(t, targetPath(root,
		aptRetrievalPath+"/sources.list.d/"+repository.RepositoryID+".sources")))
	if !strings.Contains(sources, "/usr/share/sbom/source-provenance/keyrings/") {
		t.Errorf("wrong target keyring was reused: %q", sources)
	}
}

func TestStageAptRetrievalConfigurationDeduplicatesDefinitionsAndKeys(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	first := testSourceRepository()
	first.SigningKey = []byte("shared source key")
	secondRepository := *first
	secondRepository.RepositoryID = "deb-source-equivalent"
	firstReport := testAptReport(first)
	secondReport := testAptReport(&secondRepository)
	firstReport.Packages = append(firstReport.Packages, secondReport.Packages...)

	err := stageAptRetrievalConfiguration(root, firstReport)

	if err != nil {
		t.Fatalf("stageAptRetrievalConfiguration: %v", err)
	}
	keyrings, err := os.ReadDir(targetPath(root, aptRetrievalPath+"/keyrings"))
	if err != nil {
		t.Fatalf("read keyrings: %v", err)
	}
	if len(keyrings) != 1 {
		t.Errorf("keyring files = %d, want 1", len(keyrings))
	}
	sources, err := os.ReadDir(targetPath(root, aptRetrievalPath+"/sources.list.d"))
	if err != nil {
		t.Fatalf("read source definitions: %v", err)
	}
	if len(sources) != 1 {
		t.Errorf("equivalent source definitions = %d, want 1", len(sources))
	}
}

func TestStageAptRetrievalConfigurationIsAcceptedByAPT(t *testing.T) {
	t.Parallel()

	aptConfig, err := exec.LookPath("apt-config")
	if err != nil {
		t.Skip("apt-config is unavailable")
	}
	root := t.TempDir()
	if err := stageAptRetrievalConfiguration(root, testAptReport(testSourceRepository())); err != nil {
		t.Fatalf("stageAptRetrievalConfiguration: %v", err)
	}
	configPath := targetPath(root, aptRetrievalPath+"/apt.conf")
	command := exec.Command(aptConfig, "-c", configPath, "dump")
	command.Env = append(os.Environ(), "APT_CONFIG="+configPath)

	output, err := command.CombinedOutput()

	if err != nil {
		t.Fatalf("apt-config rejected generated configuration: %v\n%s", err, output)
	}
	for _, setting := range []string{
		`Dir::Etc::main "/dev/null";`,
		`Dir::State::lists "/var/lib/ict/source-provenance/lists";`,
		`APT::Update::Error-Mode "any";`,
	} {
		if !strings.Contains(string(output), setting) {
			t.Errorf("apt-config output does not contain %q", setting)
		}
	}
}

func TestStageAptRetrievalConfigurationReplacesStaleState(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourcesDirectory := targetPath(root, aptRetrievalPath+"/sources.list.d")
	listsDirectory := targetPath(root, aptListsPath)
	if err := os.MkdirAll(sourcesDirectory, 0o755); err != nil {
		t.Fatalf("create stale sources directory: %v", err)
	}
	if err := os.MkdirAll(listsDirectory, 0o755); err != nil {
		t.Fatalf("create stale lists directory: %v", err)
	}
	staleSource := filepath.Join(sourcesDirectory, "stale.sources")
	staleIndex := filepath.Join(listsDirectory, "old_Sources")
	for path, content := range map[string]string{staleSource: "old", staleIndex: "cached"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write stale fixture %s: %v", path, err)
		}
	}

	err := stageAptRetrievalConfiguration(root, testAptReport(testSourceRepository()))

	if err != nil {
		t.Fatalf("stageAptRetrievalConfiguration: %v", err)
	}
	if _, err := os.Stat(staleSource); !os.IsNotExist(err) {
		t.Errorf("stale source definition remains: %v", err)
	}
	assertEmptyDirectory(t, listsDirectory)
}

func TestStageAptRetrievalConfigurationWithoutVerifiedSourcesRemovesConfiguration(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	configuration := targetPath(root, aptRetrievalPath)
	if err := os.MkdirAll(configuration, 0o755); err != nil {
		t.Fatalf("create stale configuration: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configuration, "apt.conf"), []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale configuration: %v", err)
	}

	err := stageAptRetrievalConfiguration(root, Report{})

	if err != nil {
		t.Fatalf("stageAptRetrievalConfiguration: %v", err)
	}
	if _, err := os.Stat(configuration); !os.IsNotExist(err) {
		t.Errorf("empty active retrieval configuration remains: %v", err)
	}
	assertEmptyDirectory(t, targetPath(root, aptListsPath))
}

func TestVerifiedAptSourceDefinitionsRejectsUnsafeFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*ospackage.SourceRepositoryContext)
	}{
		{name: "repository identity", mutate: func(repository *ospackage.SourceRepositoryContext) { repository.RepositoryID = "../escape" }},
		{name: "URL injection", mutate: func(repository *ospackage.SourceRepositoryContext) {
			repository.URL = "https://example.test/repo\nTypes: deb"
		}},
		{name: "URL whitespace", mutate: func(repository *ospackage.SourceRepositoryContext) {
			repository.URL = "https://example.test/repo https://attacker.example.test/repo"
		}},
		{name: "suite traversal", mutate: func(repository *ospackage.SourceRepositoryContext) { repository.Suite = "stable/../unstable" }},

		{name: "component injection", mutate: func(repository *ospackage.SourceRepositoryContext) { repository.Component = "main\nTypes: deb" }},
		{name: "relative keyring", mutate: func(repository *ospackage.SourceRepositoryContext) {
			repository.TargetKeyring = "usr/share/keyrings/key.gpg"
		}},
		{name: "managed keyring", mutate: func(repository *ospackage.SourceRepositoryContext) {
			repository.TargetKeyring = aptRetrievalPath + "/keyrings/key.gpg"
		}},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repository := testSourceRepository()
			tt.mutate(repository)

			_, err := verifiedAptSourceDefinitions(testAptReport(repository))

			if err == nil {
				t.Fatal("verifiedAptSourceDefinitions succeeded, want validation error")
			}
		})
	}
}

func TestStageAptRetrievalConfigurationRejectsSymlinkParent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()
	share := targetPath(root, "/usr/share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatalf("create target share directory: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(share, "sbom")); err != nil {
		t.Fatalf("create symlink fixture: %v", err)
	}

	err := stageAptRetrievalConfiguration(root, testAptReport(testSourceRepository()))

	if err == nil {
		t.Fatal("stageAptRetrievalConfiguration succeeded through symlink, want error")
	}
	entries, readErr := os.ReadDir(outside)
	if readErr != nil {
		t.Fatalf("read outside directory: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("outside directory modified through symlink: %v", entries)
	}
}

func testAptReport(repository *ospackage.SourceRepositoryContext) Report {
	evidence := &ospackage.SourceEvidence{
		RepositoryID: repository.RepositoryID, ReleaseDigest: strings.Repeat("a", 64),
		IndexDigest: strings.Repeat("b", 64), SigningKeyFingerprint: strings.Repeat("c", 40),
		Artifacts:  []ospackage.SourceArtifact{{Filename: "example.dsc", SHA256: strings.Repeat("d", 64)}},
		Repository: repository,
	}
	return Report{Packages: []Package{{
		Name: "example", Version: "1", SourceName: "example", SourceVersion: "1",
		RepositoryID: repository.RepositoryID, MappingStatus: manifest.ProvenanceStatusResolved,
		SourceEvidence: evidence, Class: ResolvedAndInstalled,
	}}}
}

func testSourceRepository() *ospackage.SourceRepositoryContext {
	return &ospackage.SourceRepositoryContext{
		RepositoryID: "deb-source-example", URL: "https://packages.example.test/ubuntu",
		Suite: "resolute", Component: "main", SigningKey: []byte("verified key"),
	}
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func assertEmptyDirectory(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatalf("read directory %s: %v", path, err)
	}
	if len(entries) != 0 {
		t.Errorf("directory %s is not empty: %v", path, entries)
	}
}
