package storage

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// testdata/sas_old_clients.txt holds tokens that Microsoft's own older Python
// clients signed on 2026-12-27, each run as it was published, with the key
// sasFixtureKey or a delegation key whose value is udFixtureValue. A line is
// a client, a service, a container (or queue, or table), a path and the token.
// The signature is the evidence for the layout.
func TestOlderClientsTokensVerify(t *testing.T) {
	raw, err := os.ReadFile("testdata/sas_old_clients.txt")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "#" {
			continue
		}
		if len(f) != 5 {
			t.Fatalf("line %q has %d fields, want 5", line, len(f))
		}
		client, svc, container, path, query := f[0], Service(f[1]), f[2], strings.Trim(f[3], "-"), f[4]
		q, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		name := client + " " + f[1] + " sr=" + q.Get("sr") + " sv=" + q.Get("sv")
		t.Run(name, func(t *testing.T) {
			tok, kind, ref := parseSAS(q, svc)
			if ref != nil {
				t.Fatalf("a real client's token was refused: %s", ref)
			}
			verify := func(path string) *accessRefusal {
				if kind == sasUserDelegation {
					return tok.verifyWithKey(udFixtureValue, "stnimbus", container, path)
				}
				a := sasFixtureAccount()
				a.Name = "stnimbus"
				return tok.verifySignature(a, kind, svc, container, path)
			}
			if ref := verify(path); ref != nil {
				t.Errorf("it does not verify: %s", ref)
			}
			tok.perms += "w"
			if verify(path) == nil {
				t.Error("it still verifies with a permission added")
			}
			_, layout := tok.stringToSign(kind, "stnimbus", svc, container, path)
			seen[layout] = true
		})
	}
	for _, want := range []string{
		"service/before 2012-02-12 (the token has no sv)", "service/2012-02-12", "service/2013-08-15",
		"service/2018-11-09", "service/2020-12-06", "queue/2013-08-15", "table/2013-08-15",
		"user-delegation/2018-11-09", "user-delegation/2020-02-10", "user-delegation/2020-12-06",
		"user-delegation/2025-07-05", "user-delegation/2026-04-06",
	} {
		if !seen[want] {
			t.Errorf("no client's token is evidence for the layout %s", want)
		}
	}
}

// From 2015-02-21 the service's name is in front of the resource, and only
// from 2015-04-05 are sip and spr signed. No client was found that signs with
// the version between the two; both rules are on Microsoft's page.
func TestTheLayoutBetweenTwoRules(t *testing.T) {
	tok := &sasToken{version: "2015-02-21", perms: "r", expiry: "E", resource: "b"}
	sts, _ := tok.stringToSign(sasService, "acct", ServiceBlob, "c", "b.txt")
	if want := "r\n\nE\n/blob/acct/c/b.txt\n\n2015-02-21\n\n\n\n\n"; sts != want {
		t.Errorf("2015-02-21 signs %q, want %q", sts, want)
	}
	sts, layout := tok.stringToSign(sasService, "acct", ServiceFile, "s", "")
	if want := "r\n\nE\n/file/acct/s\n\n2015-02-21\n\n\n\n\n"; sts != want || layout != "file/2015-02-21" {
		t.Errorf("a share's 2015-02-21 token signs %q (%s), want %q", sts, layout, want)
	}
}

