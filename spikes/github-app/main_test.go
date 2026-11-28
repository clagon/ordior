package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateJWTUsesGitHubRS256Claims(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	jwt, err := createJWT(12345, key, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT parts = %d, want 3", len(parts))
	}
	var header map[string]string
	decodedHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(decodedHeader, &header); err != nil {
		t.Fatal(err)
	}
	if header["alg"] != "RS256" {
		t.Fatalf("JWT alg = %q, want RS256", header["alg"])
	}
	claims, err := parseJWTClaims(jwt)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Issuer != 12345 || claims.IssuedAt != now.Unix()-60 || claims.Expires != now.Unix()+9*60 {
		t.Fatalf("JWT claims = %#v", claims)
	}
	if claims.Expires-claims.IssuedAt > 10*60 {
		t.Fatalf("JWT lifetime = %d seconds, exceeds GitHub's maximum", claims.Expires-claims.IssuedAt)
	}
	unsigned := strings.Join(parts[:2], ".")
	hash := sha256.Sum256([]byte(unsigned))
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, hash[:], signature); err != nil {
		t.Fatalf("JWT signature: %v", err)
	}
}

func TestPermissionsForModeNarrowsWriteToRead(t *testing.T) {
	wantWrite := map[string]string{"contents": "write", "issues": "write", "pull_requests": "write"}
	wantRead := map[string]string{"contents": "read", "issues": "read", "pull_requests": "read"}
	if got := permissionsForMode("write"); !equalPermissions(got, wantWrite) {
		t.Fatalf("write permissions = %v, want %v", got, wantWrite)
	}
	if got := permissionsForMode("readonly"); !equalPermissions(got, wantRead) {
		t.Fatalf("readonly permissions = %v, want %v", got, wantRead)
	}
	if got := permissionsForMode("scope"); !equalPermissions(got, wantRead) {
		t.Fatalf("scope permissions = %v, want %v", got, wantRead)
	}
	if got := permissionsForMode("review"); !equalPermissions(got, map[string]string{"contents": "read", "pull_requests": "write"}) {
		t.Fatalf("review permissions = %v", got)
	}
	if got := permissionsForMode("merge"); !equalPermissions(got, map[string]string{"contents": "write", "pull_requests": "read"}) {
		t.Fatalf("merge permissions = %v", got)
	}
	if got := permissionsForMode("protected-push"); !equalPermissions(got, map[string]string{"contents": "write"}) {
		t.Fatalf("protected-push permissions = %v", got)
	}
}

func TestPullRequestReviewPreflightsAndPinsReviewToConfirmedHead(t *testing.T) {
	wantHead := strings.Repeat("a", 40)
	var gotReview pullRequestReview
	calls := 0
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer dummy-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		calls++
		switch calls {
		case 1:
			if r.Method != http.MethodGet || r.URL.Path != "/repos/owner/test-repo/pulls/12" {
				t.Errorf("preflight request = %s %s", r.Method, r.URL.Path)
			}
			return jsonResponse(r, http.StatusOK, testPullRequestJSON(wantHead)), nil
		case 2:
			if r.Method != http.MethodPost || r.URL.Path != "/repos/owner/test-repo/pulls/12/reviews" {
				t.Errorf("review request = %s %s", r.Method, r.URL.Path)
			}
			if err := json.NewDecoder(r.Body).Decode(&gotReview); err != nil {
				t.Errorf("decode review: %v", err)
			}
			return jsonResponse(r, http.StatusOK, `{"state":"APPROVED","commit_id":"`+wantHead+`"}`), nil
		default:
			t.Fatalf("unexpected API request %s %s", r.Method, r.URL.Path)
			return nil, errors.New("unexpected request")
		}
	})}
	result, err := verifyPullRequestReviewWithClient("owner/test-repo", 12, "APPROVE", wantHead, true, "dummy-token", client)
	if err != nil {
		t.Fatal(err)
	}
	if gotReview.Event != "APPROVE" || gotReview.Body == "" || gotReview.CommitID != wantHead {
		t.Fatalf("review payload = %#v", gotReview)
	}
	if result.State != "APPROVED" || result.CommitID != wantHead || calls != 2 {
		t.Fatalf("review result = %#v, API calls = %d", result, calls)
	}
}

