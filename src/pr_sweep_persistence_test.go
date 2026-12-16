package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStaleDependabotCheck_EmptyDatabase(t *testing.T) {
	check := newStaleDependabotCheck(NewPRSweeper(nil, openTestDB(t)).Data())
	if !check.OK || check.Debug != "No PR sweep has completed yet" {
		t.Errorf("expected first-boot green, got %+v", check)
	}
}

func TestStaleDependabotCheck_SurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SavePRSweep(PRDashboardData{
		LastFetchAt:        time.Now(),
		StaleDependabotPRs: []StaleDependabotPR{{Repo: "lucas42/example", Number: 7, CreatedAt: time.Now().Add(-24 * time.Hour)}},
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	check := newStaleDependabotCheck(NewPRSweeper(nil, db).Data())
	if check.OK || !strings.Contains(check.Debug, "lucas42/example#7") {
		t.Errorf("expected persisted stale PR to be reported before any sweep, got %+v", check)
	}
}

func TestRunSweep_PersistsOnlyCompletedSweeps(t *testing.T) {
	fail := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`[]`))
	}))
	defer server.Close()

	db := openTestDB(t)
	p := NewPRSweeper(&GitHubAuthClient{cachedToken: "fake-token", tokenExpires: time.Now().Add(time.Hour)}, db)
	p.githubAPIBase = server.URL

	fail = true
	p.runSweep()
	if data, err := db.LoadPRSweep(); err != nil || !data.LastFetchAt.IsZero() {
		t.Fatalf("failed sweep should persist nothing, got %+v (err %v)", data, err)
	}

	fail = false
	p.runSweep()
	if data, err := db.LoadPRSweep(); err != nil || data.LastFetchAt.IsZero() {
		t.Fatalf("completed sweep should be persisted, got %+v (err %v)", data, err)
	}
}

func TestRunSweep_KeepsPreviousResultForRepoWhosePRListingFails(t *testing.T) {
	for name, failure := range map[string]func(http.ResponseWriter){
		"request error": func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) },
		"decode error":  func(w http.ResponseWriter) { w.Write([]byte(`not json`)) },
	} {
		t.Run(name, func(t *testing.T) {
			fail := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/users/lucas42/repos":
					w.Write([]byte(`[{"full_name":"lucas42/example"}]`))
				case "/repos/lucas42/example/pulls":
					if fail {
						failure(w)
						return
					}
					w.Write([]byte(`[{"number":7,"created_at":"2020-01-01T00:00:00Z","user":{"login":"dependabot[bot]"}}]`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			db := openTestDB(t)
			p := NewPRSweeper(&GitHubAuthClient{cachedToken: "fake-token", tokenExpires: time.Now().Add(time.Hour)}, db)
			p.githubAPIBase = server.URL

			p.runSweep()
			first := p.Data()
			if newStaleDependabotCheck(first).OK {
				t.Fatalf("expected red after first sweep, got %+v", first)
			}

			fail = true
			p.runSweep()
			second := p.Data()
			if !second.LastFetchAt.After(first.LastFetchAt) {
				t.Error("expected the second sweep to count as completed")
			}
			if check := newStaleDependabotCheck(second); check.OK || !strings.Contains(check.Debug, "lucas42/example#7") {
				t.Errorf("expected check to stay red, got %+v", check)
			}
			if len(second.Repos) != 1 || second.Repos[0] != first.Repos[0] {
				t.Errorf("expected counts to be carried forward, got %+v", second.Repos)
			}
			if stored, err := db.LoadPRSweep(); err != nil || len(stored.StaleDependabotPRs) != 1 {
				t.Errorf("expected carried-forward PR to be persisted, got %+v (err %v)", stored, err)
			}
		})
	}
}
