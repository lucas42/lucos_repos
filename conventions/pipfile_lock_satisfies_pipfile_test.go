package conventions

import "testing"

func TestLockMismatches(t *testing.T) {
	lock := `{"default": {"pyjwt": {"version": "==2.10.1"}, "lucos-client": {"version": "==1.0.3"}, "fromgit": {"git": "x", "ref": "abc"}},
		"develop": {"pytest": {"version": "==8.3.0"}}}`
	cases := []struct {
		pipfile string
		want    int
	}{
		{"[packages]\nPyJWT = \"*\"\nlucos_client = \">=1.0\"\nfromgit = {git = \"x\"}", 0},
		{"[packages]\npyjwt = {version = \"~=2.10\", extras = [\"crypto\"]}", 0},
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