// A field that a version does not sign can be added by anybody, so a token
// that carries one is refused, and the refusal names the field.
func TestAFieldTheVersionDoesNotSignIsRefused(t *testing.T) {
	ud := "&skoid=o&sktid=t&skt=a&ske=b&sks=b&skv=2020-02-10"
	for _, c := range []struct{ query, named string }{
		{"sr=b&rsct=text/html", "rsct"},
		{"sv=2012-02-12&sr=b&rscd=x", "rscd"},
		{"sv=2014-02-14&sr=b&sip=1.2.3.4", "sip"},
		{"sv=2014-02-14&sr=b&spr=https", "spr"},
		{"sv=2017-04-17&sr=bv&versionid=x", "sr"},
		{"sv=2017-04-17&sr=b&sst=x", "sst"},
		{"sv=2020-06-12&sr=b&ses=x", "ses"},
		{"sv=2019-07-07&sr=b&saoid=x" + ud, "saoid"},
		{"sv=2019-07-07&sr=b&suoid=x" + ud, "suoid"},
		{"sv=2019-07-07&sr=b&scid=x" + ud, "scid"},
		{"sv=2019-07-07&sr=d&sdd=1" + ud, `sr="d"`},
		{"sv=2020-06-12&sr=b&ses=x" + ud, "ses"},
		{"sv=2021-08-06&sr=b&sduoid=x" + ud, "sduoid"},
		{"sv=2021-08-06&sr=b&skdutid=x&sduoid=y" + ud, "skdutid"},
		{"sv=2025-11-05&sr=b&srh=x" + ud, "srh"},
		{"sv=2025-11-05&sr=b&srq=x" + ud, "srq"},
		{"sv=2017-04-17&sr=b" + ud, "2017-04-17"},
		{"sv=2011-08-18&sr=b", "2011-08-18"},
	} {
		q, _ := url.ParseQuery("sig=x&sp=r&se=Z&" + c.query)
		_, _, ref := parseSAS(q, ServiceBlob)
		if ref == nil {
			t.Errorf("%s was accepted", c.query)
		} else if !strings.Contains(ref.Msg, c.named) {
			t.Errorf("%s: the refusal does not name %s: %s", c.query, c.named, ref)
		}
	}
	for _, c := range []struct {
		svc   Service
		query string
	}{{ServiceQueue, ""}, {ServiceQueue, "&sv=2012-02-12"}, {ServiceTable, "&sv=2012-02-12&tn=t"},
		{ServiceFile, "&sv=2014-02-14&sr=f"}, {ServiceBlob, "&sv=2014-02-14&ss=b&srt=o"}} {
		q, _ := url.ParseQuery("sig=x&sp=r&se=Z" + c.query)
		if _, _, ref := parseSAS(q, c.svc); ref == nil {
			t.Errorf("%s%s was accepted, and no page gives a layout for it", c.svc, c.query)
		}
	}
}

// "Prior to version 2012-02-12, a shared access signature not associated with
// a stored access policy could not have an active period that exceeded one
// hour."
func TestATokenWithNoVersionLastsAnHour(t *testing.T) {
	h, a := sasFixtureStore(t)
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	do := func(start, expiry string) int {
		tok := &sasToken{perms: "r", start: start, expiry: expiry, resource: "b"}
		sts, _ := tok.stringToSign(sasService, a.Name, ServiceBlob, "docs", "hello.txt")
		sig, _ := Sign(a.Keys[0], sts)
		q := url.Values{"sp": {"r"}, "st": {start}, "se": {expiry}, "sr": {"b"}, "sig": {sig}}
		return sasDo(h, http.MethodGet, "/docs/hello.txt", q.Encode(), "").Code
	}
	if code := do("", at(50*time.Minute)); code != 200 {
		t.Errorf("50 minutes from now answered %d, want 200", code)
	}
	if code := do(at(-30*time.Minute), at(30*time.Minute)); code != 200 {
		t.Errorf("an hour in all answered %d, want 200", code)
	}
	if code := do("", at(2*time.Hour)); code != 403 {
		t.Errorf("two hours from now answered %d, want 403", code)
	}
	if code := do(at(-90*time.Minute), at(30*time.Minute)); code != 403 {
		t.Errorf("two hours in all answered %d, want 403", code)
	}
}

// az storage fs directory generate-sas --as-user makes one of these.
func TestAUserDelegationSASForADirectory(t *testing.T) {
	h, a := sasFixtureStore(t)
	c := a.Container("docs")
	for _, n := range []string{"d1/d2/in.txt", "d1/d2x/out.txt"} {
		c.PutBlob(&Blob{Name: n, Content: []byte("x")})
	}
	k := mintKey(t, h, udOID, time.Time{}, time.Now().Add(2*time.Hour))
	var asked []string
	h.Authorize = func(r RBACRequest) (bool, string) {
		asked = append(asked, r.Container)
		return true, ""
	}
	q := udSAS(t, k, func(tok *sasToken) {
		tok.version, tok.resource, tok.dirDepth, tok.perms = "2020-02-10", "d", "2", "rl"
	}, "docs", "d1/d2")
	for path, want := range map[string]int{"/docs/d1/d2/in.txt": 200, "/docs/d1/d2x/out.txt": 403, "/docs/hello.txt": 403} {
		if rec := sasDo(h, http.MethodGet, path, q, ""); rec.Code != want {
			t.Errorf("%s answered %d, want %d: %s", path, rec.Code, want, rec.Body)
		}
	}
	if len(asked) == 0 {
		t.Error("the principal's roles were not asked about")
	}
}

