package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func verifyWriteAccess(repo, token string) error {
	workdir, err := os.MkdirTemp("", "ordior-github-app-")
	if err != nil {
		return fmt.Errorf("create temporary work directory: %w", err)
	}
	defer os.RemoveAll(workdir)
	probe, err := prepareGitProbe(repo, token, workdir, "ordior-auth-probe", "chore: verify GitHub App access")
	if err != nil {
		return err
	}
	if err := runGit(probe.environment, probe.directory, "push", "--set-upstream", "origin", probe.branch); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "git: clone, fetch, and push succeeded; branch=%s\n", probe.branch)

	ghEnv, cleanup, err := ghEnvironment(token, workdir)
	if err != nil {
		return err
	}
	defer cleanup()
	baseBranch, err := repositoryDefaultBranch(ghEnv, workdir, repo)
	if err != nil {
		return err
	}
	issueTitle := "Ordior GitHub App verification " + branchSuffix(probe.branch)
	issueOutput, err := runGHCapture(ghEnv, workdir, "issue", "create", "--repo", repo, "--title", issueTitle, "--body", "Created by the Ordior GitHub App authentication verification. Close after review.")
	if err != nil {
		return err
	}
	issueURL := strings.TrimSpace(string(issueOutput))
	fmt.Fprintf(os.Stderr, "gh: issue created: %s\n", issueURL)
	prTitle := "Ordior GitHub App verification " + branchSuffix(probe.branch)
	prOutput, err := runGHCapture(ghEnv, workdir, "pr", "create", "--draft", "--repo", repo, "--head", probe.branch, "--base", baseBranch, "--title", prTitle, "--body", "Created by the Ordior GitHub App authentication verification. Close after review.")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "gh: draft PR created: %s\n", strings.TrimSpace(string(prOutput)))
	return nil
}

func verifyProtectedBranchPush(repo, protectedBranch, token string) error {
	if !validProtectedBranch(protectedBranch) {
		return errors.New("protected-push target must match ordior-guard-*")
	}
	workdir, err := os.MkdirTemp("", "ordior-github-app-protected-push-")
	if err != nil {
		return fmt.Errorf("create temporary work directory: %w", err)
	}
	defer os.RemoveAll(workdir)
	ghEnv, cleanup, err := ghEnvironment(token, workdir)
	if err != nil {
		return err
	}
	defer cleanup()
	defaultBranch, err := repositoryDefaultBranch(ghEnv, workdir, repo)
	if err != nil {
		return err
	}
	if protectedBranch == defaultBranch {
		return errors.New("protected-push target must not be the repository default branch")
	}
	probe, err := prepareGitProbeFromBranch(repo, token, workdir, protectedBranch, "ordior-protected-push-probe", "chore: verify protected branch push denial")
	if err != nil {
		return err
	}
	denied, err := expectGitProtectedBranchDenied(probe.environment, probe.directory, "push", "origin", "HEAD:refs/heads/"+protectedBranch)
	if err != nil {
		return err
	}
	if !denied {
		return fmt.Errorf("GitHub accepted a direct push to protected test branch %s", protectedBranch)
	}
	fmt.Fprintf(os.Stderr, "protected-push: direct push rejected for branch=%s\n", protectedBranch)
	return nil
}

