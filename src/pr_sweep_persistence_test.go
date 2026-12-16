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
