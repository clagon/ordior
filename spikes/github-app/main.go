// Command github-app verifies GitHub App installation authentication with a disposable repository.
package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	apiURL       = "https://api.github.com"
	apiVersion   = "2022-11-28"
	appTokenEnv  = "ORDIOR_GITHUB_APP_TOKEN"
	gitHelperCmd = "__git-credential-helper"
)

type options struct {
	appID          int64
	installationID int64
	repository     string
	privateKeyPath string
	mode           string
	outsideRepo    string
	requestTimeout time.Duration
}

type tokenRequest struct {
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
}

type repository struct {
	FullName string `json:"full_name"`
}

type tokenResponse struct {
	Token        string            `json:"token"`
	ExpiresAt    time.Time         `json:"expires_at"`
	Permissions  map[string]string `json:"permissions"`
	Repositories []repository      `json:"repositories"`
}

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type jwtClaims struct {
	IssuedAt int64 `json:"iat"`
	Expires  int64 `json:"exp"`
	Issuer   int64 `json:"iss"`
}

var commandContext = context.Background()

func main() {
	if len(os.Args) > 1 && os.Args[1] == gitHelperCmd {
		if len(os.Args) < 3 || os.Args[2] != "get" {
			return
		}
		if err := gitCredentialHelper(os.Stdin, os.Stdout, os.Getenv(appTokenEnv), os.Getenv("ORDIOR_GITHUB_APP_REPOSITORY")); err != nil {
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "github-app:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	commandContext = ctx
	var opts options
	flag.Int64Var(&opts.appID, "app-id", 0, "GitHub App ID")
	flag.Int64Var(&opts.installationID, "installation-id", 0, "GitHub App installation ID")
	flag.StringVar(&opts.repository, "repository", "", "single allowed repository (owner/name)")
	flag.StringVar(&opts.privateKeyPath, "private-key", "", "path to the GitHub App PEM private key")
	flag.StringVar(&opts.mode, "mode", "write", "verification mode: write, readonly, or scope")
	flag.StringVar(&opts.outsideRepo, "outside-repository", "", "private repository not installed for this app (scope mode)")
	flag.DurationVar(&opts.requestTimeout, "request-timeout", 20*time.Second, "GitHub API request timeout")
	flag.Parse()
	if err := validateOptions(opts); err != nil {
		return err
	}

	key, err := readPrivateKey(opts.privateKeyPath)
	if err != nil {
		return err
	}
	permissions := permissionsForMode(opts.mode)
	request := tokenRequest{Repositories: []string{opts.repository}, Permissions: permissions}
	jwt, err := createJWT(opts.appID, key, time.Now())
	if err != nil {
		return err
	}
	token, err := createInstallationToken(opts.installationID, request, jwt, opts.requestTimeout)
	if err != nil {
		return err
	}
	if err := verifyToken(opts.repository, request, token, time.Now()); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "token: repository=%s expires_at=%s permissions=%s\n", opts.repository, token.ExpiresAt.UTC().Format(time.RFC3339), formatPermissions(token.Permissions))
	fmt.Fprintln(os.Stderr, "token: value omitted")

	switch opts.mode {
	case "write":
		return verifyWriteAccess(opts.repository, token.Token)
	case "readonly":
		return verifyReadOnlyAccess(opts.repository, token.Token)
	case "scope":
		return verifyRepositoryScope(opts.outsideRepo, token.Token, opts.requestTimeout)
	default:
		return errors.New("unsupported verification mode")
	}
}

func validateOptions(opts options) error {
	if opts.appID <= 0 || opts.installationID <= 0 {
		return errors.New("-app-id and -installation-id must be positive integers")
	}
	if opts.privateKeyPath == "" {
		return errors.New("-private-key is required")
	}
	if !validRepository(opts.repository) {
		return errors.New("-repository must be owner/name")
	}
	if opts.requestTimeout <= 0 {
		return errors.New("-request-timeout must be positive")
	}
	switch opts.mode {
	case "write", "readonly":
		if opts.outsideRepo != "" {
			return errors.New("-outside-repository is only valid with -mode scope")
		}
	case "scope":
		if !validRepository(opts.outsideRepo) || strings.EqualFold(opts.repository, opts.outsideRepo) {
			return errors.New("scope mode requires a different -outside-repository in owner/name form")
		}
	default:
		return errors.New("-mode must be write, readonly, or scope")
	}
	return nil
}

func validRepository(value string) bool {
	parts := strings.Split(value, "/")
	if len(parts) != 2 {
		return false
	}
	validPart := regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	return validPart.MatchString(parts[0]) && validPart.MatchString(parts[1])
}

func permissionsForMode(mode string) map[string]string {
	level := "write"
	if mode != "write" {
		level = "read"
	}
	return map[string]string{"contents": level, "issues": level, "pull_requests": level}
}

func readPrivateKey(path string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read private key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("private key file is not PEM encoded")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("private key must be an RSA PKCS#1 or PKCS#8 PEM key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key must use RSA")
	}
	return key, nil
}

