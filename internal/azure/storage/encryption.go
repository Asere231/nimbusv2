package storage

import (
	"net/http"
	"strings"
)

// Encryption with a key of the client's choice. Nimbus encrypts nothing, so it
// cannot do what either form is for: a blob written with a customer-provided
// key (x-ms-encryption-key) must not be readable without it, and one written
// under an encryption scope is unreadable once the scope is disabled. Until
// 2026-12-27 both were ignored, and whoever used them was told it had worked.
//
// So a blob here has no encryption scope, which is what a role assignment's
// condition on encryptionScopes:name is answered with.

// AccountScope is how a container says that it has no scope of its own.
const AccountScope = "$account-encryption-key"

// asksForEncryption names what in a request asks for one, or "".
func asksForEncryption(r *http.Request) string {
	for _, name := range []string{"x-ms-encryption-scope", "x-ms-encryption-key", "x-ms-source-encryption-key"} {
		if r.Header.Get(name) != "" {
			return name
		}
	}
	if v := r.Header.Get("x-ms-default-encryption-scope"); v != "" && !strings.EqualFold(v, AccountScope) {
		return "x-ms-default-encryption-scope"
	}
	if r.URL.Query().Get("ses") != "" {
		return "ses"
	}
	return ""
}
