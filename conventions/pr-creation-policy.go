package conventions

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
)

// requiredPRCreationPolicy is the value of GitHub's pull_request_creation_policy
// repository setting which stops non-collaborators opening pull requests.
const requiredPRCreationPolicy = "collaborators_only"

// GitHubPRCreationPolicyFromBase returns the repo's pull_request_creation_policy
// setting. client is the HTTP client to use (nil for http.DefaultClient).
func GitHubPRCreationPolicyFromBase(baseURL, token, repo string, client *http.Client) (string, error) {
	req, err := http.NewRequest("GET", fmt.Sprintf("%s/repos/%s", baseURL, repo), nil)
	if err != nil {
		return "", fmt.Errorf("failed to build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := clientOrDefault(client).Do(req)
	if err != nil {
		return "", fmt.Errorf("GitHub API request failed: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return "", unexpectedStatusErr(resp, fmt.Sprintf("fetching repository %s", repo))
	}
	var result struct {
		Policy string `json:"pull_request_creation_policy"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("failed to decode repository response for %s: %w", repo, err)
	}
	// A missing field means we couldn't check, not that the repo fails.
	if result.Policy == "" {
		return "", fmt.Errorf("repository response for %s had no pull_request_creation_policy field", repo)
	}
	return result.Policy, nil
}

func init() {
	Register(Convention{
		ID:          "pr-creation-collaborators-only",
		Description: "Only collaborators can open pull requests",
		Rationale:   "Unsolicited pull requests from outside accounts take up review time, can't be merged as they stand (CircleCI doesn't build forks) and put outside code in front of our tooling. See lucas42/lucos#354.",
		Guidance:    "Apply the setting via the GitHub API:\n\n```\nPATCH /repos/{owner}/{repo}\n{\"pull_request_creation_policy\": \"collaborators_only\"}\n```",
		Check: func(repo RepoContext) ConventionResult {
			base := repo.GitHubBaseURL
			if base == "" {
				base = GitHubBaseURL
			}

			policy, err := GitHubPRCreationPolicyFromBase(base, repo.GitHubToken, repo.Name, repo.Client)
			if err != nil {
				slog.Warn("Convention check failed", "convention", "pr-creation-collaborators-only", "repo", repo.Name, "error", err)
				return ConventionResult{
					Convention: "pr-creation-collaborators-only",
					Err:        fmt.Errorf("error checking pull request creation policy: %w", err),
				}
			}

			return ConventionResult{
				Convention: "pr-creation-collaborators-only",
				Pass:       policy == requiredPRCreationPolicy,
				Detail:     fmt.Sprintf("pull_request_creation_policy is %q, expected %q", policy, requiredPRCreationPolicy),
			}
		},
	})
}
