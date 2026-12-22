package conventions

import (
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const nodePinsID = "node-version-pins-consistent"

var (
	// Floating or parameterised tags (node:lts, node:${V}) deliberately don't match.
	dockerfileNodeFromRe = regexp.MustCompile(`(?im)^[ \t]*FROM[ \t]+(?:--\S+[ \t]+)*(?:docker\.io/(?:library/)?)?node:(\d+)`)
	ciNodeImageRe        = regexp.MustCompile(`^(?:docker\.io/(?:library/)?)?(?:cimg/)?node:(\d+)(?:[.\-@]|$)`)
	nvmrcMajorRe         = regexp.MustCompile(`^v?(\d+)(?:\.|$)`)
)

func isDockerfilePath(p string) bool {
	name := path.Base(p)
	if strings.HasSuffix(name, ".dockerignore") {
		return false
	}
	return name == "Dockerfile" || strings.HasPrefix(name, "Dockerfile.") || strings.HasSuffix(name, ".Dockerfile")
}

// nvmrcMajor returns the major pinned by an .nvmrc, or "" for aliases such as lts/*.
func nvmrcMajor(content []byte) string {
	for _, line := range strings.Split(string(content), "\n") {
		line, _, _ = strings.Cut(line, "#")
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if m := nvmrcMajorRe.FindStringSubmatch(line); m != nil {
			return m[1]
		}
		return ""
	}
	return ""
}

// ciNodeImages returns every `image:` value naming a numbered Node image, in document order.
func ciNodeImages(content []byte) (images []string, err error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				value := n.Content[i+1]
				if value.Kind == yaml.AliasNode {
					value = value.Alias
				}
				if n.Content[i].Value == "image" && ciNodeImageRe.MatchString(value.Value) && !slices.Contains(images, value.Value) {
					images = append(images, value.Value)
				}
			}
		}
		for _, child := range n.Content {
			walk(child)
		}
	}
	walk(&doc)
	return images, nil
}

func checkNodeVersionPins(repo RepoContext) ConventionResult {
	base := repo.GitHubBaseURL
	if base == "" {
		base = GitHubBaseURL
	}
	result := func(pass bool, detail string) ConventionResult {
		return ConventionResult{Convention: nodePinsID, Pass: pass, Detail: detail}
	}
	errored := func(step string, err error) ConventionResult {
		slog.Warn("Convention check failed", "convention", nodePinsID, "repo", repo.Name, "step", step, "error", err)
		return ConventionResult{Convention: nodePinsID, Err: fmt.Errorf("%s: %w", step, err)}
	}

	tree, err := GitHubRepoTreeFromBase(base, repo.GitHubToken, repo.Name, repo.Client, repo.Ref)
	if err != nil {
		return errored("fetch-tree", err)
	}
	if tree.Truncated {
		return errored("fetch-tree", fmt.Errorf("git tree response was truncated for %s", repo.Name))
	}
	fetch := func(entry gitTreeEntry) ([]byte, error) {
		return GitHubBlobContent(base, repo.GitHubToken, repo.Name, entry.SHA, repo.Client)
	}

	var dockerfiles []string
	var majors []string
	for _, entry := range tree.Tree {
		if entry.Type != "blob" || !isDockerfilePath(entry.Path) {
			continue
		}
		content, err := fetch(entry)
		if err != nil {
			return errored("fetch "+entry.Path, err)
		}
		var found []string
		for _, m := range dockerfileNodeFromRe.FindAllSubmatch(content, -1) {
			major := string(m[1])
			if !slices.Contains(found, major) {
				found = append(found, major)
			}
			if !slices.Contains(majors, major) {
				majors = append(majors, major)
			}
		}
		if len(found) > 0 {
			dockerfiles = append(dockerfiles, fmt.Sprintf("%s (Node %s)", entry.Path, strings.Join(found, ", ")))
		}
	}

	if len(majors) == 0 {
		return result(true, "No Dockerfile ships a numbered Node base image; convention does not apply")
	}
	if len(majors) > 1 {
		return result(false, "Dockerfiles disagree on the Node major: "+strings.Join(dockerfiles, "; "))
	}
	shipped := majors[0]

	var drifted []string
	for _, entry := range tree.Tree {
		if entry.Type != "blob" {
			continue
		}
		isNvmrc := path.Base(entry.Path) == ".nvmrc"
		if !isNvmrc && entry.Path != ".circleci/config.yml" {
			continue
		}
		content, err := fetch(entry)
		if err != nil {
			return errored("fetch "+entry.Path, err)
		}
		if isNvmrc {
			if major := nvmrcMajor(content); major != "" && major != shipped {
				drifted = append(drifted, fmt.Sprintf("%s pins Node %s", entry.Path, major))
			}
			continue
		}
		images, err := ciNodeImages(content)
		if err != nil {
			return result(false, fmt.Sprintf("Failed to parse %s: %v", entry.Path, err))
		}
		for _, image := range images {
			if ciNodeImageRe.FindStringSubmatch(image)[1] != shipped {
				drifted = append(drifted, fmt.Sprintf("%s uses %s", entry.Path, image))
			}
		}
	}

	if len(drifted) > 0 {
		return result(false, fmt.Sprintf("Dockerfiles ship Node %s, but: %s", shipped, strings.Join(drifted, "; ")))
	}
	return result(true, fmt.Sprintf("All Node version pins match the shipped Node %s", shipped))
}

func init() {
	Register(Convention{
		ID:          nodePinsID,
		Description: "Node version pins (`.nvmrc`, CircleCI Node images) match the Node major shipped by the repo's Dockerfiles, which must agree with each other",
		Rationale: "Dependabot's npm updater picks its Node version from `.nvmrc`. In lucos_loganne a stale `.nvmrc` " +
			"(Node 21, while the Dockerfile ran 26) crashed the updater and silently stopped all npm updates for about " +
			"10 days. CI images which drift from the Dockerfile test on a runtime that isn't the one shipped.",
		Guidance: "Set every `.nvmrc` and every `cimg/node:` / `node:` image in `.circleci/config.yml` to the same major " +
			"as the `FROM node:` lines in the repo's Dockerfiles. If the Dockerfiles themselves disagree, move them " +
			"to a single major first.",
		Check: checkNodeVersionPins,
	})
}
