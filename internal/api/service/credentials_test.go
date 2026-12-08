// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"gopkg.in/yaml.v3"
)

// testPubKey is a throwaway ed25519 public key, generated for these tests and
// held by nobody. A public key is not a secret; it is here as a literal so the
// tests exercise the real OpenSSH parser rather than a stub.
const testPubKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEFoaP9Qqm8uDNaok/P4QsOihd5kZ+FhrAdOWJesmBzR ict-test-key"

func sudoUser(name string) config.UserConfig {
	return config.UserConfig{Name: name, Sudo: true}
}

func ptr(v int) *int { return &v }

func templateWithUsers(users ...config.UserConfig) *config.ImageTemplate {
	return &config.ImageTemplate{SystemConfig: config.SystemConfig{Users: users}}
}

// TestCredentialRequirements covers which accounts are reported, which are
// Required, and whether each reads as satisfied. The unsatisfied sudo case is
// the one that matters most: it is what the curated unattended-ISO templates
// ship, and reporting it is what lets the UI prompt instead of letting a build
// fail minutes in. Every user is listed, and every one is Required unless
// confined to a startupScript — the only exemption the rule allows.
func TestCredentialRequirements(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		users []config.UserConfig
		want  []CredentialRequirement
	}{
		{
			name:  "sudo user with no credential is required and unsatisfied",
			users: []config.UserConfig{sudoUser("admin")},
			want:  []CredentialRequirement{{User: "admin", Sudo: true, Required: true, Satisfied: false}},
		},
		{
			// A template pointing at a key file holding only comments reaches
			// here with SSHAuthorizedKeys empty, because lowerSSHKeyFiles skips
			// comment lines. That is the EdgePack admin.pub case.
			name: "sudo user whose key file yielded no keys is unsatisfied",
			users: []config.UserConfig{{
				Name: "admin", Sudo: true,
				SSHAuthorizedKeysFiles: []string{"additionalfiles/base-platform/admin.pub"},
			}},
			want: []CredentialRequirement{{User: "admin", Sudo: true, Required: true, Satisfied: false}},
		},
		{
			name: "inline SSH key satisfies",
			users: []config.UserConfig{{
				Name: "admin", Sudo: true, SSHAuthorizedKeys: []string{testPubKey},
			}},
			want: []CredentialRequirement{{User: "admin", Sudo: true, Required: true, Satisfied: true}},
		},
		{
			name:  "password satisfies",
			users: []config.UserConfig{{Name: "admin", Sudo: true, Password: "$6$salt$hash"}},
			want:  []CredentialRequirement{{User: "admin", Sudo: true, Required: true, Satisfied: true}},
		},
		{
			name:  "sudo via admin group counts as privileged",
			users: []config.UserConfig{{Name: "ops", Groups: []string{"wheel"}}},
			want:  []CredentialRequirement{{User: "ops", Sudo: true, Required: true, Satisfied: false}},
		},
		{
			name:  "standard user without credential is also required",
			users: []config.UserConfig{{Name: "guest"}},
			want:  []CredentialRequirement{{User: "guest", Sudo: false, Required: true, Satisfied: false}},
		},
		{
			name:  "root without the sudo flag is required",
			users: []config.UserConfig{{Name: "root"}},
			want:  []CredentialRequirement{{User: "root", Sudo: false, Required: true, Satisfied: false}},
		},
		{
			// The installer environment's console account, confined to its script:
			// still listed, but neither required nor satisfied-by-default implied.
			name:  "a user confined to a startup script is not required",
			users: []config.UserConfig{{Name: "root", StartupScript: "/usr/bin/installer"}},
			want:  []CredentialRequirement{{User: "root", Sudo: false, Required: false, Satisfied: true}},
		},
		{
			name:  "standard user confined to a startup script is not required",
			users: []config.UserConfig{{Name: "guest", StartupScript: "/usr/bin/kiosk"}},
			want:  []CredentialRequirement{{User: "guest", Sudo: false, Required: false, Satisfied: true}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := credentialRequirements(templateWithUsers(tt.users...))
			if len(got) != len(tt.want) {
				t.Fatalf("got %d requirements %+v, want %d", len(got), got, len(tt.want))
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("requirement %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// TestMissingCredentialError covers the 400 a curated template with no login
// earns: it names the account, keeps the class a client can recognise, and gives
// advice a Web UI or API client can act on rather than a CLI flag.
func TestMissingCredentialError(t *testing.T) {
	t.Parallel()

	err := missingCredentialError([]config.UserConfig{
		{Name: "guest", Password: "$6$salt$hash"},
		sudoUser("admin"),
	})
	if !errors.Is(err, errCredentialRequired) || !errors.Is(err, errBadBuildRequest) {
		t.Fatalf("err = %v, want it to wrap errCredentialRequired and errBadBuildRequest", err)
	}
	msg := err.Error()
	for _, want := range []string{"user admin", "credentials dialog"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "--ssh-authorized-key") {
		t.Errorf("message %q names a CLI flag a Web UI user cannot pass", msg)
	}

	keyed := config.UserConfig{Name: "admin", Sudo: true, SSHAuthorizedKeys: []string{testPubKey}}
	if err := missingCredentialError([]config.UserConfig{keyed}); err != nil {
		t.Errorf("err = %v for an account with a key, want nil", err)
	}
}

// TestValidateCredentialsRejects covers the inputs that must not reach a
// delta. Each is a 400 to the caller rather than a failed build.
func TestValidateCredentialsRejects(t *testing.T) {
	t.Parallel()

	parent := templateWithUsers(sudoUser("admin"), config.UserConfig{Name: "guest"})

	tests := []struct {
		name    string
		creds   []CredentialInput
		wantErr string
	}{
		{
			name:    "unknown user",
			creds:   []CredentialInput{{User: "nobody", Password: "hunter2"}},
			wantErr: "no such user in systemConfig.users",
		},
		{
			name:    "missing user name",
			creds:   []CredentialInput{{Password: "hunter2"}},
			wantErr: "missing a user name",
		},
		{
			name:    "neither password nor key",
			creds:   []CredentialInput{{User: "admin"}},
			wantErr: "supply a password, an SSH public key, or both",
		},
		{
			name: "same user twice",
			creds: []CredentialInput{
				{User: "admin", SSHAuthorizedKey: testPubKey},
				{User: "admin", Password: "hunter2"},
			},
			wantErr: "supplied more than once",
		},
		{
			name:    "malformed SSH key",
			creds:   []CredentialInput{{User: "admin", SSHAuthorizedKey: "not-a-key"}},
			wantErr: "not a valid OpenSSH public key line",
		},
		{
			name: "private key pasted instead of public",
			creds: []CredentialInput{{
				User:             "admin",
				SSHAuthorizedKey: "-----BEGIN OPENSSH PRIVATE KEY-----",
			}},
			wantErr: "looks like a private key",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := validateCredentials(tt.creds, parent)
			if err == nil {
				t.Fatalf("validateCredentials accepted %+v, want error", tt.creds)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// TestValidateCredentialsHashesPassword is the core secrecy guarantee: a
// plain-text password supplied over the API is replaced by a crypt hash before
// it can be written anywhere.
func TestValidateCredentialsHashesPassword(t *testing.T) {
	requireOpenssl(t)

	parent := templateWithUsers(sudoUser("admin"))
	const plaintext = "correct horse battery staple"

	got, err := validateCredentials([]CredentialInput{
		{User: "admin", Password: plaintext, SSHAuthorizedKey: testPubKey},
	}, parent)
	if err != nil {
		t.Fatalf("validateCredentials: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d credentials, want 1", len(got))
	}
	if got[0].Password == plaintext {
		t.Error("password was passed through as plain text")
	}
	if !config.IsCryptHash(got[0].Password) {
		t.Errorf("password = %q, want a complete crypt(3) hash", got[0].Password)
	}
	if got[0].SSHAuthorizedKey != testPubKey {
		t.Errorf("SSH key was altered: %q", got[0].SSHAuthorizedKey)
	}
}

// TestValidateCredentialsKeepsCryptHash confirms a value that is already a
// hash is not hashed again, which would make it unusable as a password.
func TestValidateCredentialsKeepsCryptHash(t *testing.T) {
	t.Parallel()

	const hash = "$6$rounds=5000$abcdefgh$" +
		"0123456789012345678901234567890123456789012345678901234567890123456789012345678901234a"
	if !config.IsCryptHash(hash) {
		t.Fatalf("test fixture %q is not recognised as a crypt hash", hash)
	}

	got, err := validateCredentials(
		[]CredentialInput{{User: "admin", Password: hash}}, templateWithUsers(sudoUser("admin")))
	if err != nil {
		t.Fatalf("validateCredentials: %v", err)
	}
	if got[0].Password != hash {
		t.Errorf("password = %q, want it left as the supplied hash", got[0].Password)
	}
}

// TestBuildDeltaCarriesCredentials confirms the generated delta declares the
// user, and that the rendered YAML is what a build would act on.
func TestBuildDeltaCarriesCredentials(t *testing.T) {
	t.Parallel()

	sel := Selection{
		Credentials: []CredentialInput{
			{User: "admin", Password: "$6$salt$hash", SSHAuthorizedKey: testPubKey},
		},
	}
	data, err := buildDelta("parent.yml",
		config.ImageInfo{Name: "img", Version: "1.0"},
		config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "iso"},
		sel, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}

	var d deltaTemplate
	if err := yaml.Unmarshal(data, &d); err != nil {
		t.Fatalf("generated delta is not parseable: %v", err)
	}
	if d.SystemConfig == nil || len(d.SystemConfig.Users) != 1 {
		t.Fatalf("delta does not declare exactly one user: %s", data)
	}
	u := d.SystemConfig.Users[0]
	if u.Name != "admin" || u.Password != "$6$salt$hash" {
		t.Errorf("delta user = %+v, want admin with the supplied hash", u)
	}
	if len(u.SSHAuthorizedKeys) != 1 || u.SSHAuthorizedKeys[0] != testPubKey {
		t.Errorf("delta SSH keys = %v, want the supplied key", u.SSHAuthorizedKeys)
	}
	// hash_algo must stay absent: the value is already a hash, and declaring an
	// algorithm would make the build hash it a second time.
	if strings.Contains(string(data), "hash_algo") {
		t.Errorf("delta declares hash_algo:\n%s", data)
	}
}

// TestValidateNewUsersRejects covers the inputs that must not create an
// account. The collision case is the important one: a name the template
// already declares has to be refused, since merging into it would silently
// rewrite a curated account's privileges.
func TestValidateNewUsersRejects(t *testing.T) {
	t.Parallel()

	parent := templateWithUsers(sudoUser("admin"), config.UserConfig{Name: "guest"})

	tests := []struct {
		name    string
		users   []NewUserInput
		wantErr string
	}{
		{
			name:    "missing name",
			users:   []NewUserInput{{Password: "hunter2"}},
			wantErr: "missing a name",
		},
		{
			name:    "illegal name",
			users:   []NewUserInput{{User: "-nope", Password: "hunter2"}},
			wantErr: "name must match",
		},
		{
			name:    "name the template already declares",
			users:   []NewUserInput{{User: "admin", Password: "hunter2"}},
			wantErr: "the template already declares this user",
		},
		{
			name: "same new user twice",
			users: []NewUserInput{
				{User: "ops", SSHAuthorizedKey: testPubKey},
				{User: "ops", SSHAuthorizedKey: testPubKey},
			},
			wantErr: "supplied more than once",
		},
		{
			name:    "neither password nor key",
			users:   []NewUserInput{{User: "ops"}},
			wantErr: "supply a password, an SSH public key, or both",
		},
		{
			name:    "illegal group",
			users:   []NewUserInput{{User: "ops", SSHAuthorizedKey: testPubKey, Groups: []string{"bad group"}}},
			wantErr: "must match",
		},
		{
			name:    "relative startup script",
			users:   []NewUserInput{{User: "ops", SSHAuthorizedKey: testPubKey, StartupScript: "kiosk.sh"}},
			wantErr: "absolute path",
		},
		{
			name:    "malformed SSH key",
			users:   []NewUserInput{{User: "ops", SSHAuthorizedKey: "not-a-key"}},
			wantErr: "not a valid OpenSSH public key line",
		},
		// Nothing checks a request body against the OpenAPI bounds at runtime, so
		// each one has to be enforced here or a value outside the published
		// contract reaches the generated delta.
		{
			name:    "password longer than the contract allows",
			users:   []NewUserInput{{User: "ops", Password: strings.Repeat("a", 257)}},
			wantErr: "password exceeds 256 characters",
		},
		{
			name:    "SSH key longer than the contract allows",
			users:   []NewUserInput{{User: "ops", SSHAuthorizedKey: strings.Repeat("a", 4097)}},
			wantErr: "SSH public key exceeds 4096 characters",
		},
		{
			name:    "home longer than the contract allows",
			users:   []NewUserInput{{User: "ops", Password: "hunter2", Home: "/" + strings.Repeat("a", 256)}},
			wantErr: "home directory exceeds 256 characters",
		},
		{
			name: "too many groups",
			users: []NewUserInput{{
				User: "ops", Password: "hunter2",
				Groups: func() []string {
					g := make([]string, 65)
					for i := range g {
						g[i] = fmt.Sprintf("g%d", i)
					}
					return g
				}(),
			}},
			wantErr: "too many groups",
		},
		{
			name:    "duplicate group",
			users:   []NewUserInput{{User: "ops", Password: "hunter2", Groups: []string{"docker", "docker"}}},
			wantErr: "listed more than once",
		},
		{
			name:    "password max age above the contract maximum",
			users:   []NewUserInput{{User: "ops", Password: "hunter2", PasswordMaxAge: ptr(100000)}},
			wantErr: "between 0 and 99999",
		},
		{
			name:    "negative password max age",
			users:   []NewUserInput{{User: "ops", Password: "hunter2", PasswordMaxAge: ptr(-1)}},
			wantErr: "between 0 and 99999",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := validateNewUsers(tt.users, parent)
			if err == nil {
				t.Fatalf("validateNewUsers accepted %+v, want error", tt.users)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// TestValidateNewUsersStartupScriptNeedsNoLogin covers the one account the
// credential rule exempts (config.UserConfig.CredentialRequired): confined to
// a startup script, it has no interactive login to protect. Demanding one
// would make an account the template format allows impossible to create.
func TestValidateNewUsersStartupScriptNeedsNoLogin(t *testing.T) {
	t.Parallel()

	users := []NewUserInput{{User: "kiosk", StartupScript: "/usr/local/bin/kiosk.sh"}}
	got, err := validateNewUsers(users, templateWithUsers(sudoUser("admin")))
	if err != nil {
		t.Fatalf("validateNewUsers rejected a startup-script account: %v", err)
	}
	if len(got) != 1 || got[0].Password != "" || got[0].SSHAuthorizedKey != "" {
		t.Errorf("got %+v, want the account passed through with no login", got)
	}
}

// TestBuildDeltaCreatesUser confirms an added account reaches the delta with
// the options the template schema allows for one, so the build creates it
// rather than only giving it a login.
func TestBuildDeltaCreatesUser(t *testing.T) {
	t.Parallel()

	maxAge := 90
	sel := Selection{
		NewUsers: []NewUserInput{{
			User:             "operator",
			Password:         "$6$salt$hash",
			SSHAuthorizedKey: testPubKey,
			Sudo:             true,
			Groups:           []string{"docker"},
			Shell:            "/bin/bash",
			Home:             "/home/operator",
			PasswordMaxAge:   &maxAge,
		}},
	}
	data, err := buildDelta("parent.yml",
		config.ImageInfo{Name: "img", Version: "1.0"},
		config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "iso"},
		sel, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}

	var d deltaTemplate
	if err := yaml.Unmarshal(data, &d); err != nil {
		t.Fatalf("generated delta is not parseable: %v", err)
	}
	if d.SystemConfig == nil || len(d.SystemConfig.Users) != 1 {
		t.Fatalf("delta does not declare exactly one user: %s", data)
	}
	u := d.SystemConfig.Users[0]
	if u.Name != "operator" || !u.Sudo || u.Shell != "/bin/bash" || u.Home != "/home/operator" {
		t.Errorf("delta user = %+v, want the supplied account configuration", u)
	}
	if len(u.Groups) != 1 || u.Groups[0] != "docker" {
		t.Errorf("delta groups = %v, want [docker]", u.Groups)
	}
	if u.PasswordMaxAge == nil || *u.PasswordMaxAge != maxAge {
		t.Errorf("delta passwordMaxAge = %v, want %d", u.PasswordMaxAge, maxAge)
	}
}

// TestRedactDeltaYAML covers the copy returned to the caller. The Advanced tab
// renders it with Copy and Export, so a password hash in it would be on screen
// and in a downloaded file.
func TestRedactDeltaYAML(t *testing.T) {
	t.Parallel()

	sel := Selection{
		Credentials: []CredentialInput{
			{User: "admin", Password: "$6$salt$hash", SSHAuthorizedKey: testPubKey},
		},
	}
	data, err := buildDelta("parent.yml",
		config.ImageInfo{Name: "img", Version: "1.0"},
		config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "iso"},
		sel, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}

	// The bytes a build reads keep the real value.
	if !strings.Contains(string(data), "$6$salt$hash") {
		t.Fatalf("delta written for the build lost the password hash:\n%s", data)
	}

	redacted := redactDeltaYAML(data)
	if strings.Contains(redacted, "$6$salt$hash") {
		t.Errorf("redacted delta still contains the password hash:\n%s", redacted)
	}
	if !strings.Contains(redacted, config.RedactedValue) {
		t.Errorf("redacted delta does not mark the password:\n%s", redacted)
	}
	// The public key is not a secret and is what proves the key actually landed.
	if !strings.Contains(redacted, testPubKey) {
		t.Errorf("redacted delta dropped the SSH key:\n%s", redacted)
	}
}

// TestRedactDeltaYAMLPassesThroughWithoutUsers confirms the common case — a
// delta with no credentials — is returned byte-for-byte rather than re-rendered.
func TestRedactDeltaYAMLPassesThroughWithoutUsers(t *testing.T) {
	t.Parallel()

	data, err := buildDelta("parent.yml",
		config.ImageInfo{Name: "img", Version: "1.0"},
		config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "iso"},
		Selection{Packages: []string{"curl"}}, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}
	if got := redactDeltaYAML(data); got != string(data) {
		t.Errorf("delta without credentials was altered:\ngot:\n%s\nwant:\n%s", got, data)
	}
}

// TestDeltaUsersSorted confirms the same selection always renders the same
// bytes, which is what makes the Review pane's delta diffable.
func TestDeltaUsersSorted(t *testing.T) {
	t.Parallel()

	got := deltaUsers([]CredentialInput{
		{User: "zoe", Password: "$6$a$b"},
		{User: "admin", Password: "$6$c$d"},
	}, []NewUserInput{{User: "newbie", Password: "$6$e$f"}})
	if len(got) != 3 || got[0].Name != "admin" || got[1].Name != "newbie" || got[2].Name != "zoe" {
		t.Errorf("deltaUsers = %+v, want sorted by name", got)
	}
}

func requireOpenssl(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed; password hashing cannot be exercised")
	}
}