func createJWT(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(jwtClaims{IssuedAt: now.Unix() - 60, Expires: now.Unix() + 9*60, Issuer: appID})
	if err != nil {
		return "", err
	}
	encode := base64.RawURLEncoding.EncodeToString
	unsigned := encode(header) + "." + encode(claims)
	hash := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
	if err != nil {
		return "", fmt.Errorf("sign app JWT: %w", err)
	}
	return unsigned + "." + encode(signature), nil
}

func createInstallationToken(installationID int64, request tokenRequest, jwt string, timeout time.Duration) (tokenResponse, error) {
	return createInstallationTokenAt(apiURL, installationID, request, jwt, &http.Client{Timeout: timeout})
}

func createInstallationTokenAt(endpoint string, installationID int64, request tokenRequest, jwt string, client httpDoer) (tokenResponse, error) {
	var result tokenResponse
	body, err := json.Marshal(request)
	if err != nil {
		return result, err
	}
	url := fmt.Sprintf("%s/app/installations/%d/access_tokens", endpoint, installationID)
	call, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	call.Header.Set("Accept", "application/vnd.github+json")
	call.Header.Set("Authorization", "Bearer "+jwt)
	call.Header.Set("Content-Type", "application/json")
	call.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := client.Do(call.WithContext(commandContext))
	if err != nil {
		return result, fmt.Errorf("request installation token: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return result, fmt.Errorf("read installation token response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return result, fmt.Errorf("installation token request failed with HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, fmt.Errorf("decode installation token response: %w", err)
	}
	if result.Token == "" || result.ExpiresAt.IsZero() {
		return result, errors.New("installation token response omitted token or expiry")
	}
	return result, nil
}

func verifyTokenScope(target string, request tokenRequest, response tokenResponse) error {
	if len(response.Repositories) != 1 || !strings.EqualFold(response.Repositories[0].FullName, target) {
		return fmt.Errorf("GitHub returned repositories outside the requested single-repository scope: %v", repositoryNames(response.Repositories))
	}
	if response.ExpiresAt.IsZero() {
		return errors.New("GitHub omitted the installation token expiry")
	}
	for name, level := range response.Permissions {
		if name == "metadata" && level == "read" {
			continue
		}
		requested, ok := request.Permissions[name]
		if !ok || requested != level {
			return fmt.Errorf("GitHub returned unexpected permission %s=%s", name, level)
		}
	}
	for name, level := range request.Permissions {
		if response.Permissions[name] != level {
			return fmt.Errorf("GitHub granted %s=%s, requested %s", name, response.Permissions[name], level)
		}
	}
	return nil
}

func verifyToken(target string, request tokenRequest, response tokenResponse, now time.Time) error {
	if err := verifyTokenScope(target, request, response); err != nil {
		return err
	}
	if !response.ExpiresAt.After(now) {
		return errors.New("GitHub returned an installation token that is already expired")
	}
	return nil
}

func repositoryNames(repositories []repository) []string {
	names := make([]string, 0, len(repositories))
	for _, item := range repositories {
		names = append(names, item.FullName)
	}
	return names
}

func formatPermissions(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	// Permission names are sorted to make run output stable.
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+values[key])
	}
	return strings.Join(parts, ",")
}

