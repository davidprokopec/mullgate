package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDashboardAccess(t *testing.T) {
	proxy, err := loadAuth("192.0.2.1", "")
	if err != nil {
		t.Fatal(err)
	}
	basic := access{password: "test-only-password"}
	for _, tc := range []struct {
		name                                 string
		auth                                 access
		peer, user, password, method, header string
		code                                 int
	}{
		{"missing credentials", basic, "", "", "", "GET", "", 401},
		{"password", basic, "", "", "test-only-password", "GET", "", 204},
		{"forged proxy", proxy, "192.0.2.2:40", "alice", "", "GET", "", 403},
		{"missing user", proxy, "192.0.2.1:40", "", "", "GET", "", 403},
		{"form", proxy, "192.0.2.1:40", "alice", "", "POST", "", 403},
		{"switch", proxy, "192.0.2.1:40", "alice", "", "POST", "1", 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "/api/switch", nil)
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-For", "192.0.2.1")
			r.Header.Set("X-Authentik-Username", tc.user)
			r.Header.Set("X-Mullgate", tc.header)
			if tc.password != "" {
				r.SetBasicAuth("admin", tc.password)
			}
			w := httptest.NewRecorder()
			tc.auth.protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })).ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("got %d want %d", w.Code, tc.code)
			}
		})
	}
}
