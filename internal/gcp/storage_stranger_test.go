package gcp

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/core"
)

// Google's JSON API lets every page in, which is safe where a page has no token.
// Here a caller without one may do everything, so a page on another site is not
// let in: neither to write, which the browser asks about, nor to read.
func TestAnotherSitesPageGetsNoLeaveFromTheJSONAPI(t *testing.T) {
	h := core.OnlyHosts(newTestServer(t), "mine.example")
	for origin, let := range map[string]bool{
		"https://evil.example": false, "null": false,
		"http://localhost:3000": true, "https://mine.example": true,
	} {
		for _, method := range []string{"OPTIONS", "GET"} {
			r := httptest.NewRequest(method, "/storage/v1/b/b/o/o", nil)
			r.Host = "localhost:4703"
			r.Header.Set("Origin", origin)
			r.Header.Set("Access-Control-Request-Method", "DELETE")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if got := w.Header().Get("Access-Control-Allow-Origin"); (got == origin) != let || !let && got != "" {
				t.Errorf("%s from %s: allowed %q", method, origin, got)
			}
			if !let && method == "OPTIONS" && (w.Code != 403 || !strings.Contains(w.Body.String(), "--allow-host")) {
				t.Errorf("%s was answered %d %s", origin, w.Code, w.Body)
			}
		}
	}
}
