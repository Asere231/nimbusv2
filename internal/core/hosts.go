package core

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// OnlyHosts answers requests that name this machine, and refuses the rest.
//
// A web page may have its own name point to 127.0.0.1 after it is loaded ("DNS
// rebinding"). The browser then sends its requests here and lets the page read
// the answers, since for it nothing has changed: Origin and Host agree. What
// gives it away is the name, which somebody else has registered. So a name is
// answered when nobody can register it: localhost and what is under it, an IP
// address, a .local name, and the two names containers and pods use. Any other
// has to be said: known is --host and --allow-host.
//
// The same names decide whose web pages may send a write. See sentByAStranger.
func OnlyHosts(next http.Handler, known ...string) http.Handler {
	names := []string{"localhost", "host.docker.internal", "metadata.google.internal"}
	for _, name := range known {
		if name = bareHost(name); name != "" {
			names = append(names, name)
		}
	}
	ours := func(host string) bool {
		return slices.Contains(names, host) || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := bareHost(r.Host)
		if _, notIP := netip.ParseAddr(host); notIP != nil && !ours(host) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, "Nimbus does not answer to the name %q, so that a web page cannot reach it under a name of its own. "+
				"If the name is yours, start Nimbus with --allow-host %s\n", host, host)
			return
		}
		if page := r.Header.Get("Origin"); page != "" && strangeOrigin(page, host, ours) {
			r = r.WithContext(context.WithValue(r.Context(), strangerKey{}, true))
		}
		if page, stranger := sentByAStranger(r, host); stranger {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, "Nimbus does not take this from the web page at %q, so that a page you have open cannot change "+
				"anything here. If the page is yours, start Nimbus with --allow-host and its hostname\n", page)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type strangerKey struct{}

// FromStranger is whether a request comes from a web page on another site. A
// cloud whose own CORS lets every page in asks it: there a page has nothing
// without a token, and here a caller with none is allowed everything.
func FromStranger(r *http.Request) bool {
	yes, _ := r.Context().Value(strangerKey{}).(bool)
	return yes
}

// appHosts are the names a user's own apps answer on. A form sent to one from
// another site is the app's business: a sign-in page does exactly that. A web
// app's deployment site ({app}.scm...) is Nimbus's and not the app.
var appHosts = []string{".containerapps.nimbus.localhost", ".azurewebsites.nimbus.localhost"}

// sentByAStranger is whether another site's page made the browser send a write
// without asking first.
//
// Any page may POST to localhost. It cannot read the answer, and it does not
// need to: a caller with no credentials is allowed everything here, so one POST
// makes or deletes a resource (measured 2026-12-27 on the AWS and Google ports).
// A browser asks first, with an OPTIONS, about any other method, about a
// Content-Type that no HTML form can send, and about an Authorization header.
// Nimbus answers yes to that only where somebody configured CORS, so those are
// decided already and left alone. What is left is a POST that looks like a
// form's. Command-line tools and SDKs send no Origin.
func sentByAStranger(r *http.Request, host string) (page string, stranger bool) {
	page = r.Header.Get("Origin")
	if r.Method != http.MethodPost || page == "" || r.Header.Get("Authorization") != "" {
		return page, false
	}
	switch kind, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); strings.ToLower(strings.TrimSpace(kind)) {
	case "", "text/plain", "multipart/form-data", "application/x-www-form-urlencoded":
	default:
		return page, false
	}
	for _, app := range appHosts {
		if strings.HasSuffix(host, app) && !strings.HasSuffix(host, ".scm"+app) {
			return page, false
		}
	}
	return page, FromStranger(r)
}

// strangeOrigin is whether an Origin is a site that is neither this machine's
// nor one that was named.
func strangeOrigin(page, host string, ours func(string) bool) bool {
	u, err := url.Parse(page) // "null" for a sandboxed frame, which anybody can make
	if err != nil || u.Host == "" {
		return true
	}
	from := bareHost(u.Host)
	if ip, err := netip.ParseAddr(from); err == nil {
		return from != host && !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast()
	}
	return !ours(from)
}

// bareHost is a host as it is compared: no port, no brackets, no final dot.
func bareHost(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.ToLower(strings.TrimSuffix(host, "."))
}
