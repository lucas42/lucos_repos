package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"lucos_repos/conventions"
)

type InfoResponse struct {
	System         string            `json:"system"`
	Checks         map[string]Check  `json:"checks"`
	Metrics        map[string]Metric `json:"metrics"`
	CI             map[string]string `json:"ci"`
	Icon           string            `json:"icon"`
	NetworkOnly    bool              `json:"network_only"`
	ShowOnHomepage bool              `json:"show_on_homepage"`
	StartURL       string            `json:"start_url"`
	Title          string            `json:"title"`
}

type Check struct {
	OK         bool   `json:"ok"`
	TechDetail string `json:"techDetail"`
	Debug      string `json:"debug,omitempty"`
}

type Metric struct {
	Value      float64 `json:"value"`
	TechDetail string  `json:"techDetail"`
}

func main() {
	// CLI subcommand dispatch: "conventions" prints the generated convention
	// catalogue (docs/conventions.md) to stdout. Regenerate that file with:
	//   go run ./src conventions > docs/conventions.md
	if len(os.Args) > 1 && os.Args[1] == "conventions" {
		fmt.Print(conventions.RenderCatalogue())
		return
	}

	// The default client, which the GitHub and configy calls use, never times out
	// on its own.  A hung call would otherwise hold up every later rerun.
	http.DefaultClient.Timeout = 30 * time.Second

	// CLI subcommand dispatch: "audit --dry-run" and "audit diff".
	if len(os.Args) > 1 && os.Args[1] == "audit" {
		auditArgs := os.Args[2:]
		if len(auditArgs) > 0 && auditArgs[0] == "diff" {
			// audit diff --baseline <file> --candidate <file> [--fetched-at <ts>] [--branch <name>]
			fs := flag.NewFlagSet("audit diff", flag.ExitOnError)
			baseline := fs.String("baseline", "", "path to baseline JSON file (required)")
			candidate := fs.String("candidate", "", "path to candidate JSON file (required)")
			fetchedAt := fs.String("fetched-at", "", "timestamp when baseline was fetched (optional)")
			branch := fs.String("branch", "", "name of PR branch (optional)")
			if err := fs.Parse(auditArgs[1:]); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			if *baseline == "" || *candidate == "" {
				fmt.Fprintf(os.Stderr, "error: --baseline and --candidate are required\n")
				fs.Usage()
				os.Exit(1)
			}
			runAuditDiff(*baseline, *candidate, *fetchedAt, *branch)
			return
		}

		// audit [--dry-run]
		fs := flag.NewFlagSet("audit", flag.ExitOnError)
		dryRun := fs.Bool("dry-run", false, "run without creating issues; output findings as JSON")
		if err := fs.Parse(auditArgs); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		if *dryRun {
			runAuditDryRun()
			return
		}
		fmt.Fprintf(os.Stderr, "usage: lucos_repos audit --dry-run\n       lucos_repos audit diff --baseline <file> --candidate <file>\n")
		os.Exit(1)
	}

	port := os.Getenv("PORT")
	if port == "" {
		slog.Error("Environment variable `PORT` not set")
		os.Exit(2)
	}

	system := os.Getenv("SYSTEM")
	if system == "" {
		system = "lucos_repos"
	}

	githubAuth, err := NewGitHubAuthClient("GITHUB_APP_ID", "GITHUB_APP_PEM")
	if err != nil {
		slog.Error("Failed to initialise GitHub App authentication", "error", err)
		os.Exit(2)
	}

	// The lucos-architecture-writer App is scoped to lucas42/lucos_architecture_models
	// only, and is only installed in production — there is no dev counterpart
	// (see #446). Its absence is non-fatal: generateAndCommitC4 reports it as a
	// c4-model schedule-tracker failure (#445) rather than crashing the whole service.
	var c4WriteAuth *GitHubAuthClient
	if os.Getenv("LUCOS_ARCHITECTURE_WRITER_APP_ID") == "" || os.Getenv("LUCOS_ARCHITECTURE_WRITER_PEM") == "" {
		slog.Warn("LUCOS_ARCHITECTURE_WRITER_APP_ID/LUCOS_ARCHITECTURE_WRITER_PEM not set; C4 write-back to lucos_architecture_models will be skipped")
	} else {
		c4WriteAuth, err = NewGitHubAuthClient("LUCOS_ARCHITECTURE_WRITER_APP_ID", "LUCOS_ARCHITECTURE_WRITER_PEM")
		if err != nil {
			slog.Error("Failed to initialise lucos-architecture-writer GitHub App authentication; C4 write-back will be skipped", "error", err)
		}
	}

	dbPath := "/data/lucos_repos.db"
	db, err := OpenDB(dbPath)
	if err != nil {
		slog.Error("Failed to open database", "path", dbPath, "error", err)
		os.Exit(2)
	}
	defer db.Close()

	// Sync all registered conventions into the database on startup.
	for _, c := range conventions.All() {
		if err := db.UpsertConvention(c.ID, c.Description); err != nil {
			slog.Warn("Failed to sync convention to database", "convention", c.ID, "error", err)
		}
	}
	slog.Info("Conventions synced to database", "count", len(conventions.All()))

	sweeper := NewAuditSweeper(db, githubAuth, system)
	sweeper.scheduleTrackerEndpoint = os.Getenv("SCHEDULE_TRACKER_ENDPOINT")
	sweeper.c4WriteAuth = c4WriteAuth
	sweeper.Start()

	prSweeper := NewPRSweeper(githubAuth, db)
	prSweeper.Start()

	mux := http.NewServeMux()

	mux.HandleFunc("GET /", newDashboardHandler(db, sweeper))
	mux.HandleFunc("GET /prs", newPRDashboardHandler(prSweeper))

	mux.HandleFunc("GET /lucos_navbar.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		http.ServeFile(w, r, "/app/lucos_navbar.js")
	})

	mux.HandleFunc("GET /icon", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		http.ServeFile(w, r, "/app/icon.png")
	})

	mux.HandleFunc("GET /_info", func(w http.ResponseWriter, r *http.Request) {
		_, tokenErr := githubAuth.GetInstallationToken()
		githubAuthCheck := Check{
			OK:         tokenErr == nil,
			TechDetail: "Checks whether a valid GitHub App installation token can be obtained",
		}
		if tokenErr != nil {
			slog.Warn("GitHub auth check failed", "error", tokenErr)
			githubAuthCheck.Debug = tokenErr.Error()
		}

		// Probe the database with a minimal query.
		dbCheck := Check{
			TechDetail: "Checks whether the SQLite database is accessible",
		}
		dbErr := db.Ping()
		dbCheck.OK = dbErr == nil
		if dbErr != nil {
			slog.Warn("Database check failed", "error", dbErr)
			dbCheck.Debug = dbErr.Error()
		}


		prData := prSweeper.Data()
		staleDependabotCheck := newStaleDependabotCheck(prData)

		// Compute seconds since last audit sweep for the metrics field.
		completedAt, _ := sweeper.Status()
		secondsSinceLastSweepMetric := Metric {
			Value: -1,
			TechDetail: "The number of seconds since an audit sweep was last completed.  (Minus one if it hasn't yet completed)",
		}
		if !completedAt.IsZero() {
			secondsSinceLastSweepMetric.Value = time.Since(completedAt).Seconds()
		}

		// Compute seconds since last PR sweep for the metrics field.
		secondsSinceLastPRSweepMetric := Metric {
			Value: -1,
			TechDetail: "The number of seconds since a PR sweep was last completed.  (Minus one if it hasn't yet completed)",
		}
		if !prData.LastFetchAt.IsZero() {
			secondsSinceLastPRSweepMetric.Value = time.Since(prData.LastFetchAt).Seconds()
		}

		info := InfoResponse{
			System: system,
			Checks: map[string]Check {
				"github-auth":          githubAuthCheck,
				"database":             dbCheck,
				"stale-dependabot-prs": staleDependabotCheck,
			},
			Metrics: map[string]Metric {
				"seconds_since_last_sweep":    secondsSinceLastSweepMetric,
				"seconds_since_last_pr_sweep": secondsSinceLastPRSweepMetric,
			},
			CI: map[string]string{
				"circle": "gh/lucas42/lucos_repos",
			},
			Icon:           "/icon",
			NetworkOnly:    true,
			ShowOnHomepage: true,
			StartURL:       "/",
			Title:          "Repos",
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(info); err != nil {
			logResponseWriteError("Failed to encode /_info response", err)
		}
	})

	mux.HandleFunc("GET /api/status/", newSingleRepoStatusHandler(db))
	mux.HandleFunc("POST /api/rerun", newRerunHandler(db, githubAuth, githubAPIBaseURL, configyBaseURL))
	mux.HandleFunc("POST /api/sweep", newSweepHandler(sweeper))
	mux.HandleFunc("POST /api/pr-sweep", newPRSweepHandler(prSweeper))
	oidcValidator := NewGitHubOIDCValidator("lucas42")
	mux.HandleFunc("POST /api/audit/", newAuditHandler(db, githubAuth, githubAPIBaseURL, configyBaseURL, oidcValidator))

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		report, err := db.GetStatusReport()
		if err != nil {
			slog.Error("Failed to build status report", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(report); err != nil {
			logResponseWriteError("Failed to encode /api/status response", err)
		}
	})

	slog.Info("Server listening", "port", port)
	if err := http.ListenAndServe(":"+port, mux); err != nil {
		slog.Error("Server failed", "error", err)
		os.Exit(1)
	}
}

// newStaleDependabotCheck builds the stale-dependabot-prs check from the last completed PR sweep.
func newStaleDependabotCheck(prData PRDashboardData) Check {
	check := Check{
		TechDetail: fmt.Sprintf("Checks whether any Dependabot PRs have been open for more than %.0f hours without being merged", staleDependabotThreshold.Hours()),
	}
	if prData.LastFetchAt.IsZero() {
		check.OK = true
		check.Debug = "No PR sweep has completed yet"
	} else if len(prData.StaleDependabotPRs) == 0 {
		check.OK = true
		check.Debug = "No stale Dependabot PRs found"
	} else {
		oldest := prData.StaleDependabotPRs[0]
		check.Debug = fmt.Sprintf(
			"%d unmerged Dependabot PR(s) open for more than %.0fh; oldest: %s#%d (open since %s)",
			len(prData.StaleDependabotPRs),
			staleDependabotThreshold.Hours(),
			oldest.Repo, oldest.Number,
			oldest.CreatedAt.UTC().Format(time.RFC3339),
		)
	}
	return check
}