func verifyWriteAccess(repo, token string) error {
	workdir, err := os.MkdirTemp("", "ordior-github-app-")
	if err != nil {
		return fmt.Errorf("create temporary work directory: %w", err)
	}
	defer os.RemoveAll(workdir)
	cloneDir := filepath.Join(workdir, "repo")
	gitEnv := gitEnvironment(repo, token)
	if err := runGit(gitEnv, workdir, "clone", "--quiet", repositoryURL(repo), cloneDir); err != nil {
		return err
	}
	branch, err := uniqueBranchName()
	if err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "switch", "--create", branch); err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "config", "user.name", "Ordior verification"); err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "config", "user.email", "ordior-verification@users.noreply.github.com"); err != nil {
		return err
	}
	probe := filepath.Join(cloneDir, "ordior-auth-probe-"+branchSuffix(branch)+".txt")
	if err := os.WriteFile(probe, []byte("Temporary GitHub App verification artifact.\n"), 0o600); err != nil {
		return fmt.Errorf("write temporary verification file: %w", err)
	}
	if err := runGit(gitEnv, cloneDir, "add", filepath.Base(probe)); err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "commit", "--quiet", "-m", "chore: verify GitHub App access"); err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "push", "--set-upstream", "origin", branch); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "git: clone, fetch, and push succeeded; branch=%s\n", branch)

	ghEnv, cleanup, err := ghEnvironment(token, workdir)
	if err != nil {
		return err
	}
	defer cleanup()
	baseOutput, err := runGHCapture(ghEnv, "repo", "view", "--repo", repo, "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name")
	if err != nil {
		return err
	}
	baseBranch := strings.TrimSpace(string(baseOutput))
	if baseBranch == "" {
		return errors.New("gh did not return the repository default branch")
	}
	issueTitle := "Ordior GitHub App verification " + branchSuffix(branch)
	issueOutput, err := runGHCapture(ghEnv, "issue", "create", "--repo", repo, "--title", issueTitle, "--body", "Created by the Ordior GitHub App authentication verification. Close after review.")
	if err != nil {
		return err
	}
	issueURL := strings.TrimSpace(string(issueOutput))
	fmt.Fprintf(os.Stderr, "gh: issue created: %s\n", issueURL)
	prTitle := "Ordior GitHub App verification " + branchSuffix(branch)
	prOutput, err := runGHCapture(ghEnv, "pr", "create", "--draft", "--repo", repo, "--head", branch, "--base", baseBranch, "--title", prTitle, "--body", "Created by the Ordior GitHub App authentication verification. Close after review.")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "gh: draft PR created: %s\n", strings.TrimSpace(string(prOutput)))
	return nil
}

