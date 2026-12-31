package aws

import (
	"net/http/httptest"
	"testing"
)

// <img src="http://localhost:4702/?Action=CreateVpc&..."> on any web page.
func TestAPictureOnAWebPageCarriesOutNoAction(t *testing.T) {
	const browser = "Mozilla/5.0 (Windows NT 10.0; Win64; x64)"
	for _, c := range []struct {
		site, agent string
		done        bool
	}{
		{"cross-site", browser, false}, {"cross-site", "", false}, {"", browser, false},
		{"same-site", browser, true}, {"none", browser, true}, {"", "aws-cli/2.40.0", true}, {"", "", true},
	} {
		for _, method := range []string{"GET", "HEAD", "POST"} {
			s := newTestServer(t)
			r := httptest.NewRequest(method, "/?Action=CreateVpc&Version=2016-11-15&CidrBlock=10.0.0.0/16"+
				"&X-Amz-Credential=nimbus%2F20261227%2Fus-east-1%2Fec2%2Faws4_request", nil)
			for k, v := range map[string]string{"Sec-Fetch-Site": c.site, "User-Agent": c.agent} {
				if v != "" {
					r.Header.Set(k, v)
				}
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if made := len(list[vpc](s, typeVPC)) == 1; made != c.done || (w.Code == 403) == c.done {
				t.Errorf("%s from %q by %q: made %v, answered %d", method, c.site, c.agent, made, w.Code)
			}
		}
	}
}
