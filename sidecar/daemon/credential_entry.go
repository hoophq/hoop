package daemon

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

// The per-source checks a pool entry passes on the control plane, where the
// sources themselves are not linked, and again in the source at login. Each
// reads the entry and the block alone: no file, no network.

// ValidateSecretFilesEntry checks a secret_files entry. A user is optional
// here: an http lane may hold a bearer alone, and the lane validator
// requires one on a database lane. dir is the block's directory, cleaned.
func ValidateSecretFilesEntry(dir string, e CredentialEntry) error {
	if err := secretFilesShape(e); err != nil {
		return err
	}
	if e.User != "" && e.UserFile != "" {
		return errors.New("user and user_file both name the user; keep one")
	}
	for _, f := range []string{e.PasswordFile, e.UserFile, e.ValueFile} {
		if f == "" {
			continue
		}
		if _, err := ResolveSecretFile(dir, f); err != nil {
			return err
		}
	}
	return nil
}

// secretFilesShape checks which file of a secret_files entry holds the
// secret: password_file for a login, value_file for a header value.
func secretFilesShape(e CredentialEntry) error {
	switch {
	case e.PasswordFile == "" && e.ValueFile == "":
		return errors.New("password_file is required, or value_file for a header value")
	case e.PasswordFile != "" && e.ValueFile != "":
		return errors.New("password_file and value_file both name the secret; keep one")
	case e.ValueFile != "" && (e.User != "" || e.UserFile != ""):
		return errors.New("value_file is written into a header as it is; user and user_file do not apply")
	}

	return nil
}

// ResolveSecretFile places a file under the secret_files directory. A
// relative path joins it; an absolute one has to already be inside, so a
// pool entry cannot read a file the block did not put in reach.
func ResolveSecretFile(dir, file string) (string, error) {
	var full string
	if filepath.IsAbs(file) {
		full = filepath.Clean(file)
	} else {
		full = filepath.Join(dir, file)
	}
	rel, err := filepath.Rel(dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside credentials.secret_files.dir %s", file, dir)
	}
	return full, nil
}

// ValidateGCPImpersonationEntry checks a gcp_impersonation entry.
func ValidateGCPImpersonationEntry(e CredentialEntry) error {
	if e.ServiceAccount == "" {
		return errors.New("service_account is required")
	}
	if !strings.Contains(e.ServiceAccount, "@") {
		return fmt.Errorf("service_account %q is not an email", e.ServiceAccount)
	}
	return nil
}

// ValidateX509Entry checks an x509 entry.
func ValidateX509Entry(e CredentialEntry) error {
	if e.CertFile == "" || e.KeyFile == "" {
		return errors.New("cert_file and key_file are required")
	}
	return nil
}

// The vault block's login methods.
const (
	VaultAuthKubernetes = "kubernetes"
	VaultAuthTokenFile  = "token_file"
)

// ValidateVaultEntry checks a vault entry.
func ValidateVaultEntry(e CredentialEntry) error {
	if e.Path == "" {
		return errors.New("path is required: the Vault API path to read")
	}
	if strings.HasPrefix(e.Path, "/") || strings.HasPrefix(e.Path, "v1/") {
		return fmt.Errorf("path %q is relative to the API root; write secret/data/<name>, not /v1/...", e.Path)
	}
	if VaultIsDynamic(e.Path) && (e.User != "" || e.UserKey != "" || e.PasswordKey != "" || e.ValueKey != "") {
		return errors.New("a database engine path names its own user and password; user, user_key, password_key and value_key are KV settings")
	}
	if e.ValueKey != "" && (e.User != "" || e.UserKey != "" || e.PasswordKey != "") {
		return errors.New("value_key is written into a header as it is; user, user_key and password_key do not apply")
	}
	return nil
}

// VaultIsDynamic reports a database engine path, <mount>/creds/<role> with
// no data segment before creds. A KV v1 path ending creds/<name> also matches.
func VaultIsDynamic(path string) bool {
	segments := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })

	n := len(segments)
	if n < 3 || segments[n-2] != "creds" {
		return false
	}

	return !slices.Contains(segments[:n-2], "data")
}

// ValidateGCPSecretManagerEntry checks a gcp_secret_manager entry.
func ValidateGCPSecretManagerEntry(e CredentialEntry) error {
	if e.Secret == "" {
		return errors.New("secret is required: projects/<project>/secrets/<name>/versions/<version>")
	}
	parts := strings.Split(e.Secret, "/")
	if len(parts) != 6 || parts[0] != "projects" || parts[2] != "secrets" || parts[4] != "versions" || parts[1] == "" || parts[3] == "" || parts[5] == "" {
		return fmt.Errorf("secret %q is not projects/<project>/secrets/<name>/versions/<version>", e.Secret)
	}
	if e.ValueKey != "" && e.User != "" {
		return errors.New("value_key is written into a header as it is; user does not apply")
	}
	return nil
}

