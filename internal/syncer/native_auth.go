package syncer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/northhalf/git-auto-sync/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Credentials holds authentication secrets resolved for a Git or Git LFS remote. Values must
// never be written to logs or command errors.
type Credentials struct {
	Type          string `json:"type"` // "https", "ssh", or ""
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	PrivateKeyPEM string `json:"privateKeyPEM,omitempty"`
	Passphrase    string `json:"passphrase,omitempty"`
}

// CredentialProvider supplies credentials for a remote URL on platforms without external
// credential helpers (for example, Android Keystore-backed storage).
type CredentialProvider interface {
	GetCredentials(remoteURL string) (Credentials, error)
}

var knownHostsMu sync.Mutex

// @description    Returns true when rawURL uses HTTP or HTTPS transport.
//
// @param           rawURL  "remote URL to inspect"
//
// @return          bool    "true for http:// or https:// URLs"
func isHTTPURL(rawURL string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// @description    Parses SSH and SCP-style Git remote URLs into user, host:port, and repository path.
//
// @param           rawURL    "Git remote URL (ssh://... or git@host:repo.git)"
//
// @return          user      string  "SSH username, defaulting to git"
//
// @return          hostPort  string  "host:port dial target, defaulting to port 22"
//
// @return          repoPath  string  "remote repository path passed to git-lfs-authenticate"
//
// @return          ok        bool    "true when rawURL is an SSH remote"
func parseSSHRemote(rawURL string) (sshUser, hostPort, repoPath string, ok bool) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || isHTTPURL(trimmed) || strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		return "", "", "", false
	}

	if strings.HasPrefix(strings.ToLower(trimmed), "ssh://") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			return "", "", "", false
		}
		sshUser = "git"
		if u.User != nil && u.User.Username() != "" {
			sshUser = u.User.Username()
		}
		host := u.Hostname()
		port := u.Port()
		if port == "" {
			port = "22"
		}
		repoPath = strings.TrimPrefix(u.Path, "/")
		return sshUser, host + ":" + port, repoPath, true
	}

	// Reject scheme URLs (other than ssh:// handled above) and Windows drive paths (C:\...).
	if strings.Contains(trimmed, "://") {
		return "", "", "", false
	}
	colon := strings.IndexByte(trimmed, ':')
	if colon <= 1 {
		return "", "", "", false
	}
	hostPart := trimmed[:colon]
	if strings.ContainsAny(hostPart, `/\`) {
		return "", "", "", false
	}

	sshUser = "git"
	host := hostPart
	if at := strings.IndexByte(hostPart, '@'); at >= 0 {
		if at > 0 {
			sshUser = hostPart[:at]
		}
		host = hostPart[at+1:]
	}
	if host == "" {
		return "", "", "", false
	}
	return sshUser, host + ":22", trimmed[colon+1:], true
}

// @description    Resolves the primary URL configured for remoteName.
//
// @param           repo        "opened Git repository"
//
// @param           remoteName  "name of the Git remote (for example, origin)"
//
// @return          string      "configured remote URL"
//
// @return          error       "nil on success, or an error when the remote or URL is missing"
func resolveRemoteURL(repo *git.Repository, remoteName string) (string, error) {
	rem, err := repo.Remote(remoteName)
	if err != nil {
		return "", err
	}
	cfg := rem.Config()
	if cfg == nil || len(cfg.URLs) == 0 || cfg.URLs[0] == "" {
		return "", fmt.Errorf("remote %q has no URLs configured", remoteName)
	}
	return cfg.URLs[0], nil
}

// @description    Resolves authentication credentials for a remote URL from provider, env, and home files.
//
// @param           remoteURL   "target Git remote URL"
//
// @param           repoConfig  "repository configuration carrying explicit environment overrides"
//
// @param           provider    "optional dynamic credential provider; checked first when non-nil"
//
// @return          Credentials "resolved credentials, possibly empty for unauthenticated remotes"
//
// @return          error       "nil on success, or a provider/key-read error"
func resolveCredentials(remoteURL string, repoConfig config.RepoConfig, provider CredentialProvider) (Credentials, error) {
	if provider != nil {
		creds, err := provider.GetCredentials(remoteURL)
		if err != nil {
			return Credentials{}, err
		}
		if creds.Type != "" || creds.Password != "" || creds.PrivateKeyPEM != "" || creds.Username != "" {
			return creds, nil
		}
	}

	envMap := mergeRepoEnv(repoConfig)

	if isHTTPURL(remoteURL) {
		userName := firstNonEmpty(envMap["GIT_AUTO_SYNC_HTTP_USER"], envMap["GIT_USERNAME"])
		pass := firstNonEmpty(envMap["GIT_AUTO_SYNC_HTTP_TOKEN"], envMap["GIT_PASSWORD"])
		if userName != "" || pass != "" {
			if userName == "" {
				userName = "x-access-token"
			}
			return Credentials{
				Type:     "https",
				Username: userName,
				Password: pass,
			}, nil
		}

		if creds, ok := readGitCredentialsFile(remoteURL, envMap); ok {
			return creds, nil
		}
		return Credentials{}, nil
	}

	if _, _, _, isSSH := parseSSHRemote(remoteURL); isSSH {
		if keyPath := envMap["GIT_AUTO_SYNC_SSH_KEY_PATH"]; keyPath != "" {
			pemBytes, err := os.ReadFile(keyPath)
			if err != nil {
				return Credentials{}, fmt.Errorf("read ssh key: %w", err)
			}
			return Credentials{
				Type:          "ssh",
				PrivateKeyPEM: string(pemBytes),
				Passphrase:    envMap["GIT_AUTO_SYNC_SSH_PASSPHRASE"],
			}, nil
		}

		home := resolveHomeDir(envMap)
		if home != "" {
			for _, name := range []string{"id_ed25519", "id_rsa", "id_ecdsa"} {
				p := filepath.Join(home, ".ssh", name)
				if pemBytes, err := os.ReadFile(p); err == nil {
					return Credentials{
						Type:          "ssh",
						PrivateKeyPEM: string(pemBytes),
						Passphrase:    envMap["GIT_AUTO_SYNC_SSH_PASSPHRASE"],
					}, nil
				}
			}
		}
	}

	return Credentials{}, nil
}

// @description    Reads HTTPS credentials from ~/.git-credentials matching remoteURL's scheme and host.
//
// @param           remoteURL  "target HTTP or HTTPS remote URL"
//
// @param           envMap     "merged process and repository environment map"
//
// @return          Credentials "matched HTTPS username and password"
//
// @return          bool        "true when a matching credential entry was found"
func readGitCredentialsFile(remoteURL string, envMap map[string]string) (Credentials, bool) {
	parsedTarget, err := url.Parse(remoteURL)
	if err != nil || parsedTarget.Host == "" {
		return Credentials{}, false
	}

	home := resolveHomeDir(envMap)
	if home == "" {
		return Credentials{}, false
	}

	f, err := os.Open(filepath.Join(home, ".git-credentials"))
	if err != nil {
		return Credentials{}, false
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		entry, err := url.Parse(line)
		if err != nil || entry.User == nil {
			continue
		}
		if strings.EqualFold(entry.Scheme, parsedTarget.Scheme) && strings.EqualFold(entry.Host, parsedTarget.Host) {
			pw, _ := entry.User.Password()
			return Credentials{
				Type:     "https",
				Username: entry.User.Username(),
				Password: pw,
			}, true
		}
	}
	return Credentials{}, false
}

// @description    Resolves go-git transport.AuthMethod and raw Credentials for a remote URL.
//
// @param           remoteURL       "Git remote URL"
//
// @param           repoConfig      "repository configuration carrying explicit environment overrides"
//
// @param           provider        "optional dynamic credential provider"
//
// @param           knownHostsPath  "optional SSH known_hosts path used for TOFU verification"
//
// @return          transport.AuthMethod  "go-git auth method, or nil when unauthenticated"
//
// @return          *Credentials          "resolved secret credentials for auxiliary protocols such as Git LFS"
//
// @return          error                 "nil on success, or an error resolving or parsing credentials"
func resolveTransportAuth(
	remoteURL string,
	repoConfig config.RepoConfig,
	provider CredentialProvider,
	knownHostsPath string,
) (transport.AuthMethod, *Credentials, error) {
	creds, err := resolveCredentials(remoteURL, repoConfig, provider)
	if err != nil {
		return nil, nil, err
	}

	envMap := mergeRepoEnv(repoConfig)
	if knownHostsPath == "" {
		if home := resolveHomeDir(envMap); home != "" {
			knownHostsPath = filepath.Join(home, ".ssh", "known_hosts")
		}
	}
	strictHostKey := strings.EqualFold(envMap["GIT_AUTO_SYNC_STRICT_HOST_KEY"], "true")

	if isHTTPURL(remoteURL) {
		if creds.Username == "" && creds.Password == "" {
			return nil, &creds, nil
		}
		userName := creds.Username
		if userName == "" {
			userName = "x-access-token"
		}
		return &githttp.BasicAuth{
			Username: userName,
			Password: creds.Password,
		}, &creds, nil
	}

	if sshUser, _, _, ok := parseSSHRemote(remoteURL); ok {
		if creds.PrivateKeyPEM == "" {
			return nil, &creds, errors.New("no SSH private key configured for remote")
		}
		signer, err := parseSSHPrivateKey(creds.PrivateKeyPEM, creds.Passphrase)
		if err != nil {
			return nil, nil, err
		}
		if creds.Username != "" {
			sshUser = creds.Username
		}
		hkcb := tofuHostKeyCallback(knownHostsPath, strictHostKey)
		auth := &gitssh.PublicKeys{
			User:   sshUser,
			Signer: signer,
			HostKeyCallbackHelper: gitssh.HostKeyCallbackHelper{
				HostKeyCallback: hkcb,
			},
		}
		return auth, &creds, nil
	}

	return nil, &creds, nil
}

// @description    Parses a PEM-encoded SSH private key with an optional passphrase.
//
// @param           pemData     "PEM private key contents"
//
// @param           passphrase  "optional decryption passphrase"
//
// @return          ssh.Signer  "parsed SSH signer"
//
// @return          error       "nil on success, or a key parse error"
func parseSSHPrivateKey(pemData, passphrase string) (ssh.Signer, error) {
	if passphrase != "" {
		return ssh.ParsePrivateKeyWithPassphrase([]byte(pemData), []byte(passphrase))
	}
	return ssh.ParsePrivateKey([]byte(pemData))
}

// @description    Builds a trust-on-first-use SSH host key callback backed by knownHostsPath.
//
// tofuHostKeyCallback checks knownHostsPath if it exists. Known mismatched keys always fail.
// Unknown hosts fail when strict is true, and otherwise are recorded into knownHostsPath so later
// connections verify the host identity strictly.
//
// @param           knownHostsPath  "filesystem path to the known_hosts file, or empty for in-memory TOFU"
//
// @param           strict          "when true, reject unknown hosts instead of recording them"
//
// @return          ssh.HostKeyCallback  "host key callback for SSH client configuration"
func tofuHostKeyCallback(knownHostsPath string, strict bool) ssh.HostKeyCallback {
	return func(hostname string, remoteAddr net.Addr, key ssh.PublicKey) error {
		knownHostsMu.Lock()
		defer knownHostsMu.Unlock()

		if knownHostsPath != "" {
			if _, err := os.Stat(knownHostsPath); err == nil {
				cb, err := knownhosts.New(knownHostsPath)
				if err != nil {
					return err
				}
				err = cb(hostname, remoteAddr, key)
				if err == nil {
					return nil
				}
				var keyErr *knownhosts.KeyError
				if !errors.As(err, &keyErr) {
					return err
				}
				if len(keyErr.Want) > 0 {
					return err
				}
			}
		}

		if strict {
			return fmt.Errorf("unknown SSH host key for %s", hostname)
		}

		if knownHostsPath != "" {
			if err := os.MkdirAll(filepath.Dir(knownHostsPath), 0o700); err != nil {
				return err
			}
			line := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key) + "\n"
			f, err := os.OpenFile(knownHostsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, writeErr := f.WriteString(line)
			closeErr := f.Close()
			if writeErr != nil {
				return writeErr
			}
			if closeErr != nil {
				return closeErr
			}
		}
		return nil
	}
}

type lfsSSHAuthResponse struct {
	Href   string            `json:"href"`
	Header map[string]string `json:"header"`
}

const lfsSSHAuthTimeout = 30 * time.Second

// @description    Executes git-lfs-authenticate over SSH to obtain a temporary LFS endpoint and auth headers.
//
// @param           ctx             "context bounding the SSH dial, handshake, and command execution"
//
// @param           remoteURL       "SSH remote URL"
//
// @param           creds           "SSH credentials containing the private key"
//
// @param           knownHostsPath  "SSH known_hosts path"
//
// @param           strict          "when true, reject unknown SSH host keys"
//
// @param           operation       "LFS operation name: upload or download"
//
// @return          string             "HTTPS LFS endpoint URL returned by the server"
//
// @return          map[string]string  "HTTP authorization headers returned by the server"
//
// @return          error              "nil on success, or an SSH, command, or JSON decode error"
func lfsAuthenticateSSH(
	ctx context.Context,
	remoteURL string,
	creds *Credentials,
	knownHostsPath string,
	strict bool,
	operation string,
) (string, map[string]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, lfsSSHAuthTimeout)
		defer cancel()
	}

	sshUser, hostPort, repoPath, ok := parseSSHRemote(remoteURL)
	if !ok {
		return "", nil, errors.New("not an SSH remote URL")
	}
	if creds == nil || creds.PrivateKeyPEM == "" {
		return "", nil, errors.New("no SSH private key available for git-lfs-authenticate")
	}
	if creds.Username != "" {
		sshUser = creds.Username
	}
	signer, err := parseSSHPrivateKey(creds.PrivateKeyPEM, creds.Passphrase)
	if err != nil {
		return "", nil, err
	}

	clientCfg := &ssh.ClientConfig{
		User:            sshUser,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: tofuHostKeyCallback(knownHostsPath, strict),
		Timeout:         lfsSSHAuthTimeout,
	}

	dialer := &net.Dialer{Timeout: lfsSSHAuthTimeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return "", nil, fmt.Errorf("ssh dial for LFS authenticate: %w", err)
	}
	if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
		_ = rawConn.SetDeadline(deadline)
	}
	stopCancel := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	defer stopCancel()

	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, hostPort, clientCfg)
	if err != nil {
		_ = rawConn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", nil, fmt.Errorf("ssh dial for LFS authenticate: %w", ctxErr)
		}
		return "", nil, fmt.Errorf("ssh dial for LFS authenticate: %w", err)
	}
	conn := ssh.NewClient(sshConn, chans, reqs)
	defer func() { _ = conn.Close() }()

	session, err := conn.NewSession()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", nil, fmt.Errorf("ssh session for LFS authenticate: %w", ctxErr)
		}
		return "", nil, fmt.Errorf("ssh session for LFS authenticate: %w", err)
	}
	defer func() { _ = session.Close() }()

	var stdout, stderr bytes.Buffer
	session.Stdout = &stdout
	session.Stderr = &stderr
	cmd := fmt.Sprintf("git-lfs-authenticate %s %s", shellQuoteSingle(repoPath), operation)
	if err := session.Run(cmd); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", nil, fmt.Errorf("git-lfs-authenticate canceled: %w", ctxErr)
		}
		return "", nil, fmt.Errorf("git-lfs-authenticate failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	var resp lfsSSHAuthResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("decode git-lfs-authenticate response: %w", err)
	}
	if resp.Href == "" {
		return "", nil, errors.New("git-lfs-authenticate returned an empty href")
	}
	return strings.TrimRight(resp.Href, "/"), resp.Header, nil
}

// @description    Quotes a path argument safely with POSIX single quotes for SSH command invocation.
//
// @param           s       "raw argument text"
//
// @return          string  "single-quoted POSIX shell literal"
func shellQuoteSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// @description    Merges parent environment variables with repository-scoped Env overrides.
//
// @param           repoConfig         "repository configuration carrying explicit environment entries"
//
// @return          map[string]string  "merged environment key-value map"
func mergeRepoEnv(repoConfig config.RepoConfig) map[string]string {
	env := envMapFromSlice(os.Environ())
	for k, v := range envMapFromSlice(repoConfig.Env) {
		env[k] = v
	}
	return env
}

// @description    Resolves the effective home directory from envMap or user defaults.
//
// @param           envMap  "merged environment map"
//
// @return          string  "resolved home directory path, or empty when unavailable"
func resolveHomeDir(envMap map[string]string) string {
	if h := firstNonEmpty(envMap["HOME"], envMap["USERPROFILE"]); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

// @description    Returns the first non-empty string in values.
//
// @param           values  "candidate strings checked in order"
//
// @return          string  "first non-empty candidate, or empty string"
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
