package aws

import (
	"net/http"
	"strings"
)

// fromAnotherSite is whether a browser sent this for a page that is not one of
// this machine's. An action's name may be in the address, and any page can have
// a browser fetch an address, as a picture or with a HEAD.
//
// A browser says whose page it is in Sec-Fetch-Site, but not on plain http to
// another machine; it is then known only as a browser, and refused. No tool or
// SDK calls itself Mozilla, and a page cannot change what its browser says.
func fromAnotherSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "same-site", "none":
		return false
	case "":
		return strings.HasPrefix(r.UserAgent(), "Mozilla/")
	}
	return true
}
