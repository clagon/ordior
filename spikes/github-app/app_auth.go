package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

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
	return createInstallationTokenAt(apiURL, installationID, request, jwt, githubClient(timeout))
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
		return result, fmt.Errorf("installation token request failed with HTTP %d", response.StatusCode)
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, fmt.Errorf("decode installation token response: %w", err)
	}
	if result.Token == "" || result.ExpiresAt.IsZero() {
		return result, errors.New("installation token response omitted token or expiry")
	}
	return result, nil
}

func revokeInstallationToken(token string, timeout time.Duration) error {
	return revokeInstallationTokenWithClient(token, githubClient(timeout))
}

func revokeInstallationTokenWithClient(token string, client httpDoer) error {
	request, err := http.NewRequest(http.MethodDelete, apiURL+"/installation/token", nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("revoke installation token: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("revoke installation token failed with HTTP %d", response.StatusCode)
	}
	return nil
}

func githubClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{Proxy: nil},
	}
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
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+values[key])
	}
	return strings.Join(parts, ",")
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
