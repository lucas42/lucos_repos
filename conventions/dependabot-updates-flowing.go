package conventions

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	neturl "net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	dependabotRunsPath    = "dynamic/dependabot/dependabot-updates"
	dependabotStallRuns   = 3  // K: consecutive failed scheduled runs that make an entry a candidate for "stalled"
	dependabotMaxRunPages = 30 // safety cap on pagination per repo
)

// dependabotNow is the clock used by the convention; tests override it.
var dependabotNow = time.Now

type flowingConfig struct {
	Updates []flowingEntry `yaml:"updates"`
}

type flowingEntry struct {
	PackageEcosystem string   `yaml:"package-ecosystem"`
	Directory        string   `yaml:"directory"`
	Directories      []string `yaml:"directories"`
	Schedule         struct {
		Interval string `yaml:"interval"`
	} `yaml:"schedule"`
}

// flowingKey identifies a dependabot.yml entry as it appears in run titles
// and branch names: the run-title ecosystem name plus a cleaned directory.
type flowingKey struct{ eco, dir string }

func (k flowingKey) String() string { return k.eco + " in " + k.dir }

type flowingTarget struct {
	key          flowingKey
	intervalDays int
}

type flowingRun struct {
	started    time.Time
	conclusion string
}

// dependabotRunEcosystem maps a dependabot.yml package-ecosystem to the name
// used in workflow run titles and branch names.
func dependabotRunEcosystem(eco string) string {
	switch eco {
	case "npm":
		return "npm_and_yarn"
	case "gomod":
		return "go_modules"
	case "mix":
		return "hex"
	}
	return strings.ReplaceAll(eco, "-", "_")
}

func dependabotCleanDir(dir string) string {
	return path.Clean("/" + dir)
}

// dependabotIntervalDays returns the schedule.interval in days (daily=1,
// weekly=7, monthly=30); ok is false for intervals the check can't evaluate.
func dependabotIntervalDays(interval string) (int, bool) {
	switch interval {
	case "daily":
		return 1, true
	case "weekly":
		return 7, true
	case "monthly":
		return 30, true
	}
	return 0, false
}

// Scheduled runs have no " for <deps>" clause; security-update runs do.
var dependabotRunTitle = regexp.MustCompile(`^(\S+) in (\S+?)( for .+)? - Update #\d+$`)

