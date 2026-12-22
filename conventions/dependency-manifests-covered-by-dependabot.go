package conventions

import (
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const manifestCoverageID = "dependency-manifests-covered-by-dependabot"

// manifestEcosystems maps manifest filenames (path.Match patterns) to Dependabot ecosystems.
var manifestEcosystems = []struct{ pattern, ecosystem string }{
	{"package.json", "npm"},
	{"Pipfile", "pip"},
	{"pyproject.toml", "pip"},
	{"requirements*.txt", "pip"},
	{"go.mod", "gomod"},
	{"Cargo.toml", "cargo"},
	{"pom.xml", "maven"},
	{"build.gradle", "gradle"},
	{"build.gradle.kts", "gradle"},
	{"composer.json", "composer"},
	{"Gemfile", "bundler"},
	{"mix.exs", "mix"},
}

// Third-party code and test fixtures aren't shipped dependencies.
var unshippedDirs = []string{"node_modules", "vendor", "test", "tests", "testdata", "fixtures"}

// Multi-project builds are updated from the root, identified by one of these files.
var multiProjectRootFiles = map[string][]string{
	"gradle": {"build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"},
	"maven":  {"pom.xml"},
}

func manifestEcosystem(filePath string) string {
	for _, m := range manifestEcosystems {
		if ok, _ := path.Match(m.pattern, path.Base(filePath)); ok {
			return m.ecosystem
		}
	}
	return ""
}

func isUnshippedPath(filePath string) bool {
	return slices.ContainsFunc(strings.Split(path.Dir(filePath), "/"), func(segment string) bool {
		return slices.Contains(unshippedDirs, segment)
	})
}

// normaliseDependabotDir turns "api", "/api/" and "." into "/api", "/api" and "/".
func normaliseDependabotDir(dir string) string {
	return path.Clean("/" + dir)
}

// dirCovered reports whether any of the entry directories (which may be globs) covers dir.
func dirCovered(entryDirs []string, dir string) bool {
	return slices.ContainsFunc(entryDirs, func(entryDir string) bool {
		ok, _ := path.Match(normaliseDependabotDir(entryDir), dir)
		return ok
	})
}

func manifestCovered(ecosystem, dir string, entryDirs []string, files map[string]bool) bool {
	if dirCovered(entryDirs, dir) {
		return true
	}
	for ancestor := dir; ancestor != "/"; {
		ancestor = path.Dir(ancestor)
		if !dirCovered(entryDirs, ancestor) {
			continue
		}
		for _, rootFile := range multiProjectRootFiles[ecosystem] {
			if files[strings.TrimPrefix(path.Join(ancestor, rootFile), "/")] {
				return true
			}
		}
	}
	return false
}

func checkManifestCoverage(repo RepoContext) ConventionResult {
	base := repo.GitHubBaseURL
	if base == "" {
		base = GitHubBaseURL
	}
	result := func(pass bool, detail string) ConventionResult {
		return ConventionResult{Convention: manifestCoverageID, Pass: pass, Detail: detail}
	}
	errored := func(step string, err error) ConventionResult {
		slog.Warn("Convention check failed", "convention", manifestCoverageID, "repo", repo.Name, "step", step, "error", err)
		return ConventionResult{Convention: manifestCoverageID, Err: fmt.Errorf("%s: %w", step, err)}
	}

	content, err := GitHubFileContentFromBase(base, repo.GitHubToken, repo.Name, dependabotPath, repo.Client, repo.Ref)
	if err != nil {
		return errored("fetch-dependabot", err)
	}
	if content == nil {
		return result(true, "No dependabot.yml; reported by dependabot-configured")
	}
	var config dockerUpdaterDependabotConfig
	if err := yaml.Unmarshal(content, &config); err != nil {
		return result(false, fmt.Sprintf("Failed to parse dependabot.yml: %v", err))
	}
	entryDirs := map[string][]string{}
	for _, u := range config.Updates {
		entryDirs[u.PackageEcosystem] = append(entryDirs[u.PackageEcosystem], u.coveredDirectories()...)
	}

	tree, err := GitHubRepoTreeFromBase(base, repo.GitHubToken, repo.Name, repo.Client, repo.Ref)
	if err != nil {
		return errored("fetch-tree", err)
	}
	if tree.Truncated {
		return errored("fetch-tree", fmt.Errorf("git tree response was truncated for %s", repo.Name))
	}
	files := map[string]bool{}
	for _, entry := range tree.Tree {
		if entry.Type == "blob" {
			files[entry.Path] = true
		}
	}

	var uncovered []string
	for _, entry := range tree.Tree {
		ecosystem := manifestEcosystem(entry.Path)
		if entry.Type != "blob" || ecosystem == "" || isUnshippedPath(entry.Path) {
			continue
		}
		dir := normaliseDependabotDir(path.Dir(entry.Path))
		if !manifestCovered(ecosystem, dir, entryDirs[ecosystem], files) {
			uncovered = append(uncovered, fmt.Sprintf("%s (needs %s entry for %q)", entry.Path, ecosystem, dir))
		}
	}

	if len(uncovered) > 0 {
		return result(false, "Dependency manifests with no Dependabot entry: "+strings.Join(uncovered, "; "))
	}
	return result(true, "Every non-Docker dependency manifest is covered by a Dependabot entry")
}

func init() {
	Register(Convention{
		ID:          manifestCoverageID,
		Description: "Every non-Docker dependency manifest is covered by a `.github/dependabot.yml` entry",
		Rationale: "A manifest with no Dependabot entry never gets version updates, and nothing reports it: " +
			"no PR is raised and no run fails. Docker is left to `docker-dependabot-updater-present`.",
		Guidance: "Add an entry to `.github/dependabot.yml` for the manifest's ecosystem and directory, or correct " +
			"the `directory` of the existing entry. Each entry needs the `allow` and `groups` blocks which " +
			"`dependabot-configured` requires.",
		Check: checkManifestCoverage,
	})
}