func TestPullRequestReviewSeparatesSelfApprovalFromOtherFailures(t *testing.T) {
	wantHead := strings.Repeat("a", 40)
	responses := []struct {
		status int
		body   string
		want   string
	}{
		{status: http.StatusUnprocessableEntity, body: `{"message":"Can not approve your own pull request"}`, want: "self_approval_denied"},
		{status: http.StatusUnprocessableEntity, body: `{"message":"Validation Failed; dummy-sensitive-token"}`, want: "validation_or_secondary_rate_limit"},
	}
	for _, test := range responses {
		t.Run(test.want, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return jsonResponse(r, http.StatusOK, testPullRequestJSON(wantHead)), nil
				}
				return jsonResponse(r, test.status, test.body), nil
			})}
			_, err := verifyPullRequestReviewWithClient("owner/test-repo", 12, "APPROVE", wantHead, true, "dummy-token", client)
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "dummy-sensitive-token") {
				t.Fatalf("review error = %v, want safe category %q", err, test.want)
			}
		})
	}
}

func TestPullRequestReviewRejectsWrongTargetBeforeSubmission(t *testing.T) {
	wantHead := strings.Repeat("a", 40)
	calls := 0
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return jsonResponse(r, http.StatusOK, strings.Replace(testPullRequestJSON(wantHead), "ordior-guard-test", "main", 1)), nil
	})}
	_, err := verifyPullRequestReviewWithClient("owner/test-repo", 12, "APPROVE", wantHead, true, "dummy-token", client)
	if err == nil || calls != 1 {
		t.Fatalf("wrong-base review error = %v, API calls = %d", err, calls)
	}
}

func TestPullRequestPreflightRejectsDraftClosedMergedAndChangedHead(t *testing.T) {
	wantHead := strings.Repeat("a", 40)
	for _, test := range []struct {
		name string
		edit func(string) string
	}{
		{name: "draft", edit: func(body string) string { return strings.Replace(body, `"draft":false`, `"draft":true`, 1) }},
		{name: "closed", edit: func(body string) string { return strings.Replace(body, `"state":"open"`, `"state":"closed"`, 1) }},
		{name: "merged", edit: func(body string) string { return strings.Replace(body, `"merged":false`, `"merged":true`, 1) }},
		{name: "changed head", edit: func(body string) string { return strings.Replace(body, wantHead, strings.Repeat("d", 40), 1) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return jsonResponse(r, http.StatusOK, test.edit(testPullRequestJSON(wantHead))), nil
			})}
			_, err := verifyPullRequestMergeWithClient("owner/test-repo", 13, wantHead, "merge", true, true, "dummy-token", client)
			if err == nil || calls != 1 {
				t.Fatalf("preflight error = %v, API calls = %d", err, calls)
			}
		})
	}
}

func TestPullRequestTransportFailureIsNotAuthorizationDenial(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused with secret")
	})}
	_, err := verifyPullRequestMergeWithClient("owner/test-repo", 13, strings.Repeat("a", 40), "merge", true, true, "dummy-token", client)
	if err == nil || !strings.Contains(err.Error(), "network_error") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("transport error = %v", err)
	}
}

