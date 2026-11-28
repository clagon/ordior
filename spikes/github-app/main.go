// Command github-app verifies GitHub App installation authentication with a disposable repository.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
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
	appID           int64
	installationID  int64
	pullRequest     int64
	repository      string
	protectedBranch string
	privateKeyPath  string
	mode            string
	reviewEvent     string
	mergeMethod     string
	expectedHead    string
	confirmReview   bool
	confirmMerge    bool
	confirmRules    bool
	confirmPush     bool
	outsideRepo     string
	requestTimeout  time.Duration
}

var commandContext = context.Background()
var gitCommand = "git"
var ghCommand = "gh"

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

func run() (runErr error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	commandContext = ctx
	var opts options
	flag.Int64Var(&opts.appID, "app-id", 0, "GitHub App ID")
	flag.Int64Var(&opts.installationID, "installation-id", 0, "GitHub App installation ID")
	flag.StringVar(&opts.repository, "repository", "", "single allowed repository (owner/name)")
	flag.StringVar(&opts.privateKeyPath, "private-key", "", "path to the GitHub App PEM private key")
	flag.StringVar(&opts.mode, "mode", "write", "verification mode: write, readonly, scope, review, merge, or protected-push")
	flag.StringVar(&opts.protectedBranch, "protected-branch", "", "disposable branch protected by the issue 9 ruleset")
	flag.BoolVar(&opts.confirmPush, "confirm-protected-push", false, "confirm that direct push targets only an ordior-guard-* test branch")
	flag.Int64Var(&opts.pullRequest, "pull-request", 0, "pull request number (review or merge mode)")
	flag.StringVar(&opts.reviewEvent, "review-event", "APPROVE", "review event: APPROVE, COMMENT, or REQUEST_CHANGES")
	flag.StringVar(&opts.mergeMethod, "merge-method", "", "merge method for merge mode: merge, squash, or rebase")
	flag.StringVar(&opts.expectedHead, "expected-head-sha", "", "expected pull request head SHA (review or merge mode)")
	flag.BoolVar(&opts.confirmReview, "confirm-review", false, "confirm that review mode targets a disposable verification pull request")
	flag.BoolVar(&opts.confirmMerge, "confirm-merge", false, "confirm that merge mode may merge a disposable verification pull request")
	flag.BoolVar(&opts.confirmRules, "confirm-rules-satisfied", false, "confirm that GitHub shows all review and check requirements satisfied for this exact head")
	flag.StringVar(&opts.outsideRepo, "outside-repository", "", "private repository not installed for this app (scope mode)")
	flag.DurationVar(&opts.requestTimeout, "request-timeout", 20*time.Second, "GitHub API request timeout")
	flag.Parse()
	if err := validateOptions(opts); err != nil {
		return err
	}
	var err error
	gitCommand, err = exec.LookPath("git")
	if err != nil {
		return errors.New("git executable is required")
	}
	ghCommand, err = exec.LookPath("gh")
	if err != nil {
		return errors.New("gh executable is required")
	}

	key, err := readPrivateKey(opts.privateKeyPath)
	if err != nil {
		return err
	}
	permissions := permissionsForMode(opts.mode)
	request := tokenRequest{Repositories: []string{repositoryName(opts.repository)}, Permissions: permissions}
	jwt, err := createJWT(opts.appID, key, time.Now())
	if err != nil {
		return err
	}
	token, err := createInstallationToken(opts.installationID, request, jwt, opts.requestTimeout)
	if err != nil {
		return err
	}
	defer func() {
		if err := revokeInstallationToken(token.Token, opts.requestTimeout); err != nil {
			if time.Now().Before(token.ExpiresAt) {
				fmt.Fprintf(os.Stderr, "token: revoke failed; remains valid until %s\n", token.ExpiresAt.UTC().Format(time.RFC3339))
			} else {
				fmt.Fprintln(os.Stderr, "token: revoke failed after expiry")
			}
			runErr = errors.Join(runErr, errors.New("installation token revocation failed"))
			return
		}
		fmt.Fprintln(os.Stderr, "token: revoked")
	}()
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
		return verifyRepositoryScope(opts.repository, opts.outsideRepo, token.Token, opts.requestTimeout)
	case "review":
		return verifyPullRequestReview(opts.repository, opts.pullRequest, opts.reviewEvent, opts.expectedHead, opts.confirmReview, token.Token, opts.requestTimeout)
	case "merge":
		return verifyPullRequestMerge(opts.repository, opts.pullRequest, opts.expectedHead, opts.mergeMethod, opts.confirmMerge, opts.confirmRules, token.Token, opts.requestTimeout)
	case "protected-push":
		return verifyProtectedBranchPush(opts.repository, opts.protectedBranch, token.Token)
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
		if opts.outsideRepo != "" || opts.pullRequest != 0 || opts.expectedHead != "" || opts.mergeMethod != "" || opts.confirmReview || opts.confirmMerge || opts.confirmRules || opts.protectedBranch != "" || opts.confirmPush {
			return errors.New("scope and pull request options cannot be used with this mode")
		}
	case "scope":
		if opts.pullRequest != 0 || opts.expectedHead != "" || opts.mergeMethod != "" || opts.confirmReview || opts.confirmMerge || opts.confirmRules || opts.protectedBranch != "" || opts.confirmPush || !validRepository(opts.outsideRepo) || strings.EqualFold(opts.repository, opts.outsideRepo) {
			return errors.New("scope mode requires a different -outside-repository in owner/name form")
		}
	case "review":
		if opts.outsideRepo != "" || !validHeadSHA(opts.expectedHead) || opts.mergeMethod != "" || !opts.confirmReview || opts.confirmMerge || opts.confirmRules || opts.protectedBranch != "" || opts.confirmPush || opts.pullRequest <= 0 {
			return errors.New("review mode requires -pull-request, -expected-head-sha, and -confirm-review")
		}
		if opts.reviewEvent != "APPROVE" && opts.reviewEvent != "COMMENT" && opts.reviewEvent != "REQUEST_CHANGES" {
			return errors.New("-review-event must be APPROVE, COMMENT, or REQUEST_CHANGES")
		}
	case "merge":
		if opts.outsideRepo != "" || opts.pullRequest <= 0 || !validHeadSHA(opts.expectedHead) || !validMergeMethod(opts.mergeMethod) || !opts.confirmMerge || !opts.confirmRules || opts.confirmReview || opts.protectedBranch != "" || opts.confirmPush {
			return errors.New("merge mode requires -pull-request, -expected-head-sha, -merge-method, -confirm-rules-satisfied, and -confirm-merge")
		}
	case "protected-push":
		if opts.outsideRepo != "" || opts.pullRequest != 0 || opts.expectedHead != "" || opts.mergeMethod != "" || opts.confirmReview || opts.confirmMerge || opts.confirmRules || !opts.confirmPush || !validProtectedBranch(opts.protectedBranch) {
			return errors.New("protected-push mode requires -protected-branch matching ordior-guard-* and -confirm-protected-push")
		}
	default:
		return errors.New("-mode must be write, readonly, scope, review, merge, or protected-push")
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

func repositoryName(fullName string) string {
	_, name, _ := strings.Cut(fullName, "/")
	return name
}

func permissionsForMode(mode string) map[string]string {
	switch mode {
	case "write":
		return map[string]string{"contents": "write", "issues": "write", "pull_requests": "write"}
	case "review":
		return map[string]string{"contents": "read", "pull_requests": "write"}
	case "merge":
		return map[string]string{"contents": "write", "pull_requests": "read"}
	case "protected-push":
		return map[string]string{"contents": "write"}
	}
	level := "read"
	return map[string]string{"contents": level, "issues": level, "pull_requests": level}
}

func validProtectedBranch(branch string) bool {
	return regexp.MustCompile(`^ordior-guard-[A-Za-z0-9._-]+$`).MatchString(branch)
}

func validHeadSHA(sha string) bool {
	return regexp.MustCompile(`^[A-Fa-f0-9]{40}$`).MatchString(sha)
}

func validMergeMethod(method string) bool {
	return method == "merge" || method == "squash" || method == "rebase"
}
