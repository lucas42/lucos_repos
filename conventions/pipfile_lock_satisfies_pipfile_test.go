package conventions

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLockMismatches(t *testing.T) {
	lock := `{"default": {"pyjwt": {"version": "==2.10.1"}, "lucos-client": {"version": "==1.0.3"}, "psycopg": {"version": "==3.2.0", "extras": ["c"]}, "fromgit": {"git": "x", "ref": "abc"}},
		"develop": {"pytest": {"version": "==8.3.0"}}}`
	cases := []struct {
		pipfile string
		want    int
	}{
		{"[packages]\nPyJWT = \"*\"\nlucos_client = \">=1.0\"\nfromgit = {git = \"x\"}", 0},
		{"[packages]\npyjwt = {version = \"~=2.10\", extras = [\"crypto\"]}", 1},
		{"[packages]\npsycopg = {version = \"*\", extras = [\"C\"]}", 0},
		{"[packages]\npyjwt = \"==2.*\"\n[dev-packages]\npytest = \">=8,<9\"", 0},
		{"[dev-packages]\npyjwt = \"*\"", 0},
		{"[packages]\npyjwt = \">=2.11\"", 1},
		{"[packages]\npyjwt = \"==2.10.0\"\nrequests = \"*\"", 2},
		{"[packages]\npytest = \"*\"", 1},
		{"[packages]\npyjwt = \"latest\"", 1},
	}
	for _, tc := range cases {
		got, err := lockMismatches([]byte(tc.pipfile), []byte(lock))
		if err != nil || len(got) != tc.want {
			t.Errorf("%q: got %q (err %v), want %d mismatches", tc.pipfile, got, err, tc.want)
		}
	}
}

func TestPipfileLockConvention(t *testing.T) {
	tree := gitTreeResponse{}
	for _, p := range []string{"api/Pipfile", "api/Pipfile.lock", "unlocked/Pipfile", "tests/Pipfile", "tests/Pipfile.lock"} {
		tree.Tree = append(tree.Tree, gitTreeEntry{Path: p, Type: "blob"})
	}
	treeJSON, _ := json.Marshal(tree)
	for locked, wantPass := range map[string]bool{"==2.10.1": true, "==1.0.0": false} {
		// Only api/ is served, so fetching a skipped Pipfile would fail to parse.
		server := serverWithFiles(map[string][]byte{
			"/repos/lucas42/test_repo/git/trees/HEAD":            treeJSON,
			"/repos/lucas42/test_repo/contents/api/Pipfile":      composeFixture("[packages]\npyjwt = \">=2\""),
			"/repos/lucas42/test_repo/contents/api/Pipfile.lock": composeFixture(`{"default": {"pyjwt": {"version": "` + locked + `"}}}`),
		})
		res := checkPipfileLocks(repoCtx(server))
		server.Close()
		if res.Err != nil || res.Pass != wantPass {
			t.Fatalf("%q: Pass = %v, Err = %v (%s)", locked, res.Pass, res.Err, res.Detail)
		}
		if !wantPass && !strings.Contains(res.Detail, "api/Pipfile: [packages] pyjwt requires") {
			t.Errorf("unexpected detail %q", res.Detail)
		}
	}
}