func verifyReadOnlyAccess(repo, token string) error {
	workdir, err := os.MkdirTemp("", "ordior-github-app-readonly-")
	if err != nil {
		return fmt.Errorf("create temporary work directory: %w", err)
	}
	defer os.RemoveAll(workdir)
	cloneDir := filepath.Join(workdir, "repo")
	gitEnv := gitEnvironment(repo, token)
	if err := runGit(gitEnv, workdir, "clone", "--quiet", repositoryURL(repo), cloneDir); err != nil {
		return err
	}
	branch, err := uniqueBranchName()
	if err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "switch", "--create", branch); err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "config", "user.name", "Ordior verification"); err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "config", "user.email", "ordior-verification@users.noreply.github.com"); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cloneDir, "ordior-readonly-probe.txt"), []byte("Temporary permission check.\n"), 0o600); err != nil {
		return fmt.Errorf("write temporary verification file: %w", err)
	}
	if err := runGit(gitEnv, cloneDir, "add", "ordior-readonly-probe.txt"); err != nil {
		return err
	}
	if err := runGit(gitEnv, cloneDir, "commit", "--quiet", "-m", "chore: verify read-only GitHub App access"); err != nil {
		return err
	}
	deniedPush, err := expectGitDenied(gitEnv, cloneDir, "push", "origin", branch)
	if err != nil {
		return err
	}
	var failures []error
	if deniedPush {
		fmt.Fprintln(os.Stderr, "readonly: git push was rejected")
	} else {
		failures = append(failures, fmt.Errorf("read-only token unexpectedly pushed test branch %s", branch))
	}

	ghEnv, cleanup, err := ghEnvironment(token, workdir)
	if err != nil {
		return err
	}
	defer cleanup()
	title := "Ordior read-only permission check " + branchSuffix(branch)
	denied, output, err := runGHWriteDenied(ghEnv, "issue", "create", "--repo", repo, "--title", title, "--body", "Permission check; this issue should not be created.")
	if err != nil {
		return err
	}
	if !denied {
		failures = append(failures, fmt.Errorf("read-only token unexpectedly created an issue: %s", strings.TrimSpace(string(output))))
	} else {
		fmt.Fprintln(os.Stderr, "readonly: gh issue create was rejected")
	}
	return errors.Join(failures...)
}