func TestPullRequestMergeChecksTargetAndConfirmsMergedResponse(t *testing.T) {
	wantHead := strings.Repeat("b", 40)
	wantMergeSHA := strings.Repeat("c", 40)
	var gotMerge pullRequestMerge
	calls := 0
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer dummy-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		calls++
		switch calls {
		case 1:
			if r.Method != http.MethodGet || r.URL.Path != "/repos/owner/test-repo/pulls/13" {
				t.Errorf("preflight request = %s %s", r.Method, r.URL.Path)
			}
			return jsonResponse(r, http.StatusOK, testPullRequestJSON(wantHead)), nil
		case 2:
			if r.Method != http.MethodPut || r.URL.Path != "/repos/owner/test-repo/pulls/13/merge" {
				t.Errorf("merge request = %s %s", r.Method, r.URL.Path)
			}
			if err := json.NewDecoder(r.Body).Decode(&gotMerge); err != nil {
				t.Errorf("decode merge: %v", err)
			}
			return jsonResponse(r, http.StatusOK, `{"merged":true,"sha":"`+wantMergeSHA+`"}`), nil
		default:
			t.Fatalf("unexpected API request %s %s", r.Method, r.URL.Path)
			return nil, errors.New("unexpected request")
		}
	})}
	result, err := verifyPullRequestMergeWithClient("owner/test-repo", 13, wantHead, "squash", true, true, "dummy-token", client)
	if err != nil {
		t.Fatal(err)
	}
	if gotMerge.SHA != wantHead || gotMerge.MergeMethod != "squash" || !result.Merged || result.SHA != wantMergeSHA || calls != 2 {
		t.Fatalf("merge request/result = %#v / %#v, API calls = %d", gotMerge, result, calls)
	}
}

func TestPullRequestMergeReportsRuleRejectionAndUnconfirmedSuccess(t *testing.T) {
	wantHead := strings.Repeat("b", 40)
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "method not allowed", status: http.StatusMethodNotAllowed, body: `{"message":"Protected branch update failed"}`, want: "method_not_allowed_or_merge_unavailable"},
		{name: "forbidden", status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`, want: "forbidden_or_policy_denied"},
		{name: "head conflict", status: http.StatusConflict, body: `{"message":"Head SHA does not match"}`, want: "head_conflict"},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return jsonResponse(r, http.StatusOK, testPullRequestJSON(wantHead)), nil
				}
				return jsonResponse(r, test.status, test.body), nil
			})}
			_, err := verifyPullRequestMergeWithClient("owner/test-repo", 13, wantHead, "merge", true, true, "dummy-token", client)
			if err == nil || !strings.Contains(err.Error(), test.want) || calls != 2 {
				t.Fatalf("merge error = %v, API calls = %d, want %q", err, calls, test.want)
			}
		})
	}

	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return jsonResponse(r, http.StatusOK, testPullRequestJSON(wantHead)), nil
		}
		return jsonResponse(r, http.StatusOK, `{"merged":false,"message":"merge was not completed"}`), nil
	})}
	_, err := verifyPullRequestMergeWithClient("owner/test-repo", 13, wantHead, "merge", true, true, "dummy-token", client)
	if err == nil || !strings.Contains(err.Error(), "merged=true") {
		t.Fatalf("unconfirmed merge response = %v", err)
	}
}

func testPullRequestJSON(headSHA string) string {
	return `{"state":"open","draft":false,"merged":false,"user":{"login":"human"},"head":{"ref":"issue9-human-source","sha":"` + headSHA + `"},"base":{"ref":"ordior-guard-test"}}`
}

func TestVerifyTokenRejectsExpiredInstallationToken(t *testing.T) {
	now := time.Now()
	request := tokenRequest{Repositories: []string{"test-repo"}, Permissions: permissionsForMode("readonly")}
	response := tokenResponse{
		ExpiresAt:    now.Add(-time.Second),
		Permissions:  map[string]string{"metadata": "read", "contents": "read", "issues": "read", "pull_requests": "read"},
		Repositories: []repository{{FullName: "owner/test-repo"}},
	}
	if err := verifyToken("owner/test-repo", request, response, now); err == nil {
		t.Fatal("accepted an expired installation token")
	}
}

func TestVerifyTokenScopeRejectsBroaderRepositoriesOrPermissions(t *testing.T) {
	request := tokenRequest{
		Repositories: []string{"test-repo"},
		Permissions:  map[string]string{"contents": "read", "issues": "read", "pull_requests": "read"},
	}
	valid := tokenResponse{
		Permissions:  map[string]string{"metadata": "read", "contents": "read", "issues": "read", "pull_requests": "read"},
		Repositories: []repository{{FullName: "owner/test-repo"}},
		ExpiresAt:    time.Now().Add(time.Hour),
	}
	if err := verifyTokenScope("owner/test-repo", request, valid); err != nil {
		t.Fatalf("valid token scope: %v", err)
	}
	tooManyRepos := valid
	tooManyRepos.Repositories = append(tooManyRepos.Repositories, repository{FullName: "owner/other"})
	if err := verifyTokenScope("owner/test-repo", request, tooManyRepos); err == nil {
		t.Fatal("accepted a token scoped to multiple repositories")
	}
	tooMuchPermission := valid
	tooMuchPermission.Permissions = map[string]string{"metadata": "read", "contents": "write", "issues": "read", "pull_requests": "read"}
	if err := verifyTokenScope("owner/test-repo", request, tooMuchPermission); err == nil {
		t.Fatal("accepted a token with broader permissions")
	}
}

func TestInstallationTokenRequestScopesOneRepositoryAndPermissions(t *testing.T) {
	var gotRequest tokenRequest
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/42/access_tokens" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer app-jwt" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&gotRequest); err != nil {
			t.Errorf("decode request: %v", err)
		}
		return &http.Response{
			StatusCode: http.StatusCreated,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"token":"installation-token","expires_at":"2026-11-28T04:00:00Z","permissions":{"metadata":"read","contents":"read","issues":"read","pull_requests":"read"},"repositories":[{"full_name":"owner/test-repo"}]}`)),
			Request:    r,
		}, nil
	})}

	request := tokenRequest{
		Repositories: []string{"test-repo"},
		Permissions:  map[string]string{"contents": "read", "issues": "read", "pull_requests": "read"},
	}
	response, err := createInstallationTokenAt("https://api.github.test", 42, request, "app-jwt", client)
	if err != nil {
		t.Fatal(err)
	}
	if response.Token != "installation-token" || response.ExpiresAt.IsZero() {
		t.Fatalf("token response = %#v", response)
	}
	if len(gotRequest.Repositories) != 1 || gotRequest.Repositories[0] != "test-repo" {
		t.Fatalf("requested repositories = %v", gotRequest.Repositories)
	}
	if !equalPermissions(gotRequest.Permissions, request.Permissions) {
		t.Fatalf("requested permissions = %v, want %v", gotRequest.Permissions, request.Permissions)
	}
}

