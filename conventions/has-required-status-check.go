package conventions

import (
	"fmt"
	"log/slog"
	"strings"
)

func init() {
	Register(Convention{
		ID:          "has-required-status-check",
		Description: "System repositories require at least one status check on main",
		Rationale: "With no required checks, a Dependabot PR merges as soon as it opens, before any tests have finished " +
			"(lucas42/.github#77 keeps that behaviour for repos with no CI on PRs). On a system, that ships untested updates.",
		Guidance: "In Settings → Branches → the protection rule for `main`, require the checks which already run on the repo's PRs. " +
			"If none do, add CI for PRs first.",
		AppliesTo: []RepoType{RepoTypeSystem},
		Check: func(repo RepoContext) ConventionResult {
			base := repo.GitHubBaseURL
			if base == "" {
				base = GitHubBaseURL
			}

			checks, err := GitHubRequiredStatusChecksFromBase(base, repo.GitHubToken, repo.Name, "main", repo.Client)
			if err != nil {
				slog.Warn("Convention check failed", "convention", "has-required-status-check", "repo", repo.Name, "error", err)
				return ConventionResult{
					Convention: "has-required-status-check",
					Err:        fmt.Errorf("error fetching branch protection for main: %w", err),
				}
			}
			if len(checks) == 0 {
				return ConventionResult{
					Convention: "has-required-status-check",
					Pass:       false,
					Detail:     "No required status checks on main (or the branch is unprotected)",
				}
			}
			return ConventionResult{
				Convention: "has-required-status-check",
				Pass:       true,
				Detail:     "Required status checks on main: " + strings.Join(checks, ", "),
			}
		},
	})
}
