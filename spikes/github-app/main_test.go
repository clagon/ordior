package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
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
}

func TestVerifyTokenRejectsExpiredInstallationToken(t *testing.T) {
	now := time.Now()
	request := tokenRequest{Repositories: []string{"owner/test-repo"}, Permissions: permissionsForMode("readonly")}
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
		Repositories: []string{"owner/test-repo"},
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
		Repositories: []string{"owner/test-repo"},
		Permissions:  map[string]string{"contents": "read", "issues": "read", "pull_requests": "read"},
	}
	response, err := createInstallationTokenAt("https://api.github.test", 42, request, "app-jwt", client)
	if err != nil {
		t.Fatal(err)
	}
	if response.Token != "installation-token" || response.ExpiresAt.IsZero() {
		t.Fatalf("token response = %#v", response)
	}
	if len(gotRequest.Repositories) != 1 || gotRequest.Repositories[0] != "owner/test-repo" {
		t.Fatalf("requested repositories = %v", gotRequest.Repositories)
	}
	if !equalPermissions(gotRequest.Permissions, request.Permissions) {
		t.Fatalf("requested permissions = %v, want %v", gotRequest.Permissions, request.Permissions)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (fn roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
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

func TestOutOfScopeAccessRequiresAuthorizationFailure(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{name: "private repository hidden", status: http.StatusNotFound, body: `{"message":"Not Found"}`, want: true},
		{name: "integration denied", status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`, want: true},
		{name: "rate limited", status: http.StatusForbidden, body: `{"message":"API rate limit exceeded"}`},
		{name: "public repository", status: http.StatusOK, body: `{}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isOutOfScopeDenied(test.status, []byte(test.body)); got != test.want {
				t.Fatalf("isOutOfScopeDenied() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestPermissionDeniedDoesNotAcceptUnrelatedFailures(t *testing.T) {
	if !permissionDenied([]byte("remote: Write access to repository not granted. HTTP 403")) {
		t.Fatal("failed to recognize a GitHub authorization rejection")
	}
	if permissionDenied([]byte("could not resolve host: api.github.com")) {
		t.Fatal("treated a network failure as an authorization rejection")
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