func TestInstallationTokenFailureDoesNotExposeResponseBody(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResponse(r, http.StatusForbidden, `{"message":"dummy-installation-token"}`), nil
	})}
	_, err := createInstallationTokenAt("https://api.github.test", 42, tokenRequest{}, "dummy-jwt", client)
	if err == nil {
		t.Fatal("accepted a denied token request")
	}
	if strings.Contains(err.Error(), "dummy-installation-token") {
		t.Fatalf("error exposed response body: %v", err)
	}
}

func TestVerifyRepositoryScopeChecksTargetBeforeOutsideRepository(t *testing.T) {
	var paths []string
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer dummy-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		status := http.StatusOK
		if r.URL.Path == "/repos/owner/private-outside" {
			status = http.StatusNotFound
		}
		return jsonResponse(r, status, `{"message":"Not Found"}`), nil
	})}
	if err := verifyRepositoryScopeWithClient("owner/test-repo", "owner/private-outside", "dummy-token", client); err != nil {
		t.Fatal(err)
	}
	want := []string{"/repos/owner/test-repo", "/repos/owner/private-outside"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("repository checks = %v, want %v", paths, want)
	}
}

func TestVerifyRepositoryScopeDoesNotPassWhenTargetReadFails(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return jsonResponse(r, http.StatusForbidden, `{"message":"API rate limit exceeded"}`), nil
	})}
	if err := verifyRepositoryScopeWithClient("owner/test-repo", "owner/private-outside", "dummy-token", client); err == nil {
		t.Fatal("accepted scope check when target read failed")
	}
	if calls != 1 {
		t.Fatalf("repository calls = %d, want only the failed target read", calls)
	}
}

func TestRevokeInstallationTokenUsesBearerAndHidesResponseBody(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodDelete || r.URL.Path != "/installation/token" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer dummy-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		return jsonResponse(r, http.StatusNoContent, ""), nil
	})}
	if err := revokeInstallationTokenWithClient("dummy-token", client); err != nil {
		t.Fatal(err)
	}

	failingClient := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResponse(r, http.StatusForbidden, "dummy-token must not appear in errors"), nil
	})}
	err := revokeInstallationTokenWithClient("dummy-token", failingClient)
	if err == nil || strings.Contains(err.Error(), "dummy-token") {
		t.Fatalf("revoke error = %v, want sanitized status", err)
	}
}

