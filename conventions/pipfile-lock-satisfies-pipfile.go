package conventions

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	pep440 "github.com/aquasecurity/go-pep440-version"
)

const pipfileLockID = "pipfile-lock-satisfies-pipfile"

type pipfile struct {
	Packages    map[string]interface{} `toml:"packages"`
	DevPackages map[string]interface{} `toml:"dev-packages"`
}

type lockedPackage struct {
	Version string   `json:"version"`
	Extras  []string `json:"extras"`
}

type pipfileLock struct {
	Default map[string]lockedPackage `json:"default"`
	Develop map[string]lockedPackage `json:"develop"`
}

var pep503Separators = regexp.MustCompile(`[-_.]+`)

// canonicalPackageName normalises a Python package name as PEP 503 does.
func canonicalPackageName(name string) string {
	return strings.ToLower(pep503Separators.ReplaceAllString(name, "-"))
}

// declaredSpecifier returns the version specifier of a Pipfile entry, or ""
// if it doesn't constrain the version (including git, path and file entries).
func declaredSpecifier(value interface{}) string {
	if table, ok := value.(map[string]interface{}); ok {
		value = table["version"]
	}
	specifier, _ := value.(string)
	if specifier == "*" {
		return ""
	}
	return specifier
}

// missingExtras returns the extras a Pipfile entry declares which the locked
// package wasn't locked with.
func missingExtras(value interface{}, locked []string) []string {
	table, _ := value.(map[string]interface{})
	declared, _ := table["extras"].([]interface{})
	have := map[string]bool{}
	for _, extra := range locked {
		have[canonicalPackageName(extra)] = true
	}
	var missing []string
	for _, entry := range declared {
		if extra, ok := entry.(string); ok && !have[canonicalPackageName(extra)] {
			missing = append(missing, extra)
		}
	}
	return missing
}

// lockMismatches returns the ways the locked set fails to satisfy the Pipfile.
func lockMismatches(pipfileContent, lockContent []byte) ([]string, error) {
	var declared pipfile
	if err := toml.Unmarshal(pipfileContent, &declared); err != nil {
		return nil, fmt.Errorf("failed to parse Pipfile: %w", err)
	}
	var lock pipfileLock
	if err := json.Unmarshal(lockContent, &lock); err != nil {
		return nil, fmt.Errorf("failed to parse Pipfile.lock: %w", err)
	}
	canonical := func(packages map[string]lockedPackage) map[string]lockedPackage {
		out := map[string]lockedPackage{}
		for name, locked := range packages {
			out[canonicalPackageName(name)] = locked
		}
		return out
	}
	runtime, develop := canonical(lock.Default), canonical(lock.Develop)

	var mismatches []string
	check := func(section string, packages map[string]interface{}, locks ...map[string]lockedPackage) {
		for _, name := range slices.Sorted(maps.Keys(packages)) {
			var locked lockedPackage
			found := false
			for _, lock := range locks {
				if locked, found = lock[canonicalPackageName(name)]; found {
					break
				}
			}
			if !found {
				mismatches = append(mismatches, fmt.Sprintf("%s %s is not in the lockfile", section, name))
				continue
			}
			if missing := missingExtras(packages[name], locked.Extras); len(missing) > 0 {
				mismatches = append(mismatches, fmt.Sprintf("%s %s was locked without the extras %q", section, name, missing))
			}
			specifier := declaredSpecifier(packages[name])
			if specifier == "" || locked.Version == "" {
				continue
			}
			constraint, err := pep440.NewSpecifiers(specifier, pep440.WithPreRelease(true))
			if err != nil {
				mismatches = append(mismatches, fmt.Sprintf("%s %s has an unreadable version %q", section, name, specifier))
				continue
			}
			version, err := pep440.Parse(strings.TrimLeft(locked.Version, "="))
			if err != nil || !constraint.Check(version) {
				mismatches = append(mismatches, fmt.Sprintf("%s %s requires %q but the lockfile has %q", section, name, specifier, locked.Version))
			}
		}
	}
	check("[packages]", declared.Packages, runtime)
	check("[dev-packages]", declared.DevPackages, develop, runtime)
	return mismatches, nil
}

func checkPipfileLocks(repo RepoContext) ConventionResult {
	base := repo.GitHubBaseURL
	if base == "" {
		base = GitHubBaseURL
	}
	result := func(pass bool, detail string) ConventionResult {
		return ConventionResult{Convention: pipfileLockID, Pass: pass, Detail: detail}
	}
	errored := func(step string, err error) ConventionResult {
		slog.Warn("Convention check failed", "convention", pipfileLockID, "repo", repo.Name, "step", step, "error", err)
		return ConventionResult{Convention: pipfileLockID, Err: fmt.Errorf("%s: %w", step, err)}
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

	var findings []string
	for _, entry := range tree.Tree {
		lockPath := entry.Path + ".lock"
		// Without a lockfile there's nothing to compare, and `pipenv sync` fails loudly.
		if entry.Type != "blob" || path.Base(entry.Path) != "Pipfile" || !files[lockPath] || isUnshippedPath(entry.Path) {
			continue
		}
		manifest, err := GitHubFileContentFromBase(base, repo.GitHubToken, repo.Name, entry.Path, repo.Client, repo.Ref)
		if err != nil {
			return errored("fetch-pipfile", err)
		}
		lock, err := GitHubFileContentFromBase(base, repo.GitHubToken, repo.Name, lockPath, repo.Client, repo.Ref)
		if err != nil {
			return errored("fetch-lockfile", err)
		}
		mismatches, err := lockMismatches(manifest, lock)
		if err != nil {
			mismatches = []string{err.Error()}
		}
		for _, mismatch := range mismatches {
			findings = append(findings, entry.Path+": "+mismatch)
		}
	}

	if len(findings) > 0 {
		return result(false, "Pipfile.lock doesn't satisfy Pipfile: "+strings.Join(findings, "; "))
	}
	return result(true, "Every Pipfile.lock satisfies its Pipfile")
}

func init() {
	Register(Convention{
		ID:          pipfileLockID,
		Description: "Every `Pipfile.lock` satisfies the package names, versions and extras in its `Pipfile`",
		Rationale: "`pipenv sync` installs the lockfile without checking it against the Pipfile, so a Pipfile edited without re-locking " +
			"silently installs the old set. This checks the packages and versions directly, rather than pipenv's checksum, which differs between pipenv versions.",
		Guidance: "Re-lock with `pipenv lock` and commit the updated `Pipfile.lock`.\n\n" +
			"Not checked: a `Pipfile` with no `Pipfile.lock`; `Pipfile`s under " + "`" + strings.Join(unshippedDirs, "`, `") + "` directories; " +
			"and the version of any package with no version constraint or no locked version (such as git or path dependencies).",
		Check: checkPipfileLocks,
	})
}