func verifyRepositoryScope(outsideRepo, token string, timeout time.Duration) error {
	request, err := http.NewRequest(http.MethodGet, apiURL+"/repos/"+outsideRepo, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := (&http.Client{Timeout: timeout}).Do(request.WithContext(commandContext))
	if err != nil {
		return fmt.Errorf("check out-of-scope repository: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read out-of-scope response: %w", err)
	}
	if !isOutOfScopeDenied(response.StatusCode, data) {
		return fmt.Errorf("installation token unexpectedly accessed outside repository %s", outsideRepo)
	}
	fmt.Fprintf(os.Stderr, "scope: access to %s was rejected (HTTP %d)\n", outsideRepo, response.StatusCode)
	return nil
}

func isOutOfScopeDenied(status int, body []byte) bool {
	message := strings.ToLower(string(body))
	return status == http.StatusNotFound && strings.Contains(message, "not found") ||
		status == http.StatusForbidden && strings.Contains(message, "resource not accessible by integration")
}

func runGit(env []string, dir string, args ...string) error {
	if err := runCommand(env, dir, "git", args...); err != nil {
		return fmt.Errorf("git %s failed: %w", args[0], err)
	}
	return nil
}

func expectGitDenied(env []string, dir string, args ...string) (bool, error) {
	_, stderr, err := captureCommandResult(env, dir, "git", args...)
	if err == nil {
		return false, nil
	}
	if !permissionDenied(stderr) {
		return false, fmt.Errorf("git %s failed without confirming an authorization rejection: %s", args[0], strings.TrimSpace(string(stderr)))
	}
	return true, nil
}

func runGHWriteDenied(env []string, args ...string) (bool, []byte, error) {
	stdout, stderr, err := captureCommandResult(env, "", "gh", args...)
	if err == nil {
		return false, stdout, nil
	}
	if !permissionDenied(stderr) {
		return false, nil, fmt.Errorf("gh %s failed without confirming an authorization rejection: %s", args[0], strings.TrimSpace(string(stderr)))
	}
	return true, nil, nil
}

func permissionDenied(output []byte) bool {
	text := strings.ToLower(string(output))
	for _, marker := range []string{"http 403", "http 404", "returned error: 403", "returned error: 404", "resource not accessible by integration", "write access to repository not granted", "permission denied"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func runGHCapture(env []string, args ...string) ([]byte, error) {
	return captureCommand(env, "", "gh", args...)
}

func runCommand(env []string, dir, name string, args ...string) error {
	cmd := exec.CommandContext(commandContext, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func captureCommand(env []string, dir, name string, args ...string) ([]byte, error) {
	stdout, stderr, err := captureCommandResult(env, dir, name, args...)
	if err != nil {
		if len(stderr) > 0 {
			fmt.Fprintln(os.Stderr, strings.TrimSpace(string(stderr)))
		}
		return stdout, err
	}
	if len(stderr) > 0 {
		fmt.Fprint(os.Stderr, string(stderr))
	}
	return stdout, nil
}

func captureCommandResult(env []string, dir, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(commandContext, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), stderr.Bytes(), err
	}
	return stdout.Bytes(), stderr.Bytes(), nil
}

func gitEnvironment(repo, token string) []string {
	executable, _ := os.Executable()
	helper := "!" + shellQuote(executable) + " " + gitHelperCmd
	env := cleanEnvironment()
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false", appTokenEnv+"="+token, "ORDIOR_GITHUB_APP_REPOSITORY="+repo)
	return append(env, "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=", "GIT_CONFIG_KEY_1=credential.helper", "GIT_CONFIG_VALUE_1="+helper)
}

func ghEnvironment(token, tempDir string) ([]string, func(), error) {
	configDir := filepath.Join(tempDir, "gh-config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create temporary gh config directory: %w", err)
	}
	env := cleanEnvironment()
	env = append(env, "GH_TOKEN="+token, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1", "GH_CONFIG_DIR="+configDir)
	return env, func() { _ = os.RemoveAll(configDir) }, nil
}

func cleanEnvironment() []string {
	blocked := map[string]bool{
		"GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_ENTERPRISE_TOKEN": true, "GITHUB_ENTERPRISE_TOKEN": true,
		"GH_CONFIG_DIR": true, "GH_HOST": true, "GH_REPO": true, "GIT_ASKPASS": true, "GIT_TERMINAL_PROMPT": true,
		"GIT_CONFIG_NOSYSTEM": true, "GIT_CONFIG_GLOBAL": true, "GIT_CONFIG_COUNT": true,
		"GIT_CONFIG_KEY_0": true, "GIT_CONFIG_KEY_1": true, "GIT_CONFIG_VALUE_0": true, "GIT_CONFIG_VALUE_1": true,
		appTokenEnv: true,
	}
	var env []string
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if !blocked[key] && !strings.HasPrefix(key, "GIT_CONFIG_KEY_") && !strings.HasPrefix(key, "GIT_CONFIG_VALUE_") {
			env = append(env, item)
		}
	}
	return env
}

func gitCredentialHelper(input io.Reader, output io.Writer, token, target string) error {
	if token == "" {
		return errors.New("missing in-memory GitHub token")
	}
	data, err := io.ReadAll(input)
	if err != nil {
		return err
	}
	fields := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			fields[key] = value
		}
	}
	if fields["protocol"] != "https" || fields["host"] != "github.com" {
		return errors.New("refusing Git credentials outside https://github.com")
	}
	if fields["path"] == "" {
		return errors.New("refusing Git credentials without a repository path")
	}
	if err := verifyHelperTarget(fields["path"], target); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "username=x-access-token\npassword=%s\n\n", token)
	return err
}

func verifyHelperTarget(path, target string) error {
	path = strings.TrimSuffix(strings.TrimPrefix(path, "/"), ".git")
	target = strings.TrimSuffix(target, ".git")
	if target == "" || !strings.EqualFold(path, target) {
		return errors.New("refusing Git credentials outside the requested repository")
	}
	return nil
}

func repositoryURL(repo string) string {
	return "https://github.com/" + repo + ".git"
}

func uniqueBranchName() (string, error) {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("generate test branch suffix: %w", err)
	}
	return "ordior-auth-check-" + time.Now().UTC().Format("20060102t150405") + "-" + fmt.Sprintf("%x", suffix[:]), nil
}

func branchSuffix(branch string) string {
	return strings.TrimPrefix(branch, "ordior-auth-check-")
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func parseJWTClaims(jwt string) (jwtClaims, error) {
	var claims jwtClaims
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return claims, errors.New("malformed JWT")
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims, err
	}
	err = json.Unmarshal(data, &claims)
	return claims, err
}
