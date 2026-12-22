package conventions

import (
	"strings"
	"testing"
)

func TestUnfrozenInstalls(t *testing.T) {
	cases := []struct {
		dockerfile string
		want       int
	}{
		{"RUN pipenv sync", 0},
		{"RUN pipenv sync --dev", 0},
		{"RUN npm ci --omit=dev", 0},
		{"RUN pip install pipenv==2026.7.1", 0},
		{"RUN npm install -g corepack && npm ci", 0},
		{"RUN npm run build", 0},
		{"# RUN npm install\nCMD [\"npm\", \"start\"]", 0},
		{"RUN composer install && go mod download", 0},
		{"RUN npm --prefix ui run install", 0},
		{"RUN npm --prefix ui ci", 0},
		{"RUN npm --prefix ui install", 1},
		{"RUN npm --silent install", 1},
		{"RUN npm --prefix=ui install", 1},
		{"RUN pipenv --python 3.13 install", 1},
		{"RUN pipenv install", 1},
		{"RUN pipenv install --system --deploy", 1},
		{"RUN pip install pipenv && pipenv install --system", 1},
		{"RUN PIPENV_VENV_IN_PROJECT=1 pipenv install", 1},
		{"RUN pipenv lock && pipenv sync", 1},
		{"RUN npm install", 1},
		{"RUN npm i; npm add left-pad", 2},
		{"RUN apt-get update && \\\n    # comment\n    npm \\\n    install", 1},
		{"run [\"npm\", \"install\"]", 1},
		{"RUN (cd ui && npm install)", 1},
	}
	for _, tc := range cases {
		if got := unfrozenInstalls([]byte(tc.dockerfile)); len(got) != tc.want {
			t.Errorf("%q: got %q, want %d findings", tc.dockerfile, got, tc.want)
		}
	}
}

func TestComposeDockerfilePath(t *testing.T) {
	cases := map[string]interface{}{
		"Dockerfile":          ".",
		"ingestor/Dockerfile": "./ingestor",
		"api/Dockerfile":      map[string]interface{}{"context": ".", "dockerfile": "api/Dockerfile"},
		"web/Dockerfile.prod": map[string]interface{}{"context": "web", "dockerfile": "Dockerfile.prod"},
		"worker/Dockerfile":   map[string]interface{}{"context": "./worker"},
	}
	for want, build := range cases {
		if got := composeDockerfilePath(build); got != want {
			t.Errorf("%v: got %q, want %q", build, got, want)
		}
	}
}

func TestFrozenInstallConvention(t *testing.T) {
	compose := "services:\n  app:\n    build: ./app\n  test:\n    build: ./test\n    profiles: [test]\n"
	for dockerfile, wantPass := range map[string]bool{"RUN npm ci": true, "RUN npm install": false} {
		server := serverWithFiles(map[string][]byte{
			"/repos/lucas42/test_repo/contents/docker-compose.yml": composeFixture(compose),
			"/repos/lucas42/test_repo/contents/app/Dockerfile":     composeFixture(dockerfile),
		})
		res := checkFrozenInstall(RepoContext{Name: "lucas42/test_repo", GitHubBaseURL: server.URL})
		server.Close()
		if res.Err != nil || res.Pass != wantPass {
			t.Fatalf("%q: Pass = %v, Err = %v (%s)", dockerfile, res.Pass, res.Err, res.Detail)
		}
		if !wantPass && !strings.Contains(res.Detail, "app/Dockerfile: `npm install`") {
			t.Errorf("unexpected detail %q", res.Detail)
		}
	}
}