type actionsRun struct {
	Path       string `json:"path"`
	Title      string `json:"display_title"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunStarted string `json:"run_started_at"`
	CreatedAt  string `json:"created_at"`
}

func (r actionsRun) startTime() time.Time {
	for _, s := range []string{r.RunStarted, r.CreatedAt} {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func flowingGet(client *http.Client, token, url, what string, out any) error {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return fmt.Errorf("failed to build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := clientOrDefault(client).Do(req)
	if err != nil {
		return fmt.Errorf("GitHub API request failed: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return unexpectedStatusErr(resp, what)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("failed to decode %s: %w", what, err)
	}
	return nil
}

// fetchScheduledRuns pages through recent Dependabot update runs (newest
// first) until every target has K runs inside its own window, the window is
// exhausted, or the page cap is hit.
func fetchScheduledRuns(base string, repo RepoContext, targets map[flowingKey]flowingTarget, now time.Time) (map[flowingKey][]flowingRun, error) {
	maxDays := 0
	for _, t := range targets {
		if w := (dependabotStallRuns + 1) * t.intervalDays; w > maxDays {
			maxDays = w
		}
	}
	since := now.AddDate(0, 0, -maxDays).UTC().Format("2006-01-02")
	runs := map[flowingKey][]flowingRun{}

	for page := 1; page <= dependabotMaxRunPages; page++ {
		q := neturl.Values{"event": {"dynamic"}, "created": {">=" + since}, "per_page": {"100"}, "page": {fmt.Sprint(page)}}
		url := fmt.Sprintf("%s/repos/%s/actions/runs?%s", base, repo.Name, q.Encode())
		var body struct {
			WorkflowRuns []actionsRun `json:"workflow_runs"`
		}
		if err := flowingGet(repo.Client, repo.GitHubToken, url, "for workflow runs in "+repo.Name, &body); err != nil {
			return nil, err
		}
		for _, r := range body.WorkflowRuns {
			if r.Path != dependabotRunsPath {
				continue
			}
			m := dependabotRunTitle.FindStringSubmatch(r.Title)
			if m == nil || m[3] != "" {
				continue
			}
			key := flowingKey{m[1], dependabotCleanDir(m[2])}
			t, ok := targets[key]
			if !ok {
				continue
			}
			started := r.startTime()
			if started.Before(now.AddDate(0, 0, -(dependabotStallRuns+1)*t.intervalDays)) {
				continue
			}
			conclusion := r.Conclusion
			if r.Status != "completed" {
				conclusion = "in_progress" // counts as "ran" for rule 2, not towards K
			}
			runs[key] = append(runs[key], flowingRun{started, conclusion})
		}
		done := len(body.WorkflowRuns) < 100
		if !done {
			done = true
			for k := range targets {
				if len(runs[k]) < dependabotStallRuns {
					done = false
					break
				}
			}
		}
		if done {
			break
		}
	}
	for k := range runs {
		sort.Slice(runs[k], func(i, j int) bool { return runs[k][i].started.After(runs[k][j].started) })
	}
	return runs, nil
}

// attributeDependabotBranch maps a dependabot/<eco>/<rest> branch to the
// configured directory it belongs to: longest configured directory prefix
// wins, otherwise root.
func attributeDependabotBranch(rest string, dirs []string) string {
	best := "/"
	bestLen := 0
	for _, d := range dirs {
		if d == "/" {
			continue
		}
		prefix := strings.TrimPrefix(d, "/") + "/"
		if strings.HasPrefix(rest, prefix) && len(prefix) > bestLen {
			best, bestLen = d, len(prefix)
		}
	}
	return best
}

// latestDependabotPRs returns, per entry, the creation time of the newest
// Dependabot PR (any state), paging back until PRs are older than earliest.
func latestDependabotPRs(base string, repo RepoContext, targets map[flowingKey]flowingTarget, earliest time.Time) (map[flowingKey]time.Time, error) {
	dirsByEco := map[string][]string{}
	for k := range targets {
		dirsByEco[k.eco] = append(dirsByEco[k.eco], k.dir)
	}
	latest := map[flowingKey]time.Time{}
	for page := 1; page <= dependabotMaxRunPages; page++ {
		url := fmt.Sprintf("%s/repos/%s/pulls?state=all&sort=created&direction=desc&per_page=100&page=%d", base, repo.Name, page)
		var prs []struct {
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			Head struct {
				Ref string `json:"ref"`
			} `json:"head"`
			CreatedAt time.Time `json:"created_at"`
		}
		if err := flowingGet(repo.Client, repo.GitHubToken, url, "for pull requests in "+repo.Name, &prs); err != nil {
			return nil, err
		}
		for _, pr := range prs {
			if pr.User.Login != "dependabot[bot]" || !strings.HasPrefix(pr.Head.Ref, "dependabot/") {
				continue
			}
			eco, rest, ok := strings.Cut(strings.TrimPrefix(pr.Head.Ref, "dependabot/"), "/")
			if !ok || len(dirsByEco[eco]) == 0 {
				continue
			}
			key := flowingKey{eco, attributeDependabotBranch(rest, dirsByEco[eco])}
			if _, ok := targets[key]; ok && pr.CreatedAt.After(latest[key]) {
				latest[key] = pr.CreatedAt
			}
		}
		if len(prs) < 100 || prs[len(prs)-1].CreatedAt.Before(earliest) {
			break
		}
	}
	return latest, nil
}

func init() {
	const id = "dependabot-updates-flowing"
	Register(Convention{
		ID:          id,
		Description: "Every entry in .github/dependabot.yml is actually producing updates: not stalled (repeated failed runs and no PRs) and not silently absent from the schedule",
		Rationale: "A repo whose Dependabot updates have silently stopped can't receive security fixes, and nothing else tells us. " +
			"A failed run alone isn't a signal: healthy repos routinely have failed scheduled runs (one package that can't be updated) while their other updates merge daily. " +
			"What distinguishes \"one package can't update\" from \"nothing can update\" is whether a pull request came out. " +
			"An entry is stalled when its last 3 scheduled runs all failed and no Dependabot PR has been opened for it since the oldest of them started. " +
			"An entry is also unhealthy if it has had no scheduled run at all within twice its interval plus a day (e.g. invalid config or Dependabot paused), which a runs-only check would pass vacuously. " +
			"If the check could not read the runs (e.g. a private repo the audit App can't see), it reports an error rather than a pass.",
		Guidance: "Open the repo's Insights → Dependency graph → Dependabot tab and read the failing run's log for the entry named in the failure detail. Causes seen so far:\n\n" +
			"- **Tooling-version mismatch inherited from the repo.** Dependabot picks up versions from files like `.nvmrc`; a stale one (e.g. Node 21 while the Dockerfile is on Node 26) makes the updater crash. Update the stale file. (A guard for this latent cause is tracked in lucas42/lucos_repos#562.)\n" +
			"- **An entry pointing at a directory with no manifest** (e.g. a `docker` entry in a repo with no Dockerfile, failing with `dependency_file_not_found`). Delete the entry from `.github/dependabot.yml`.\n\n" +
			"For \"no scheduled run\" failures, check that `.github/dependabot.yml` is valid and that Dependabot isn't paused for the repo.",
		// Judges Dependabot's run history, which reflects main's config: a PR can't have affected it,
		// and a newly added entry has no run yet.
		ScheduledOnly: true,
		Check: func(repo RepoContext) ConventionResult {
			base := repo.GitHubBaseURL
			if base == "" {
				base = GitHubBaseURL
			}
			fail := func(step string, err error) ConventionResult {
				slog.Warn("Convention check failed", "convention", id, "repo", repo.Name, "step", step, "error", err)
				return ConventionResult{Convention: id, Err: err}
			}

			content, err := GitHubFileContentFromBase(base, repo.GitHubToken, repo.Name, dependabotPath, repo.Client, repo.Ref)
			if err != nil {
				return fail("fetch-dependabot", fmt.Errorf("error fetching %s: %w", dependabotPath, err))
			}
			if content == nil {
				return ConventionResult{Convention: id, Pass: true, Detail: "no dependabot.yml; convention does not apply"}
			}
			var cfg flowingConfig
			if err := yaml.Unmarshal(content, &cfg); err != nil {
				return fail("parse-dependabot", fmt.Errorf("error parsing %s: %w", dependabotPath, err))
			}

			targets := map[flowingKey]flowingTarget{}
			for _, e := range cfg.Updates {
				days, ok := dependabotIntervalDays(e.Schedule.Interval)
				if !ok {
					return fail("parse-interval", fmt.Errorf("cannot evaluate %s entry with schedule.interval %q", e.PackageEcosystem, e.Schedule.Interval))
				}
				dirs := e.Directories
				if len(dirs) == 0 {
					dirs = []string{e.Directory}
				}
				for _, d := range dirs {
					if strings.ContainsAny(d, "*?[") {
						return fail("parse-directory", fmt.Errorf("cannot evaluate %s entry with glob directory %q", e.PackageEcosystem, d))
					}
					key := flowingKey{dependabotRunEcosystem(e.PackageEcosystem), dependabotCleanDir(d)}
					if prev, ok := targets[key]; !ok || days < prev.intervalDays {
						targets[key] = flowingTarget{key, days}
					}
				}
			}
			if len(targets) == 0 {
				return ConventionResult{Convention: id, Pass: true, Detail: "dependabot.yml has no update entries"}
			}

			now := dependabotNow()
			runs, err := fetchScheduledRuns(base, repo, targets, now)
			if err != nil {
				return fail("fetch-runs", err)
			}

			var problems []string
			stalled := map[flowingKey]time.Time{} // key → start of oldest of the failed runs
			keys := make([]flowingKey, 0, len(targets))
			for k := range targets {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })

			for _, k := range keys {
				t := targets[k]
				rs := runs[k]
				if len(rs) == 0 || now.Sub(rs[0].started) > time.Duration(2*t.intervalDays+1)*24*time.Hour {
					problems = append(problems, fmt.Sprintf("%s: no scheduled run in the last %d days", k, 2*t.intervalDays+1))
					continue
				}
				var completed []flowingRun
				for _, r := range rs {
					if r.conclusion != "in_progress" {
						completed = append(completed, r)
					}
				}
				if len(completed) > dependabotStallRuns {
					completed = completed[:dependabotStallRuns]
				}
				if len(completed) == 0 {
					continue
				}
				allFailed := true
				for _, r := range completed {
					if r.conclusion != "failure" {
						allFailed = false
					}
				}
				if allFailed {
					stalled[k] = completed[len(completed)-1].started
				}
			}

			if len(stalled) > 0 {
				earliest := now
				for _, s := range stalled {
					if s.Before(earliest) {
						earliest = s
					}
				}
				latest, err := latestDependabotPRs(base, repo, targets, earliest)
				if err != nil {
					return fail("fetch-pulls", err)
				}
				for _, k := range keys {
					since, ok := stalled[k]
					if ok && !latest[k].After(since) {
						problems = append(problems, fmt.Sprintf("%s: last %d scheduled runs failed and no Dependabot PR opened since %s", k, dependabotStallRuns, since.UTC().Format("2006-01-02")))
					}
				}
			}

			if len(problems) == 0 {
				return ConventionResult{Convention: id, Pass: true, Detail: "all dependabot.yml entries are producing updates"}
			}
			return ConventionResult{Convention: id, Detail: strings.Join(problems, "; ")}
		},
	})
}
