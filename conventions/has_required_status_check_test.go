package conventions

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHasRequiredStatusCheck(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    []byte
		pass    bool
		wantErr bool
	}{
		{"legacy contexts", http.StatusOK, branchProtectionFixture([]string{"ci/circleci: test"}), true, false},
		{"modern checks", http.StatusOK, branchProtectionFixtureWithChecks([]string{"test"}), true, false},
		{"none required", http.StatusOK, branchProtectionFixture([]string{}), false, false},
		{"no required_status_checks", http.StatusOK, []byte(`{"required_status_checks":null}`), false, false},
		{"unprotected branch", http.StatusNotFound, nil, false, false},
		{"API error", http.StatusInternalServerError, nil, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/lucas42/test_repo/branches/main/protection" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.WriteHeader(tt.status)
				w.Write(tt.body)
			}))
			defer server.Close()

			result := findConvention(t, "has-required-status-check").Check(repoCtx(server))
			if (result.Err != nil) != tt.wantErr {
				t.Fatalf("Err=%v, wantErr=%v", result.Err, tt.wantErr)
			}
			if result.Pass != tt.pass {
				t.Errorf("Pass=%v (%q), want %v", result.Pass, result.Detail, tt.pass)
			}
		})
	}
}
