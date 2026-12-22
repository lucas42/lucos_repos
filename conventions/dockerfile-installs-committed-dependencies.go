package conventions

import (
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const frozenInstallID = "dockerfile-installs-committed-dependencies"

// composeDockerfilePath returns the repo path of a built service's Dockerfile.
// Unlike dockerfilePathForBuild, it resolves `dockerfile` relative to `context`.
func composeDockerfilePath(build interface{}) string {
	if v, ok := build.(map[string]interface{}); ok {
		context, _ := v["context"].(string)
		dockerfile, _ := v["dockerfile"].(string)
		if dockerfile == "" {
			dockerfile = "Dockerfile"
		}
		return path.Join(context, dockerfile)
	}
	return path.Clean(dockerfilePathForBuild(build))
}

// dockerfileRunCommands returns each shell command from a Dockerfile's RUN
// instructions, as a list of words. Handles line continuations, chained
// commands and the exec (JSON array) form.
func dockerfileRunCommands(content []byte) [][]string {
	var instructions []string
	current := ""
	for _, line := range strings.Split(string(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasSuffix(trimmed, "\\") {
			current += strings.TrimSuffix(trimmed, "\\") + " "
			continue
		}
		instructions = append(instructions, current+trimmed)
		current = ""
	}
	instructions = append(instructions, current)

	separators := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n")
	quoting := strings.NewReplacer(`"`, " ", `'`, " ", "[", " ", "]", " ", ",", " ", "(", " ", ")", " ")
	var commands [][]string
	for _, instruction := range instructions {
		words := strings.Fields(instruction)
		if len(words) < 2 || !strings.EqualFold(words[0], "RUN") {
			continue
		}
		script := strings.Join(words[1:], " ")
		if strings.HasPrefix(script, "[") {
			script = strings.ReplaceAll(script, ",", " ")
		}
		for _, command := range strings.Split(separators.Replace(script), "\n") {
			commands = append(commands, strings.Fields(quoting.Replace(command)))
		}
	}
	return commands
}

// subcommand returns the first non-flag word following tool, or "" if the
// command doesn't run tool.
func subcommand(words []string, tool string) string {
	start := slices.Index(words, tool)
	if start == -1 {
		return ""
	}
	for _, word := range words[start+1:] {
		if !strings.HasPrefix(word, "-") {
			return word
		}
	}
	return ""
}

// unfrozenInstalls returns the commands in a Dockerfile which can install
// something other than what the repo's lockfile records.
func unfrozenInstalls(content []byte) []string {
	var found []string
	for _, words := range dockerfileRunCommands(content) {
		switch subcommand(words, "pipenv") {
		case "install", "update", "upgrade", "lock":
			found = append(found, strings.Join(words, " "))
			continue
		}
		switch subcommand(words, "npm") {
		case "install", "i", "add", "update":
			// Global tool installs aren't governed by the repo's lockfile.
			if !slices.Contains(words, "-g") && !slices.Contains(words, "--global") {
				found = append(found, strings.Join(words, " "))
			}
		}
	}
	return found
}

func checkFrozenInstall(repo RepoContext) ConventionResult {
	base := repo.GitHubBaseURL
	if base == "" {
		base = GitHubBaseURL
	}
	result := func(pass bool, detail string) ConventionResult {
		return ConventionResult{Convention: frozenInstallID, Pass: pass, Detail: detail}
	}
	errored := func(step string, err error) ConventionResult {
		slog.Warn("Convention check failed", "convention", frozenInstallID, "repo", repo.Name, "step", step, "error", err)
		return ConventionResult{Convention: frozenInstallID, Err: fmt.Errorf("%s: %w", step, err)}
	}

	composeContent, err := GitHubFileContentFromBase(base, repo.GitHubToken, repo.Name, "docker-compose.yml", repo.Client, repo.Ref)
	if err != nil {
		return errored("fetch-compose", err)
	}
	if composeContent == nil {
		return result(true, "docker-compose.yml not found; convention does not apply")
	}
	var compose composeFile
	if err := yaml.Unmarshal(composeContent, &compose); err != nil {
		return result(false, fmt.Sprintf("Failed to parse docker-compose.yml: %v", err))
	}

	var paths []string
	for _, svc := range compose.Services {
		if svc.Build != nil && !isTestProfileService(svc) {
			paths = append(paths, composeDockerfilePath(svc.Build))
		}
	}
	slices.Sort(paths)

	var findings []string
	for _, dockerfile := range slices.Compact(paths) {
		content, err := GitHubFileContentFromBase(base, repo.GitHubToken, repo.Name, dockerfile, repo.Client, repo.Ref)
		if err != nil {
			return errored("fetch-dockerfile", err)
		}
		if content == nil {
			return result(false, dockerfile+" not found")
		}
		for _, command := range unfrozenInstalls(content) {
			findings = append(findings, fmt.Sprintf("%s: `%s`", dockerfile, command))
		}
	}

	if len(findings) > 0 {
		return result(false, "Installs which can differ from what's committed: "+strings.Join(findings, "; "))
	}
	return result(true, "Built Dockerfiles only install committed dependencies")
}

func init() {
	Register(Convention{
		ID:          frozenInstallID,
		Description: "Every Dockerfile built by docker-compose installs exactly the committed dependencies: `pipenv sync`, not `pipenv install`; `npm ci`, not `npm install`",
		Rationale: "`pipenv install` and `npm install` re-resolve whenever the lockfile and manifest disagree, silently. " +
			"The image then contains packages which nobody reviewed and git doesn't describe, bypassing the review gate Dependabot exists to provide.",
		Guidance: "Replace `pipenv install` with `pipenv sync` (`pipenv sync --dev` in test stages), and `npm install` with `npm ci`. " +
			"Both need a committed lockfile which the Dockerfile copies in first. If there's no `package-lock.json`, generate and commit one.\n\n" +
			"Global tool installs (`npm install -g`) are allowed. Dockerfiles which no `docker-compose.yml` service builds aren't checked.",
		Check:     checkFrozenInstall,
	})
}