func TestRepositoryNameUsesGitHubTokenRequestFormat(t *testing.T) {
	if got := repositoryName("owner/test-repo"); got != "test-repo" {
		t.Fatalf("repositoryName() = %q, want test-repo", got)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (fn roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func jsonResponse(request *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    request,
	}
}

func TestGitCredentialHelperReturnsOnlyForExactHTTPSRepository(t *testing.T) {
	input := "protocol=https\nhost=github.com\npath=owner/test-repo.git\n\n"
	var output bytes.Buffer
	if err := gitCredentialHelper(strings.NewReader(input), &output, "temporary-token", "owner/test-repo"); err != nil {
		t.Fatal(err)
	}
	if output.String() != "username=x-access-token\npassword=temporary-token\n\n" {
		t.Fatalf("credential output = %q", output.String())
	}
	for _, fields := range []string{
		"protocol=https\nhost=github.com\npath=owner/other.git\n\n",
		"protocol=https\nhost=example.com\npath=owner/test-repo.git\n\n",
	} {
		output.Reset()
		if err := gitCredentialHelper(strings.NewReader(fields), &output, "temporary-token", "owner/test-repo"); err == nil {
			t.Fatalf("accepted credential request %q", fields)
		}
		if output.Len() != 0 {
			t.Fatalf("wrote token for rejected request: %q", output.String())
		}
	}
}

func TestGitCredentialFillPassesRepositoryPathToHelper(t *testing.T) {
	workdir := t.TempDir()
	inputPath := filepath.Join(workdir, "helper-input")
	helperPath := filepath.Join(workdir, "credential-helper")
	helper := "#!/bin/sh\nif [ \"$2\" = get ]; then cat > \"$ORDIOR_TEST_GIT_INPUT\"; printf 'username=x-access-token\\npassword=dummy-token\\n\\n'; fi\n"
	if err := os.WriteFile(helperPath, []byte(helper), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(gitEnvironmentWithHelper("owner/test-repo", "dummy-token", workdir, helperPath), "ORDIOR_TEST_GIT_INPUT="+inputPath)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(git, "credential", "fill")
	cmd.Dir = workdir
	cmd.Env = env
	cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=owner/test-repo.git\n\n")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("git credential fill: %v", err)
	}
	if !strings.Contains(string(output), "password=dummy-token") {
		t.Fatalf("credential fill output omitted the dummy credential: %q", output)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(input), "path=owner/test-repo.git") {
		t.Fatalf("credential helper input omitted repository path: %q", input)
	}
}

func TestRepositoryDefaultBranchUsesRESTAPI(t *testing.T) {
	workdir := t.TempDir()
	argumentPath := filepath.Join(workdir, "gh-arguments")
	ghPath := filepath.Join(workdir, "gh")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ORDIOR_TEST_GH_ARGUMENTS\"\nprintf 'trunk\\n'\n"
	if err := os.WriteFile(ghPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	previousGH := ghCommand
	ghCommand = ghPath
	t.Cleanup(func() { ghCommand = previousGH })
	env := append(safeEnvironment(workdir), "ORDIOR_TEST_GH_ARGUMENTS="+argumentPath)

	branch, err := repositoryDefaultBranch(env, workdir, "owner/test-repo")
	if err != nil {
		t.Fatal(err)
	}
	if branch != "trunk" {
		t.Fatalf("repository default branch = %q, want trunk", branch)
	}
	arguments, err := os.ReadFile(argumentPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "api\nrepos/owner/test-repo\n--jq\n.default_branch\n"
	if string(arguments) != want {
		t.Fatalf("gh arguments = %q, want %q", arguments, want)
	}
}

func TestRepositoryDefaultBranchFailureIsSafeAndClassified(t *testing.T) {
	workdir := t.TempDir()
	ghPath := filepath.Join(workdir, "gh")
	script := "#!/bin/sh\nprintf '%s\\n' 'gh: HTTP 403: Resource not accessible by integration dummy-sensitive-token' >&2\nexit 1\n"
	if err := os.WriteFile(ghPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	previousGH := ghCommand
	ghCommand = ghPath
	t.Cleanup(func() { ghCommand = previousGH })

	_, err := repositoryDefaultBranch(safeEnvironment(workdir), workdir, "owner/test-repo")
	if err == nil {
		t.Fatal("accepted a failed REST API request")
	}
	if !strings.Contains(err.Error(), "exit status 1") || !strings.Contains(err.Error(), "category=authorization_denied") {
		t.Fatalf("failure diagnostic = %q, want exit status and safe authorization category", err)
	}
	if strings.Contains(err.Error(), "dummy-sensitive-token") {
		t.Fatalf("failure diagnostic exposed stderr: %q", err)
	}
}

func TestClassifyCommandFailureCategories(t *testing.T) {
	tests := []struct {
		message string
		want    string
	}{
		{message: "HTTP 401: Bad credentials", want: "authentication_denied"},
		{message: "HTTP 403: Resource not accessible by integration", want: "authorization_denied"},
		{message: "HTTP 404: Not Found", want: "not_found"},
		{message: "API rate limit exceeded", want: "rate_limited"},
		{message: "could not resolve host: api.github.com", want: "network_error"},
		{message: "context deadline exceeded", want: "timeout"},
		{message: "x509: certificate signed by unknown authority", want: "tls_or_certificate"},
		{message: "unexpected command output", want: "unknown"},
	}
	for _, test := range tests {
		t.Run(test.want, func(t *testing.T) {
			if got := classifyCommandFailure([]byte(test.message)); got != test.want {
				t.Fatalf("classifyCommandFailure() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestValidateOptionsRequiresScopeTarget(t *testing.T) {
	valid := options{appID: 1, installationID: 2, repository: "owner/test-repo", privateKeyPath: "key.pem", mode: "write", requestTimeout: time.Second}
	if err := validateOptions(valid); err != nil {
		t.Fatalf("valid options: %v", err)
	}
	valid.mode = "scope"
	if err := validateOptions(valid); err == nil {
		t.Fatal("accepted scope mode without outside repository")
	}
	valid.outsideRepo = "other/private-repo"
	if err := validateOptions(valid); err != nil {
		t.Fatalf("valid scope options: %v", err)
	}
}

func TestValidateOptionsRequiresGuardedProbeTargets(t *testing.T) {
	valid := options{appID: 1, installationID: 2, repository: "owner/test-repo", privateKeyPath: "key.pem", mode: "review", pullRequest: 12, reviewEvent: "APPROVE", expectedHead: strings.Repeat("a", 40), confirmReview: true, requestTimeout: time.Second}
	if err := validateOptions(valid); err != nil {
		t.Fatalf("valid review options: %v", err)
	}
	valid.mode = "merge"
	valid.mergeMethod = "squash"
	valid.confirmMerge = true
	valid.confirmRules = true
	valid.confirmReview = false
	if err := validateOptions(valid); err != nil {
		t.Fatalf("valid merge options: %v", err)
	}
	valid.confirmMerge = false
	if err := validateOptions(valid); err == nil {
		t.Fatal("accepted merge mode without explicit confirmation")
	}
	valid.confirmMerge = true
	valid.confirmRules = false
	if err := validateOptions(valid); err == nil {
		t.Fatal("accepted merge mode without rules-satisfied confirmation")
	}
	valid.confirmRules = true
	valid.mergeMethod = "unsupported"
	if err := validateOptions(valid); err == nil {
		t.Fatal("accepted an unsupported merge method")
	}
	valid.mergeMethod = "squash"
	valid.expectedHead = "not-a-full-sha"
	if err := validateOptions(valid); err == nil {
		t.Fatal("accepted merge mode without a full head SHA")
	}

	valid = options{appID: 1, installationID: 2, repository: "owner/test-repo", privateKeyPath: "key.pem", mode: "protected-push", protectedBranch: "ordior-guard-test", confirmPush: true, requestTimeout: time.Second}
	if err := validateOptions(valid); err != nil {
		t.Fatalf("valid protected-push options: %v", err)
	}
	valid.protectedBranch = "main"
	if err := validateOptions(valid); err == nil {
		t.Fatal("accepted a protected-push target outside the disposable branch prefix")
	}
}

func TestOutOfScopeAccessRequiresAuthorizationFailure(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		want   bool
	}{
		{name: "private repository hidden", status: http.StatusNotFound, want: true},
		{name: "forbidden", status: http.StatusForbidden},
		{name: "rate limited", status: http.StatusTooManyRequests},
		{name: "public repository", status: http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isOutOfScopeDenied(test.status); got != test.want {
				t.Fatalf("isOutOfScopeDenied() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestWriteDenialRequiresGitHubSpecificResponse(t *testing.T) {
	if !isGitHubPushDenial([]byte("remote: Permission to owner/repo.git denied to x-access-token.")) {
		t.Fatal("failed to recognize a GitHub push rejection")
	}
	if isGitHubPushDenial([]byte("remote: error: GH013: Repository rule violations found. Changes must be made through a pull request.")) {
		t.Fatal("treated a ruleset rejection as a generic permission denial")
	}
	if !isGitHubProtectedBranchDenial([]byte("remote: error: GH013: Repository rule violations found. Changes must be made through a pull request.")) {
		t.Fatal("failed to recognize a GitHub protected branch rejection")
	}
	if isGitHubProtectedBranchDenial([]byte("remote: Permission to owner/repo.git denied to x-access-token.")) {
		t.Fatal("treated a generic permission denial as a ruleset rejection")
	}
	for _, output := range []string{
		"could not resolve host: api.github.com",
		"fatal: permission denied opening local pack file",
		"HTTP 403: API rate limit exceeded",
	} {
		if isGitHubPushDenial([]byte(output)) {
			t.Fatalf("treated unrelated failure as GitHub push rejection: %q", output)
		}
	}
	if !isGitHubIssueDenial([]byte("GraphQL: Resource not accessible by integration")) {
		t.Fatal("failed to recognize a GitHub Issues permission rejection")
	}
	if isGitHubIssueDenial([]byte("HTTP 403: API rate limit exceeded")) {
		t.Fatal("treated an API rate limit as an Issues permission rejection")
	}
}

func TestSafeEnvironmentDropsInheritedGitHubAndTraceSettings(t *testing.T) {
	for key, value := range map[string]string{
		"GIT_CONFIG_PARAMETERS": "credential.helper=unsafe",
		"GIT_TRACE_CURL":        "1",
		"GIT_TRACE_REDACT":      "0",
		"GIT_DIR":               "/wrong/repo/.git",
		"GIT_WORK_TREE":         "/wrong/repo",
		"GH_DEBUG":              "api",
		"GH_TOKEN":              "inherited-token",
	} {
		t.Setenv(key, value)
	}
	got := strings.Join(safeEnvironment("/tmp/isolated-home"), "\n")
	for key := range map[string]bool{
		"GIT_CONFIG_PARAMETERS": true,
		"GIT_TRACE_CURL":        true,
		"GIT_TRACE_REDACT":      true,
		"GIT_DIR":               true,
		"GIT_WORK_TREE":         true,
		"GH_DEBUG":              true,
		"GH_TOKEN":              true,
	} {
		if strings.Contains(got, key+"=") {
			t.Fatalf("safe environment retained %s", key)
		}
	}
	if !strings.Contains(got, "HOME=/tmp/isolated-home") || !strings.Contains(got, "PATH=") {
		t.Fatalf("safe environment omitted isolated home or executable path: %q", got)
	}
}

func TestCommandFailureDoesNotExposeInheritedDummySecret(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "noisy-command")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s' \"$ORDIOR_DUMMY_SECRET\" >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(safeEnvironment(dir), "ORDIOR_DUMMY_SECRET=dummy-token-value")
	err := runCommand(env, dir, program, "probe")
	if err == nil || strings.Contains(err.Error(), "dummy-token-value") {
		t.Fatalf("command error = %v, want a sanitized failure", err)
	}
}

func equalPermissions(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}
