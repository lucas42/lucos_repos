package conventions

import (
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strings"
)

const fullVersionID = "dockerfile-base-images-full-version"

// Images which don't publish versions with three parts (besides distroless).
var imagesWithoutFullVersions = []string{"debian", "ubuntu", "typesense/typesense"}

var (
	threePartVersion = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`)
	buildArgRef      = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}?`)
)

// isThirdPartyPath reports whether a file is inside someone else's vendored code.
func isThirdPartyPath(filePath string) bool {
	dirs := strings.Split(path.Dir(filePath), "/")
	return slices.Contains(dirs, "node_modules") || slices.Contains(dirs, "vendor")
}

// baseImages returns the image of each FROM instruction, skipping scratch, earlier
// stages and images supplied wholly by the caller. Build args take their defaults.
func baseImages(content []byte) []string {
	args := map[string]string{}
	stages := map[string]bool{"scratch": true}
	expand := func(word string) string {
		return buildArgRef.ReplaceAllStringFunc(word, func(ref string) string {
			m := buildArgRef.FindStringSubmatch(ref)
			if value, ok := args[m[1]]; ok {
				return value
			}
			if m[2] != "" {
				return m[2]
			}
			return ref
		})
	}

	var images []string
	seenFrom := false
	for _, line := range strings.Split(string(content), "\n") {
		words := strings.Fields(line)
		if len(words) < 2 {
			continue
		}
		// Only ARGs before the first FROM can be used in a FROM.
		if strings.EqualFold(words[0], "ARG") && !seenFrom {
			if name, value, ok := strings.Cut(words[1], "="); ok {
				args[name] = expand(strings.Trim(value, `"'`))
			}
			continue
		}
		if !strings.EqualFold(words[0], "FROM") {
			continue
		}
		seenFrom = true
		words = words[1:]
		for len(words) > 0 && strings.HasPrefix(words[0], "--") {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		image := expand(words[0])
		// An argument with no default leaves no version here for Dependabot to update.
		if !stages[strings.ToLower(image)] && buildArgRef.FindString(image) != image {
			images = append(images, image)
		}
		if len(words) >= 3 && strings.EqualFold(words[1], "AS") {
			stages[strings.ToLower(words[2])] = true
		}
	}
	return images
}

// hasFullVersion reports whether an image reference is acceptably precise.
func hasFullVersion(image string) bool {
	if strings.Contains(image, "@sha256:") {
		return true
	}
	name, tag := image, ""
	// A colon before the last slash is a registry port, not a tag.
	if colon := strings.LastIndex(image, ":"); colon > strings.LastIndex(image, "/") {
		name, tag = image[:colon], image[colon+1:]
	}
	name = strings.TrimPrefix(strings.TrimPrefix(name, "docker.io/"), "library/")
	if slices.Contains(imagesWithoutFullVersions, name) || strings.HasPrefix(name, "gcr.io/distroless/") {
		return true
	}
	return threePartVersion.MatchString(tag)
}

func checkBaseImageVersions(repo RepoContext) ConventionResult {
	base := repo.GitHubBaseURL
	if base == "" {
		base = GitHubBaseURL
	}
	result := func(pass bool, detail string) ConventionResult {
		return ConventionResult{Convention: fullVersionID, Pass: pass, Detail: detail}
	}
	errored := func(step string, err error) ConventionResult {
		slog.Warn("Convention check failed", "convention", fullVersionID, "repo", repo.Name, "step", step, "error", err)
		return ConventionResult{Convention: fullVersionID, Err: fmt.Errorf("%s: %w", step, err)}
	}

	tree, err := GitHubRepoTreeFromBase(base, repo.GitHubToken, repo.Name, repo.Client, repo.Ref)
	if err != nil {
		return errored("fetch-tree", err)
	}
	if tree.Truncated {
		return errored("fetch-tree", fmt.Errorf("git tree response was truncated for %s", repo.Name))
	}

	var findings []string
	for _, entry := range tree.Tree {
		if entry.Type != "blob" || !isDockerfilePath(entry.Path) || isThirdPartyPath(entry.Path) {
			continue
		}
		content, err := GitHubBlobContent(base, repo.GitHubToken, repo.Name, entry.SHA, repo.Client)
		if err != nil {
			return errored("fetch-dockerfile", err)
		}
		for _, image := range baseImages(content) {
			if !hasFullVersion(image) {
				findings = append(findings, fmt.Sprintf("%s: `%s`", entry.Path, image))
			}
		}
	}

	if len(findings) > 0 {
		return result(false, "Base images without a full version: "+strings.Join(findings, "; "))
	}
	return result(true, "Every base image gives a full version")
}

func init() {
	Register(Convention{
		ID: fullVersionID,
		Description: "Every base image in every Dockerfile gives a version with at least three parts (e.g. `python:3.15.3-alpine`) " +
			"or is pinned by digest, unless the image doesn't publish such versions",
		Rationale: "With only part of a version, such as `python:3.15` or `node:26-alpine`, Dependabot has no patch number " +
			"to update, so patch releases only arrive when the image happens to be rebuilt.",
		Guidance: "Write the same version in full, e.g. `FROM node:26.15.1-alpine`, or add an exact build with `@sha256:…`.\n\n" +
			"Exempt, as they publish no three-part versions: Debian, Ubuntu, Typesense and distroless images. " +
			"Not checked: `scratch`, earlier build stages, an image which is wholly a build argument with no default, images named in `docker-compose.yml`, and files under `node_modules` or `vendor`.",
		Check: checkBaseImageVersions,
	})
}