// Before 2015-02-21 the signed resource does not say which service it is of, so
// only the number of fields after it tells a container's token from that of a
// queue of the same name. A line break in a field would add fields.
func TestALineBreakInAFieldMakesNoOtherToken(t *testing.T) {
	h, a := sasFixtureStore(t)
	a.CreateQueue("docs", nil)
	exp := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	blobTok := &sasToken{version: "2014-02-14", perms: "r", expiry: exp, resource: "c"}
	sts, _ := blobTok.stringToSign(sasService, a.Name, ServiceBlob, "docs", "")
	sig, _ := Sign(a.Keys[0], sts)
	for name, over := range map[string]url.Values{
		"as a queue's": {"sv": {"2014-02-14\n\n\n\n\n"}},
		"as a table's": {"sv": {"2014-02-14\n"}, "tn": {"docs"}},
	} {
		q := url.Values{"sp": {"r"}, "se": {exp}, "sig": {sig}}
		for k, v := range over {
			q[k] = v
		}
		svc := ServiceQueue
		if q.Has("tn") {
			svc = ServiceTable
		}
		req := httptest.NewRequest(http.MethodGet, "/docs/messages?peekonly=true&"+q.Encode(), nil)
		rec := httptest.NewRecorder()
		h.Serve(rec, req, Target{Account: a.Name, Service: svc})
		if rec.Code != 403 {
			t.Errorf("a container's token was taken %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	for _, query := range []string{"sv=2026-04-06%0A", "sv=latest", "sv=2026-4-6", "sv=2026-04-06&sp=r%0A", "sv=2026-04-06&rscd=a%0Ab", "sv=2026-04-06&si=a%0D"} {
		q, _ := url.ParseQuery("sig=x&se=Z&sr=c&" + query)
		if _, _, ref := parseSAS(q, ServiceBlob); ref == nil {
			t.Errorf("%s was accepted", query)
		}
	}
}

// "d1/d2" as a prefix also begins "d1/d2x/out.txt", which is not in d1/d2.
func TestADirectorySASListsOnlyItsDirectory(t *testing.T) {
	h, a := sasFixtureStore(t)
	for _, n := range []string{"d1/d2/in.txt", "d1/d2x/out.txt"} {
		a.Container("docs").PutBlob(&Blob{Name: n, Content: []byte("x")})
	}
	k := mintKey(t, h, udOID, time.Time{}, time.Now().Add(2*time.Hour))
	delegated := udSAS(t, k, func(tok *sasToken) { tok.resource, tok.dirDepth, tok.perms = "d", "2", "rlw" }, "docs", "d1/d2")
	service := sasQuery(t, a, &sasToken{resource: "d", dirDepth: "2", perms: "rlw", expiry: sasFar}, sasService, "docs", "d1/d2") + "&sdd=2"
	for name, q := range map[string]string{"user delegation": delegated, "service": service} {
		list := func(prefix string) (int, string) {
			rec := sasDo(h, http.MethodGet, "/docs", "restype=container&comp=list&prefix="+url.QueryEscape(prefix)+"&"+q, "")
			return rec.Code, rec.Body.String()
		}
		if code, body := list("d1/d2/"); code != 200 || !strings.Contains(body, "in.txt") || strings.Contains(body, "out.txt") {
			t.Errorf("%s: its own directory answered %d %s", name, code, body)
		}
		if code, body := list("d1/d2"); code != 403 || strings.Contains(body, "out.txt") {
			t.Errorf("%s: a prefix that also begins a sibling answered %d %s", name, code, body)
		}
		// Undelete Blob is a container's operation about one blob: what it is
		// about is in its path, and a prefix beside it says nothing.
		if rec := sasDo(h, http.MethodPut, "/docs/d1/d2x/out.txt", "comp=undelete&prefix=d1/d2/&"+q, ""); rec.Code != 403 {
			t.Errorf("%s: undelete outside the directory answered %d %s", name, rec.Code, rec.Body)
		}
	}
}
