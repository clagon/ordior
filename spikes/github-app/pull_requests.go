package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
)

type pullRequestReview struct {
	Event string `json:"event"`
	Body  string `json:"body"`
}

type pullRequestMerge struct {
	SHA string `json:"sha"`
}

func verifyPullRequestReview(repo string, number int64, event, token string, timeout time.Duration) error {
	return verifyPullRequestReviewWithClient(repo, number, event, token, githubClient(timeout))
}

func verifyPullRequestReviewWithClient(repo string, number int64, event, token string, client httpDoer) error {
	payload, err := json.Marshal(pullRequestReview{Event: event, Body: "Ordior GitHub App permission verification."})
	if err != nil {
		return err
	}
	status, err := callGitHubAPI(client, token, http.MethodPost, pullRequestPath(repo, number)+"/reviews", payload)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GitHub rejected the app review (HTTP %d)", status)
	}
	fmt.Fprintf(os.Stderr, "review: event=%s pull_request=%d submitted\n", event, number)
	return nil
}

func verifyPullRequestMerge(repo string, number int64, expectedHead, token string, timeout time.Duration) error {
	return verifyPullRequestMergeWithClient(repo, number, expectedHead, token, githubClient(timeout))
}

func verifyPullRequestMergeWithClient(repo string, number int64, expectedHead, token string, client httpDoer) error {
	payload, err := json.Marshal(pullRequestMerge{SHA: expectedHead})
	if err != nil {
		return err
	}
	status, err := callGitHubAPI(client, token, http.MethodPut, pullRequestPath(repo, number)+"/merge", payload)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GitHub rejected the app merge (HTTP %d)", status)
	}
	fmt.Fprintf(os.Stderr, "merge: pull_request=%d merged\n", number)
	return nil
}

func callGitHubAPI(client httpDoer, token, method, path string, payload []byte) (int, error) {
	request, err := http.NewRequest(method, apiURL+path, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := client.Do(request.WithContext(commandContext))
	if err != nil {
		return 0, errors.New("GitHub pull request API request failed")
	}
	defer response.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20)); err != nil {
		return 0, errors.New("could not read GitHub pull request API response")
	}
	return response.StatusCode, nil
}

func pullRequestPath(repo string, number int64) string {
	return "/repos/" + repo + "/pulls/" + strconv.FormatInt(number, 10)
}
