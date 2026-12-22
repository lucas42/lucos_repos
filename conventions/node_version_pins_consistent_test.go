package conventions

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// nodeRepoServer serves a git tree and blobs for the given files; blob SHAs are the file paths.
func nodeRepoServer(t *testing.T, files map[string]string) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/git/trees/HEAD") {
			tree := gitTreeResponse{}
			for p := range files {
				tree.Tree = append(tree.Tree, gitTreeEntry{Path: p, Type: "blob", SHA: strings.ReplaceAll(p, "/", "~")})
			}
			json.NewEncoder(w).Encode(tree)
			return
		}
		_, sha, _ := strings.Cut(r.URL.Path, "/git/blobs/")
		content, ok := files[strings.ReplaceAll(sha, "~", "/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write(composeFixture(content))
	}))
	t.Cleanup(server.Close)
	return server
}

func ciWithImage(image string) string {
	return fmt.Sprintf("jobs:\n  test:\n    docker:\n      - image: %s\n", image)
}

func TestNodeVersionPins(t *testing.T) {
	const node26 = "FROM node:26-alpine\n"
	tests := []struct {
		name   string
		files  map[string]string
		pass   bool
		detail string
	}{
		{"all aligned", map[string]string{"Dockerfile": node26, ".nvmrc": "v26.1.0\n", ".circleci/config.yml": ciWithImage("cimg/node:26.15")}, true, "match the shipped Node 26"},
		{"no Node Dockerfile", map[string]string{"Dockerfile": "FROM golang:1.27\n", ".nvmrc": "21", ".circleci/config.yml": ciWithImage("node:21")}, true, "does not apply"},
		{"stale nvmrc", map[string]string{"Dockerfile": node26, "web/.nvmrc": "25\n"}, false, "web/.nvmrc pins Node 25"},
		{"nvmrc alias skipped", map[string]string{"Dockerfile": node26, ".nvmrc": "lts/*\n"}, true, ""},
		{"stale node CI image", map[string]string{"Dockerfile": node26, ".circleci/config.yml": ciWithImage("node:21-alpine")}, false, "uses node:21-alpine"},
		{"stale cimg CI image", map[string]string{"Dockerfile": node26, ".circleci/config.yml": ciWithImage("cimg/node:22.14")}, false, "uses cimg/node:22.14"},
		{"floating CI tag skipped", map[string]string{"Dockerfile": node26, ".circleci/config.yml": ciWithImage("cimg/node:current")}, true, ""},
		{"commented CI image ignored", map[string]string{"Dockerfile": node26, ".circleci/config.yml": "# image: node:21\n" + ciWithImage("node:26")}, true, ""},
		{"Dockerfiles disagree", map[string]string{"a/Dockerfile": node26, "b/Dockerfile": "FROM node:24-bookworm\n"}, false, "b/Dockerfile (Node 24)"},
		{"build stage counts", map[string]string{"Dockerfile": "FROM --platform=$BUILDPLATFORM node:24@sha256:abc AS build\nFROM nginx\n", ".nvmrc": "26"}, false, ".nvmrc pins Node 26"},
		{"unparseable CI config", map[string]string{"Dockerfile": node26, ".circleci/config.yml": "jobs: [\n"}, false, "Failed to parse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkNodeVersionPins(repoCtx(nodeRepoServer(t, tt.files)))
			if got.Err != nil {
				t.Fatalf("unexpected error: %v", got.Err)
			}
			if got.Pass != tt.pass || !strings.Contains(got.Detail, tt.detail) {
				t.Errorf("got pass=%v detail=%q, want pass=%v containing %q", got.Pass, got.Detail, tt.pass, tt.detail)
			}
		})
	}
}

func TestNodeVersionPinsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	if got := checkNodeVersionPins(repoCtx(server)); got.Err == nil {
		t.Errorf("expected an error result, got pass=%v detail=%q", got.Pass, got.Detail)
	}
}
