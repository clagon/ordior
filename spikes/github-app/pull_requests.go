package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type pullRequestInfo struct {
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
	Merged bool   `json:"merged"`
	Head   struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

type pullRequestReview struct {
	CommitID string `json:"commit_id"`
	Event    string `json:"event"`
	Body     string `json:"body"`
}

type pullRequestReviewResult struct {
	State    string `json:"state"`
	CommitID string `json:"commit_id"`
}

type pullRequestMerge struct {
	SHA         string `json:"sha"`
	MergeMethod string `json:"merge_method"`
}

type pullRequestMergeResult struct {
	Merged bool   `json:"merged"`
	SHA    string `json:"sha"`
}

type githubAPIErrorResponse struct {
	Message string `json:"message"`
}

func verifyPullRequestReview(repo string, number int64, event, expectedHead string, confirmTarget bool, token string, timeout time.Duration) error {
	result, err := verifyPullRequestReviewWithClient(repo, number, event, expectedHead, confirmTarget, token, githubClient(timeout))
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "review: state=%s commit_id=%s pull_request=%d\n", result.State, result.CommitID, number)
	fmt.Fprintln(os.Stderr, "review: confirm required-review eligibility in the pull request merge box")
	return nil
}

func verifyPullRequestReviewWithClient(repo string, number int64, event, expectedHead string, confirmTarget bool, token string, client httpDoer) (pullRequestReviewResult, error) {
	var result pullRequestReviewResult
	if !confirmTarget || number <= 0 || !validHeadSHA(expectedHead) {
		return result, errors.New("review probe requires a disposable pull request, explicit confirmation, and a full expected head SHA")
	}
	pr, err := getPullRequest(client, token, repo, number)
	if err != nil {
		return result, err
	}
	if err := validatePullRequestProbeTarget(pr, expectedHead); err != nil {
		return result, err
	}

	payload, err := json.Marshal(pullRequestReview{
		CommitID: pr.Head.SHA,
		Event:    event,
		Body:     "Ordior GitHub App permission verification.",
	})
	if err != nil {
		return result, errors.New("could not encode pull request review request")
	}
	status, body, err := callGitHubAPI(client, token, http.MethodPost, pullRequestPath(repo, number)+"/reviews", payload)
	if err != nil {
		return result, err
	}
	if status != http.StatusOK {
		if status == http.StatusUnprocessableEntity && event == "APPROVE" && isSelfApprovalRejection(body) {
			return result, errors.New("review rejected: self_approval_denied (HTTP 422)")
		}
		return result, githubAPIStatusError("submit review", status, body)
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return pullRequestReviewResult{}, errors.New("GitHub returned an invalid pull request review response")
	}
	if !strings.EqualFold(result.CommitID, pr.Head.SHA) {
		return pullRequestReviewResult{}, errors.New("GitHub review response commit_id did not match the confirmed pull request head")
	}
	if result.State != expectedReviewState(event) {
		return pullRequestReviewResult{}, fmt.Errorf("GitHub review response state was %q; expected %q", result.State, expectedReviewState(event))
	}
	return result, nil
}

func verifyPullRequestMerge(repo string, number int64, expectedHead, mergeMethod string, confirmMerge, confirmRules bool, token string, timeout time.Duration) error {
	result, err := verifyPullRequestMergeWithClient(repo, number, expectedHead, mergeMethod, confirmMerge, confirmRules, token, githubClient(timeout))
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "merge: merged=true pull_request=%d merge_sha=%s\n", number, result.SHA)
	return nil
}

func verifyPullRequestMergeWithClient(repo string, number int64, expectedHead, mergeMethod string, confirmMerge, confirmRules bool, token string, client httpDoer) (pullRequestMergeResult, error) {
	var result pullRequestMergeResult
	if !confirmMerge || !confirmRules || number <= 0 || !validHeadSHA(expectedHead) || !validMergeMethod(mergeMethod) {
		return result, errors.New("merge probe requires a disposable pull request, an explicit merge method, confirmation that all rules are satisfied, and a full expected head SHA")
	}
	pr, err := getPullRequest(client, token, repo, number)
	if err != nil {
		return result, err
	}
	if err := validatePullRequestProbeTarget(pr, expectedHead); err != nil {
		return result, err
	}

	payload, err := json.Marshal(pullRequestMerge{SHA: pr.Head.SHA, MergeMethod: mergeMethod})
	if err != nil {
		return result, errors.New("could not encode pull request merge request")
	}
	status, body, err := callGitHubAPI(client, token, http.MethodPut, pullRequestPath(repo, number)+"/merge", payload)
	if err != nil {
		return result, err
	}
	if status != http.StatusOK {
		return result, githubAPIStatusError("merge pull request", status, body)
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return pullRequestMergeResult{}, errors.New("GitHub returned an invalid pull request merge response")
	}
	if !result.Merged || !validHeadSHA(result.SHA) {
		return pullRequestMergeResult{}, errors.New("GitHub returned HTTP 200 without confirming merged=true and a merge SHA")
	}
	return result, nil
}

