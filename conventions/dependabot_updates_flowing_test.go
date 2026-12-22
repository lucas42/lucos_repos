package conventions

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var flowingTestNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type fakeRun struct {
	title, conclusion string
	daysAgo           int
}

type fakePR struct {
	ref     string
	daysAgo int
}

type flowingServerOpts struct {
	dependabotYML string // empty = file not found
	runs          []fakeRun
	prs           []fakePR
	runsStatus    int // 0 = 200
}

func flowingServer(t *testing.T, o flowingServerOpts) *httptest.Server {
	t.Helper()
	ts := func(d int) string { return flowingTestNow.AddDate(0, 0, -d).Format(time.RFC3339) }
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/lucas42/test_repo/contents/.github/dependabot.yml":
			if o.dependabotYML == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(o.dependabotYML)), "encoding": "base64"})
		case "/repos/lucas42/test_repo/actions/runs":
			if o.runsStatus != 0 {
				w.WriteHeader(o.runsStatus)
				w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
				return
			}
			size := 100
			var page int
			fmt.Sscan(r.URL.Query().Get("page"), &page)
			var out []map[string]string
			for i, run := range o.runs {
				if i/size != page-1 {
					continue
				}
				out = append(out, map[string]string{"path": dependabotRunsPath, "display_title": run.title + " - Update #1", "status": "completed", "conclusion": run.conclusion, "run_started_at": ts(run.daysAgo)})
			}
			json.NewEncoder(w).Encode(map[string]any{"workflow_runs": out})
		case "/repos/lucas42/test_repo/pulls":
			var out []map[string]any
			for _, pr := range o.prs {
				out = append(out, map[string]any{"user": map[string]string{"login": "dependabot[bot]"}, "head": map[string]string{"ref": pr.ref}, "created_at": ts(pr.daysAgo)})
			}
			json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func runFlowing(t *testing.T, o flowingServerOpts) ConventionResult {
	t.Helper()
	srv := flowingServer(t, o)
	defer srv.Close()
	dependabotNow = func() time.Time { return flowingTestNow }
	defer func() { dependabotNow = time.Now }()
	for _, c := range All() {
		if c.ID == "dependabot-updates-flowing" {
			return c.Check(RepoContext{Name: "lucas42/test_repo", GitHubToken: "x", GitHubBaseURL: srv.URL})
		}
	}
	t.Fatal("convention not registered")
	return ConventionResult{}
}

const flowingNpmDaily = "updates:\n  - package-ecosystem: npm\n    directory: /\n    schedule:\n      interval: daily\n"

// fillerRuns returns n runs for an entry that isn't in the config, to push
// later runs onto the second page.
func fillerRuns(n int) []fakeRun {
	var rs []fakeRun
	for i := 0; i < n; i++ {
		rs = append(rs, fakeRun{"docker in /other", "success", 0})
	}
	return rs
}

func npmRuns(conclusions ...string) []fakeRun {
	var rs []fakeRun
	for i, c := range conclusions {
		rs = append(rs, fakeRun{"npm_and_yarn in /.", c, i})
	}
	return rs
}

