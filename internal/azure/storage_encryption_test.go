package azure

import (
	"net/http"
	"strings"
	"testing"
)

// Each was ignored, so a blob written with somebody's own key could be read
// without it.
func TestEncryptionWithAKeyOfYourOwnIsRefused(t *testing.T) {
	srv, _ := newTestServer(t)
	_, host := makeAccount(t, srv, "stenc")
	token := storageToken(appPrincipal, nil)
	for _, c := range []struct {
		method, path, header, value string
		want                        int
	}{
		{"PUT", "/docs/a", "x-ms-encryption-scope", "s1", 400},
		{"PUT", "/docs/a", "x-ms-encryption-key", "a2V5", 400},
		{"GET", "/docs/hello.txt", "x-ms-encryption-key", "a2V5", 400},
		{"PUT", "/new?restype=container", "x-ms-default-encryption-scope", "s1", 400},
		{"PUT", "/new?restype=container", "x-ms-default-encryption-scope", "$account-encryption-key", 201},
		{"PUT", "/docs/a", "", "", 201},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader(""))
		req.Host = host
		req.Header.Set("x-ms-version", "2026-04-06")
		req.Header.Set("x-ms-blob-type", "BlockBlob")
		req.Header.Set("Authorization", token)
		if c.header != "" {
			req.Header.Set(c.header, c.value)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s %s with %s %s = %d", c.method, c.path, c.header, c.value, res.StatusCode)
		}
	}
}