func getPullRequest(client httpDoer, token, repo string, number int64) (pullRequestInfo, error) {
	var result pullRequestInfo
	status, body, err := callGitHubAPI(client, token, http.MethodGet, pullRequestPath(repo, number), nil)
	if err != nil {
		return result, err
	}
	if status != http.StatusOK {
		return result, githubAPIStatusError("read pull request", status, body)
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return pullRequestInfo{}, errors.New("GitHub returned an invalid pull request response")
	}
	return result, nil
}

func validatePullRequestProbeTarget(pr pullRequestInfo, expectedHead string) error {
	if !validProtectedBranch(pr.Base.Ref) || pr.Head.Ref == "" || validProtectedBranch(pr.Head.Ref) || pr.Head.Ref == pr.Base.Ref {
		return errors.New("pull request base must be an ordior-guard-* test branch with a distinct head branch")
	}
	if pr.State != "open" || pr.Merged || pr.Draft {
		return errors.New("pull request must be open, unmerged, and ready for review")
	}
	if !strings.EqualFold(pr.Head.SHA, expectedHead) {
		return errors.New("pull request head SHA changed; inspect the pull request and retry with its current SHA")
	}
	return nil
}

func expectedReviewState(event string) string {
	switch event {
	case "APPROVE":
		return "APPROVED"
	case "REQUEST_CHANGES":
		return "CHANGES_REQUESTED"
	default:
		return "COMMENTED"
	}
}

func isSelfApprovalRejection(body []byte) bool {
	var response githubAPIErrorResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return false
	}
	message := strings.ToLower(response.Message)
	return strings.Contains(message, "own pull request") || strings.Contains(message, "approve your own")
}

func githubAPIStatusError(operation string, status int, body []byte) error {
	category := "http_error"
	var response githubAPIErrorResponse
	_ = json.Unmarshal(body, &response)
	message := strings.ToLower(response.Message)
	switch status {
	case http.StatusUnauthorized:
		category = "authentication_denied"
	case http.StatusForbidden:
		category = "forbidden_or_policy_denied"
	case http.StatusNotFound:
		category = "not_found_or_hidden"
	case http.StatusMethodNotAllowed:
		category = "method_not_allowed_or_merge_unavailable"
	case http.StatusConflict:
		category = "head_conflict"
	case http.StatusUnprocessableEntity:
		category = "validation_or_secondary_rate_limit"
	case http.StatusTooManyRequests:
		category = "rate_limited"
	default:
		if status >= http.StatusInternalServerError {
			category = "server_error"
		}
	}
	if strings.Contains(message, "rate limit") || strings.Contains(message, "secondary rate") {
		category = "rate_limited"
	}
	return fmt.Errorf("GitHub API %s failed (HTTP %d; category=%s)", operation, status, category)
}

func callGitHubAPI(client httpDoer, token, method, path string, payload []byte) (int, []byte, error) {
	request, err := http.NewRequest(method, apiURL+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, errors.New("could not create GitHub pull request API request")
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := client.Do(request.WithContext(commandContext))
	if err != nil {
		return 0, nil, githubTransportError(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return 0, nil, errors.New("could not read GitHub pull request API response")
	}
	return response.StatusCode, body, nil
}

func githubTransportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("GitHub API transport failed (timeout)")
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return errors.New("GitHub API transport failed (timeout)")
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "x509:") || strings.Contains(message, "certificate") || strings.Contains(message, "tls:") {
		return errors.New("GitHub API transport failed (tls_or_certificate)")
	}
	return errors.New("GitHub API transport failed (network_error)")
}

func pullRequestPath(repo string, number int64) string {
	return "/repos/" + repo + "/pulls/" + strconv.FormatInt(number, 10)
}