// ValidateCommandEntry checks a command entry. The program is a file name
// alone: the sidecar host names its directory (CommandDirEnv), and an entry
// that named a path would pick a program the host did not put in reach.
func ValidateCommandEntry(e CredentialEntry) error {
	if len(e.Command) == 0 {
		return errors.New("command is required: the program, then its arguments")
	}

	program := e.Command[0]

	switch {
	case program == "" || program == "." || program == ".." || strings.ContainsAny(program, `/\`):
		return fmt.Errorf("command names the program %q; write a file name with no directory: the sidecar host names the directory in %s",
			program, CommandDirEnv)
	case IsPerPerson(program):
		return fmt.Errorf("command names the program %q; %s is replaced in the arguments only", program, PersonPlaceholder)
	}

	if e.Header != "" && e.User != "" {
		return errors.New("the output of the program is written into a header as it is; user does not apply")
	}

	return nil
}

// The address schemes of the envoy_sds block.
const (
	EnvoySDSUnixScheme = "unix://"
	EnvoySDSTCPScheme  = "tcp://"
)

// Validate checks the envoy_sds block's own fields. An empty address is
// valid: every entry may name a path.
func (s *EnvoySDSSourceConfig) Validate() []string {
	if s.Address == "" {
		return nil
	}

	if rest, ok := strings.CutPrefix(s.Address, EnvoySDSUnixScheme); ok {
		if !strings.HasPrefix(rest, "/") {
			return []string{fmt.Sprintf("address %q: a unix address is unix:///<absolute path>", s.Address)}
		}

		return nil
	}

	if rest, ok := strings.CutPrefix(s.Address, EnvoySDSTCPScheme); ok {
		host, port, err := net.SplitHostPort(rest)
		if err != nil || host == "" || port == "" {
			return []string{fmt.Sprintf("address %q: a tcp address is tcp://<host>:<port>", s.Address)}
		}

		return nil
	}

	return []string{fmt.Sprintf("address %q is not unix:///<path> or tcp://<host>:<port>", s.Address)}
}

// ValidateEnvoySDSEntry checks an envoy_sds entry. A nil block is reported
// by the caller, which names the missing credentials.envoy_sds block.
func ValidateEnvoySDSEntry(block *EnvoySDSSourceConfig, e CredentialEntry) error {
	if e.Secret == "" {
		return errors.New("secret is required: the name of the SDS secret")
	}

	if e.Path != "" {
		switch strings.ToLower(filepath.Ext(e.Path)) {
		case ".yaml", ".yml", ".json":
		default:
			return fmt.Errorf("path %q is not a .yaml, .yml or .json file", e.Path)
		}
	}

	if e.Path == "" && block != nil && block.Address == "" {
		return errors.New("path is required, or credentials.envoy_sds.address: where the secret is read from")
	}

	writesHeader := e.Header != "" || e.ValueKey != ""
	namesLogin := e.User != "" || e.UserKey != "" || e.PasswordKey != ""

	if writesHeader && namesLogin {
		return errors.New("the secret is written into a header as it is; user, user_key and password_key do not apply")
	}

	if e.User != "" && e.UserKey != "" {
		return errors.New("user and user_key both name the user; keep one")
	}

	return nil
}

// Validate checks the vault block's own fields.
func (v *VaultSourceConfig) Validate() []string {
	var problems []string
	if v.Addr == "" {
		problems = append(problems, "addr is required")
	} else if u, err := url.Parse(v.Addr); err != nil || u.Scheme != "https" || u.Host == "" {
		problems = append(problems, fmt.Sprintf("addr %q is not an https URL", v.Addr))
	}
	switch v.Auth.Type {
	case VaultAuthKubernetes:
		if v.Auth.Role == "" {
			problems = append(problems, "auth.role is required with the kubernetes method")
		}
	case VaultAuthTokenFile:
		if v.Auth.TokenFile == "" {
			problems = append(problems, "auth.token_file is required with the token_file method")
		}
		if v.Auth.Role != "" || v.Auth.Mount != "" {
			problems = append(problems, "auth.role and auth.mount are kubernetes settings, not token_file ones")
		}
	case "":
		problems = append(problems, "auth.type is required: kubernetes or token_file")
	default:
		problems = append(problems, fmt.Sprintf("auth.type %q is not kubernetes or token_file", v.Auth.Type))
	}
	return problems
}
