package conventions

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// manifestRepoServer serves a tree of the given paths and, unless empty, a dependabot.yml.
func manifestRepoServer(t *testing.T, dependabot string, paths ...string) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/git/trees/HEAD"):
			tree := gitTreeResponse{}
			for _, p := range paths {
				tree.Tree = append(tree.Tree, gitTreeEntry{Path: p, Type: "blob"})
			}
			json.NewEncoder(w).Encode(tree)
		case strings.HasSuffix(r.URL.Path, "/contents/.github/dependabot.yml") && dependabot != "":
			w.Write(composeFixture(dependabot))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func dependabotEntry(ecosystem, dirs string) string {
	return "updates:\n  - package-ecosystem: " + ecosystem + "\n    " + dirs + "\n"
}

func TestManifestCoverage(t *testing.T) {
	npmRoot := dependabotEntry("npm", "directory: /")
	tests := []struct {
		name       string
		dependabot string
		paths      []string
		pass       bool
		detail     string
	}{
		{"covered at root", npmRoot, []string{"package.json"}, true, ""},
		{"no dependabot.yml", "", []string{"package.json"}, true, "dependabot-configured"},
		{"no entry for ecosystem", npmRoot, []string{"composer.json"}, false, `composer.json (needs composer entry for "/")`},
		{"wrong directory", dependabotEntry("bundler", "directory: /"), []string{"src/Gemfile"}, false, `needs bundler entry for "/src"`},
		{"directory needs no slashes", dependabotEntry("pip", "directory: sync/"), []string{"sync/pyproject.toml"}, true, ""},
		{"plural directories", dependabotEntry("pip", `directories: ["/", "/info"]`), []string{"Pipfile", "info/requirements-dev.txt"}, true, ""},
		{"directory glob", dependabotEntry("npm", `directories: ["/apps/*"]`), []string{"apps/web/package.json"}, true, ""},
		{"root entry doesn't cover npm subdirectory", npmRoot, []string{"package.json", "ux/package.json"}, false, "ux/package.json"},
		{"excluded paths", npmRoot, []string{"test/a/requirements.txt", "web/node_modules/x/package.json", "vendor/composer.json", "a/fixtures/go.mod", "tests/Gemfile", "testdata/mix.exs"}, true, ""},
		{"file merely named test", npmRoot, []string{"testing/go.mod"}, false, "testing/go.mod"},
		{"gradle subproject", dependabotEntry("gradle", "directory: /"), []string{"settings.gradle.kts", "app/build.gradle.kts"}, true, ""},
		{"gradle entry without root build", dependabotEntry("gradle", "directory: /"), []string{"app/build.gradle"}, false, "app/build.gradle"},
		{"maven module", dependabotEntry("maven", "directory: /java"), []string{"java/pom.xml", "java/a/b/pom.xml"}, true, ""},
		{"unparseable dependabot.yml", "updates: [\n", nil, false, "Failed to parse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkManifestCoverage(repoCtx(manifestRepoServer(t, tt.dependabot, tt.paths...)))
			if got.Err != nil {
				t.Fatalf("unexpected error: %v", got.Err)
			}
			if got.Pass != tt.pass || !strings.Contains(got.Detail, tt.detail) {
				t.Errorf("got pass=%v detail=%q, want pass=%v containing %q", got.Pass, got.Detail, tt.pass, tt.detail)
			}
		})
	}
}

func TestManifestCoverageAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	if got := checkManifestCoverage(repoCtx(server)); got.Err == nil {
		t.Errorf("expected an error result, got pass=%v detail=%q", got.Pass, got.Detail)
	}
}
