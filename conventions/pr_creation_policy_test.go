package conventions

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPRCreationCollaboratorsOnly(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		pass    bool
		wantErr bool
	}{
		{"collaborators only", http.StatusOK, `{"pull_request_creation_policy":"collaborators_only"}`, true, false},
		{"anyone", http.StatusOK, `{"pull_request_creation_policy":"all"}`, false, false},
		{"field not returned", http.StatusOK, `{"full_name":"lucas42/test_repo"}`, false, true},
		{"no permission", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/lucas42/test_repo" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer server.Close()

			result := findConvention(t, "pr-creation-collaborators-only").Check(RepoContext{
				Name:          "lucas42/test_repo",
				GitHubToken:   "fake-token",
				Type:          RepoTypeUnconfigured,
				GitHubBaseURL: server.URL,
			})
			if result.Pass != tc.pass {
				t.Errorf("expected Pass=%v, got Detail=%q", tc.pass, result.Detail)
			}
			if (result.Err != nil) != tc.wantErr {
				t.Errorf("expected error=%v, got %v", tc.wantErr, result.Err)
			}
		})
	}
}