func TestDependabotUpdatesFlowing(t *testing.T) {
	cases := []struct {
		name     string
		opts     flowingServerOpts
		wantPass bool
		wantErr  bool
		contains string
	}{
		{"no dependabot.yml does not apply", flowingServerOpts{}, true, false, "does not apply"},
		{"healthy: latest run succeeded", flowingServerOpts{dependabotYML: flowingNpmDaily, runs: npmRuns("success", "failure", "failure")}, true, false, ""},
		{"two failures then success is healthy", flowingServerOpts{dependabotYML: flowingNpmDaily, runs: npmRuns("failure", "failure", "success")}, true, false, ""},
		{"stalled: 3 failures and no PR", flowingServerOpts{dependabotYML: flowingNpmDaily, runs: npmRuns("failure", "failure", "failure")}, false, false, "npm_and_yarn in /: last 3 scheduled runs failed"},
		{"3 failures but PR since oldest run is healthy", flowingServerOpts{dependabotYML: flowingNpmDaily, runs: npmRuns("failure", "failure", "failure"),
			prs: []fakePR{{"dependabot/npm_and_yarn/minor-and-patch-abc", 1}}}, true, false, ""},
		{"3 failures and PR older than the runs still fails", flowingServerOpts{dependabotYML: flowingNpmDaily, runs: npmRuns("failure", "failure", "failure"),
			prs: []fakePR{{"dependabot/npm_and_yarn/minor-and-patch-abc", 5}}}, false, false, "no Dependabot PR opened since"},
		{"fewer than K runs: single failure with no PR fails", flowingServerOpts{dependabotYML: flowingNpmDaily, runs: npmRuns("failure")}, false, false, "last 3 scheduled runs failed"},
		{"security-update runs don't count towards K", flowingServerOpts{dependabotYML: flowingNpmDaily,
			runs: append([]fakeRun{{"npm_and_yarn in / for glob, minimatch", "success", 0}}, npmRuns("failure", "failure", "failure")...)}, false, false, "last 3 scheduled runs failed"},
		{"no scheduled run within 2x interval + 1 day", flowingServerOpts{dependabotYML: flowingNpmDaily, runs: []fakeRun{{"npm_and_yarn in /.", "success", 4}}}, false, false, "no scheduled run in the last 3 days"},
		{"entry with no runs at all fails", flowingServerOpts{dependabotYML: flowingNpmDaily}, false, false, "no scheduled run"},
		{"runs for entries removed from config are ignored", flowingServerOpts{dependabotYML: flowingNpmDaily,
			runs: append(npmRuns("success"), fakeRun{"docker in /.", "failure", 0}, fakeRun{"docker in /.", "failure", 1}, fakeRun{"docker in /.", "failure", 2})}, true, false, ""},
		{"weekly entry tolerates 14 days", flowingServerOpts{dependabotYML: strings.Replace(flowingNpmDaily, "daily", "weekly", 1), runs: []fakeRun{{"npm_and_yarn in /.", "success", 14}}}, true, false, ""},
		{"403 is an error, not a pass", flowingServerOpts{dependabotYML: flowingNpmDaily, runsStatus: 403}, false, true, ""},
		{"unsupported interval is an error", flowingServerOpts{dependabotYML: strings.Replace(flowingNpmDaily, "daily", "quarterly", 1)}, false, true, ""},
		{"pagination reaches runs beyond the first page", flowingServerOpts{dependabotYML: flowingNpmDaily,
			runs: append(fillerRuns(100), npmRuns("failure", "failure", "success")...)}, true, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runFlowing(t, tc.opts)
			if (res.Err != nil) != tc.wantErr {
				t.Fatalf("Err = %v, wantErr %v", res.Err, tc.wantErr)
			}
			if !tc.wantErr && res.Pass != tc.wantPass {
				t.Fatalf("Pass = %v (%s), want %v", res.Pass, res.Detail, tc.wantPass)
			}
			if tc.contains != "" && !strings.Contains(res.Detail, tc.contains) {
				t.Errorf("detail %q does not contain %q", res.Detail, tc.contains)
			}
		})
	}
}

func TestDependabotUpdatesFlowingDirectoryAttribution(t *testing.T) {
	yml := "updates:\n  - package-ecosystem: npm\n    directories: [/, /explore]\n    schedule:\n      interval: daily\n"
	failing := func(dir string) []fakeRun {
		var rs []fakeRun
		for i := 0; i < 3; i++ {
			rs = append(rs, fakeRun{"npm_and_yarn in " + dir, "failure", i})
		}
		return rs
	}
	// A healthy root must not mask a broken /explore sibling.
	res := runFlowing(t, flowingServerOpts{dependabotYML: yml,
		runs: append(append([]fakeRun{{"npm_and_yarn in /.", "success", 0}}, failing("/./explore")...)),
		prs:  []fakePR{{"dependabot/npm_and_yarn/minor-and-patch-abc", 0}, {"dependabot/npm_and_yarn/@scope/pkg-1.2", 0}}})
	if res.Err != nil || res.Pass || !strings.Contains(res.Detail, "npm_and_yarn in /explore") || strings.Contains(res.Detail, "npm_and_yarn in /:") {
		t.Fatalf("expected only /explore to fail, got pass=%v err=%v detail=%q", res.Pass, res.Err, res.Detail)
	}
	// A PR whose branch carries the directory clears that entry.
	res = runFlowing(t, flowingServerOpts{dependabotYML: yml,
		runs: append([]fakeRun{{"npm_and_yarn in /.", "success", 0}}, failing("/explore")...),
		prs:  []fakePR{{"dependabot/npm_and_yarn/explore/minor-and-patch-abc", 0}}})
	if !res.Pass {
		t.Fatalf("expected pass, got %q", res.Detail)
	}
}

// A newly added entry has had no scheduled run, so running this on a PR would fail the PR which adds it.
func TestDependabotUpdatesFlowingIsScheduledOnly(t *testing.T) {
	for _, c := range All() {
		if c.ID == "dependabot-updates-flowing" {
			if !c.ScheduledOnly {
				t.Error("should be ScheduledOnly")
			}
			return
		}
	}
	t.Fatal("convention dependabot-updates-flowing not registered")
}
