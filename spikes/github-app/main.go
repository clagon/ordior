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
	appID          int64
	installationID int64
	repository     string
	privateKeyPath string
	mode           string
	outsideRepo    string
	requestTimeout time.Duration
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
	flag.StringVar(&opts.mode, "mode", "write", "verification mode: write, readonly, or scope")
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

func repositoryName(fullName string) string {
	_, name, _ := strings.Cut(fullName, "/")
	return name
}

func permissionsForMode(mode string) map[string]string {
	level := "write"
	if mode != "write" {
		level = "read"
	}
	return map[string]string{"contents": level, "issues": level, "pull_requests": level}
}
