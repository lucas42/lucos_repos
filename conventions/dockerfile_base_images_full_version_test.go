package conventions

import (
	"slices"
	"strings"
	"testing"
)

func TestHasFullVersion(t *testing.T) {
	cases := map[string]bool{
		"python:3.15.3-alpine":                    true,
		"node:26.15.1-alpine":                     true,
		"erlang:29.2.0.0":                         true,
		"clojure:temurin-27-lein-2.13.1-bookworm": true,
		"eclipse-temurin:25.0.5.1_2-jdk-alpine":   true,
		"registry.example:5000/python:3.15.3":     true,
		"alpine:3.25@sha256:abc":                  true,
		"debian:bookworm-slim":                    true,
		"docker.io/library/ubuntu:24.04":          true,
		"typesense/typesense:29.0":                true,
		"gcr.io/distroless/static-debian12":       true,
		"python:3.15":                             false,
		"node:26-alpine":                          false,
		"golang:1.27":                             false,
		"nginx:alpine":                            false,
		"hugomods/hugo:latest":                    false,
		"alpine":                                  false,
		"registry.example:5000/python":            false,
		"maven:3.10-eclipse-temurin-25":           false,
		"${UNKNOWN}":                              false,
	}
	for image, want := range cases {
		if got := hasFullVersion(image); got != want {
			t.Errorf("%q: got %v, want %v", image, got, want)
		}
	}
}

func TestBaseImages(t *testing.T) {
	dockerfile := `ARG GO=1.27.1
ARG TAG
FROM --platform=$BUILDPLATFORM golang:${GO} AS Build
ARG GO=1
FROM build AS test
from node:${NODE:-26.1.0}-alpine
FROM scratch
FROM ${BASE_IMAGE}
# FROM commented:out
COPY --from=build /a /a
FROM python:$TAG`
	want := []string{"golang:1.27.1", "node:26.1.0-alpine", "python:$TAG"}
	if got := baseImages([]byte(dockerfile)); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestBaseImageVersionConvention(t *testing.T) {
	tree := []byte(`{"tree":[{"path":"Dockerfile","type":"blob","sha":"a"},{"path":"api/Dockerfile","type":"blob","sha":"b"},` +
		`{"path":"vendor/x/Dockerfile","type":"blob","sha":"missing"},{"path":"README.md","type":"blob","sha":"missing"}]}`)
	for apiImage, wantPass := range map[string]bool{"python:3.15.3": true, "python:3.15": false} {
		server := serverWithFiles(map[string][]byte{
			"/repos/lucas42/test_repo/git/trees/HEAD": tree,
			"/repos/lucas42/test_repo/git/blobs/a":    composeFixture("FROM alpine:3.22.1"),
			"/repos/lucas42/test_repo/git/blobs/b":    composeFixture("FROM " + apiImage),
		})
		res := checkBaseImageVersions(repoCtx(server))
		server.Close()
		if res.Err != nil || res.Pass != wantPass {
			t.Fatalf("%q: Pass = %v, Err = %v (%s)", apiImage, res.Pass, res.Err, res.Detail)
		}
		if !wantPass && !strings.Contains(res.Detail, "api/Dockerfile: `python:3.15`") {
			t.Errorf("unexpected detail %q", res.Detail)
		}
	}
}