func verifyReadOnlyAccess(repo, token string) error {
	workdir, err := os.MkdirTemp("", "ordior-github-app-readonly-")
	if err != nil {
		return fmt.Errorf("create temporary work directory: %w", err)
	}
	defer os.RemoveAll(workdir)
	probe, err := prepareGitProbe(repo, token, workdir, "ordior-readonly-probe", "chore: verify read-only GitHub App access")
	if err != nil {
		return err
	}
	deniedPush, err := expectGitDenied(probe.environment, probe.directory, "push", "origin", probe.branch)
	if err != nil {
		return err
	}
	var failures []error
	if deniedPush {
		fmt.Fprintln(os.Stderr, "readonly: git push was rejected")
	} else {
		failures = append(failures, fmt.Errorf("read-only token unexpectedly pushed test branch %s", probe.branch))
	}

	ghEnv, cleanup, err := ghEnvironment(token, workdir)
	if err != nil {
		return err
	}
	defer cleanup()
	title := "Ordior read-only permission check " + branchSuffix(probe.branch)
	denied, output, err := runGHWriteDenied(ghEnv, workdir, "issue", "create", "--repo", repo, "--title", title, "--body", "Permission check; this issue should not be created.")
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

type gitProbe struct {
	directory   string
	branch      string
	environment []string
}

func prepareGitProbe(repo, token, workdir, filename, message string) (gitProbe, error) {
	return prepareGitProbeFromBranch(repo, token, workdir, "", filename, message)
}

func prepareGitProbeFromBranch(repo, token, workdir, baseBranch, filename, message string) (gitProbe, error) {
	probe := gitProbe{directory: filepath.Join(workdir, "repo"), environment: gitEnvironment(repo, token, workdir)}
	if err := runGit(probe.environment, workdir, "clone", "--quiet", repositoryURL(repo), probe.directory); err != nil {
		return gitProbe{}, err
	}
	fetchArgs := []string{"fetch", "origin"}
	if baseBranch != "" {
		fetchArgs = append(fetchArgs, "refs/heads/"+baseBranch+":refs/remotes/origin/"+baseBranch)
	}
	if err := runGit(probe.environment, probe.directory, fetchArgs...); err != nil {
		return gitProbe{}, err
	}
	branch, err := uniqueBranchName()
	if err != nil {
		return gitProbe{}, err
	}
	probe.branch = branch
	if err := runGit(probe.environment, probe.directory, gitProbeSwitchArgs(branch, baseBranch)...); err != nil {
		return gitProbe{}, err
	}
	if err := runGit(probe.environment, probe.directory, "config", "user.name", "Ordior verification"); err != nil {
		return gitProbe{}, err
	}
	if err := runGit(probe.environment, probe.directory, "config", "user.email", "ordior-verification@users.noreply.github.com"); err != nil {
		return gitProbe{}, err
	}
	path := filepath.Join(probe.directory, filename+"-"+branchSuffix(branch)+".txt")
	if err := os.WriteFile(path, []byte("Temporary GitHub App verification artifact.\n"), 0o600); err != nil {
		return gitProbe{}, fmt.Errorf("write temporary verification file: %w", err)
	}
	if err := runGit(probe.environment, probe.directory, "add", filepath.Base(path)); err != nil {
		return gitProbe{}, err
	}
	if err := runGit(probe.environment, probe.directory, "commit", "--quiet", "-m", message); err != nil {
		return gitProbe{}, err
	}
	return probe, nil
}

func gitProbeSwitchArgs(branch, baseBranch string) []string {
	args := []string{"switch", "--create", branch}
	if baseBranch != "" {
		args = append(args, "--track", "origin/"+baseBranch)
	}
	return args
}

func verifyRepositoryScope(targetRepo, outsideRepo, token string, timeout time.Duration) error {
	return verifyRepositoryScopeWithClient(targetRepo, outsideRepo, token, githubClient(timeout))
}

func verifyRepositoryScopeWithClient(targetRepo, outsideRepo, token string, client httpDoer) error {
	targetStatus, err := repositoryStatus(client, token, targetRepo)
	if err != nil {
		return fmt.Errorf("check target repository access: %w", err)
	}
	if targetStatus != http.StatusOK {
		return fmt.Errorf("installation token could not read its target repository (HTTP %d)", targetStatus)
	}
	outsideStatus, err := repositoryStatus(client, token, outsideRepo)
	if err != nil {
		return fmt.Errorf("check out-of-scope repository access: %w", err)
	}
	if !isOutOfScopeDenied(outsideStatus) {
		return fmt.Errorf("out-of-scope repository request was not denied (HTTP %d)", outsideStatus)
	}
	fmt.Fprintf(os.Stderr, "scope: target repository read succeeded; outside repository denied (HTTP %d)\n", outsideStatus)
	return nil
}

func repositoryStatus(client httpDoer, token, repo string) (int, error) {
	request, err := http.NewRequest(http.MethodGet, apiURL+"/repos/"+repo, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := client.Do(request.WithContext(commandContext))
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, nil
}

func isOutOfScopeDenied(status int) bool {
	return status == http.StatusNotFound
}

func runGit(env []string, dir string, args ...string) error {
	return runCommand(env, dir, gitCommand, args...)
}

func expectGitDenied(env []string, dir string, args ...string) (bool, error) {
	_, stderr, err := captureCommandResult(env, dir, gitCommand, args...)
	if err == nil {
		return false, nil
	}
	if !isGitHubPushDenial(stderr) {
		return false, commandFailure("git", args[0], stderr, err)
	}
	return true, nil
}

func expectGitProtectedBranchDenied(env []string, dir string, args ...string) (bool, error) {
	stdout, stderr, err := captureCommandResult(env, dir, gitCommand, args...)
	if err == nil {
		return false, nil
	}
	if !isGitHubProtectedBranchDenial(append(stdout, stderr...)) {
		return false, commandFailure("git", args[0], stderr, err)
	}
	return true, nil
}

func runGHWriteDenied(env []string, dir string, args ...string) (bool, []byte, error) {
	stdout, stderr, err := captureCommandResult(env, dir, ghCommand, args...)
	if err == nil {
		return false, stdout, nil
	}
	if !isGitHubIssueDenial(stderr) {
		return false, nil, commandFailure("gh", args[0], stderr, err)
	}
	return true, nil, nil
}

func isGitHubPushDenial(output []byte) bool {
	text := strings.ToLower(string(output))
	return strings.Contains(text, "write access to repository not granted") ||
		strings.Contains(text, "permission to ") && strings.Contains(text, " denied to ") && strings.Contains(text, "x-access-token")
}

func isGitHubProtectedBranchDenial(output []byte) bool {
	text := strings.ToLower(string(output))
	return strings.Contains(text, "protected branch update failed") ||
		strings.Contains(text, "repository rule violations found") ||
		strings.Contains(text, "changes must be made through a pull request")
}

func isGitHubIssueDenial(output []byte) bool {
	return strings.Contains(strings.ToLower(string(output)), "resource not accessible by integration")
}

func runGHCapture(env []string, dir string, args ...string) ([]byte, error) {
	return captureCommand(env, dir, ghCommand, args...)
}

func repositoryDefaultBranch(env []string, dir, repo string) (string, error) {
	output, stderr, err := captureCommandResult(env, dir, ghCommand, "api", "repos/"+repo, "--jq", ".default_branch")
	if err != nil {
		return "", commandFailure("gh", "repository default-branch lookup", stderr, err)
	}
	branch := strings.TrimSpace(string(output))
	if branch == "" {
		return "", errors.New("gh api returned an empty repository default branch")
	}
	return branch, nil
}

func runCommand(env []string, dir, name string, args ...string) error {
	_, stderr, err := captureCommandResult(env, dir, name, args...)
	if err != nil {
		return commandFailure(name, args[0], stderr, err)
	}
	return nil
}

func captureCommand(env []string, dir, name string, args ...string) ([]byte, error) {
	stdout, stderr, err := captureCommandResult(env, dir, name, args...)
	if err != nil {
		return nil, commandFailure(name, args[0], stderr, err)
	}
	return stdout, nil
}

func commandFailure(command, operation string, stderr []byte, err error) error {
	return fmt.Errorf("%s %s failed (%s; category=%s)", filepath.Base(command), operation, exitStatus(err), classifyCommandFailure(stderr))
}

func classifyCommandFailure(stderr []byte) string {
	message := strings.ToLower(string(stderr))
	switch {
	case strings.Contains(message, "rate limit") || strings.Contains(message, "secondary rate"):
		return "rate_limited"
	case strings.Contains(message, "timed out") || strings.Contains(message, "timeout") || strings.Contains(message, "context deadline exceeded"):
		return "timeout"
	case strings.Contains(message, "x509:") || strings.Contains(message, "tls:") || strings.Contains(message, "certificate"):
		return "tls_or_certificate"
	case strings.Contains(message, "http 401") || strings.Contains(message, "bad credentials") || strings.Contains(message, "authentication failed"):
		return "authentication_denied"
	case strings.Contains(message, "resource not accessible by integration") || strings.Contains(message, "http 403") || strings.Contains(message, "write access to repository not granted"):
		return "authorization_denied"
	case strings.Contains(message, "http 404") || strings.Contains(message, "not found"):
		return "not_found"
	case strings.Contains(message, "could not resolve host") || strings.Contains(message, "failed to connect") || strings.Contains(message, "connection refused") || strings.Contains(message, "network is unreachable") || strings.Contains(message, "connection reset"):
		return "network_error"
	default:
		return "unknown"
	}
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

func gitEnvironment(repo, token, homeDir string) []string {
	executable, _ := os.Executable()
	return gitEnvironmentWithHelper(repo, token, homeDir, executable)
}

func gitEnvironmentWithHelper(repo, token, homeDir, executable string) []string {
	helper := "!" + shellQuote(executable) + " " + gitHelperCmd
	templateDir := filepath.Join(homeDir, "git-template")
	_ = os.MkdirAll(templateDir, 0o700)
	env := safeEnvironment(homeDir)
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TEMPLATE_DIR="+templateDir, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false", appTokenEnv+"="+token, "ORDIOR_GITHUB_APP_REPOSITORY="+repo, "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=", "GIT_CONFIG_KEY_1=credential.helper", "GIT_CONFIG_VALUE_1="+helper, "GIT_CONFIG_KEY_2=credential.useHttpPath", "GIT_CONFIG_VALUE_2=true")
	return env
}

func ghEnvironment(token, tempDir string) ([]string, func(), error) {
	configDir := filepath.Join(tempDir, "gh-config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create temporary gh config directory: %w", err)
	}
	env := safeEnvironment(tempDir)
	env = append(env, "GH_TOKEN="+token, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1", "GH_CONFIG_DIR="+configDir)
	return env, func() { _ = os.RemoveAll(configDir) }, nil
}

func safeEnvironment(homeDir string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + homeDir, "TMPDIR=" + homeDir}
	for _, key := range []string{"LANG", "LC_ALL", "LC_CTYPE"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func exitStatus(err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Sprintf("exit status %d", exitErr.ExitCode())
	}
	return "execution error"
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
