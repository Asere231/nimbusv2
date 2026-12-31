package azure

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

func TestAccessRestrictionsOfASite(t *testing.T) {
	for name, c := range map[string]struct {
		cfg, from, header string
		scm, in           bool
	}{
		"no rules":                 {`{}`, "8.8.8.8", "", false, true},
		"allowed":                  {`{"ipSecurityRestrictions":[{"ipAddress":"127.0.0.1/32","action":"Allow","priority":1}]}`, "127.0.0.1", "", false, true},
		"implicit deny":            {`{"ipSecurityRestrictions":[{"ipAddress":"10.0.0.0/8","action":"Allow","priority":1}]}`, "127.0.0.1", "", false, false},
		"the default allows":       {`{"ipSecurityRestrictions":[{"ipAddress":"10.0.0.0/8","action":"Deny"}],"ipSecurityRestrictionsDefaultAction":"Allow"}`, "127.0.0.1", "", false, true},
		"the default denies":       {`{"ipSecurityRestrictionsDefaultAction":"Deny"}`, "127.0.0.1", "", false, false},
		"the lower number first":   {`{"ipSecurityRestrictions":[{"ipAddress":"Any","action":"Allow","priority":200},{"ipAddress":"127.0.0.1","action":"Deny","priority":100}]}`, "127.0.0.1", "", false, false},
		"several in one":           {`{"ipSecurityRestrictions":[{"ipAddress":"10.0.0.0/8, 127.0.0.0/8","action":"Allow"}]}`, "127.0.0.1", "", false, true},
		"a subnet nobody is in":    {`{"ipSecurityRestrictions":[{"vnetSubnetResourceId":"/x","action":"Allow"}]}`, "127.0.0.1", "", false, false},
		"a service tag":            {`{"ipSecurityRestrictions":[{"ipAddress":"AzureCloud","tag":"ServiceTag","action":"Allow"}]}`, "127.0.0.1", "", false, false},
		"with its header":          {`{"ipSecurityRestrictions":[{"ipAddress":"Any","action":"Allow","headers":{"x-azure-fdid":["a","b"]}}]}`, "127.0.0.1", "b", false, true},
		"without its header":       {`{"ipSecurityRestrictions":[{"ipAddress":"Any","action":"Allow","headers":{"x-azure-fdid":["a","b"]}}]}`, "127.0.0.1", "c", false, false},
		"scm has its own":          {`{"ipSecurityRestrictions":[{"ipAddress":"10.0.0.0/8","action":"Allow"}]}`, "127.0.0.1", "", true, true},
		"scm has the main site's":  {`{"scmIpSecurityRestrictionsUseMain":true,"ipSecurityRestrictions":[{"ipAddress":"10.0.0.0/8","action":"Allow"}]}`, "127.0.0.1", "", true, false},
		"no public access":         {`{"publicNetworkAccess":"Disabled"}`, "127.0.0.1", "", false, false},
		"IPv6 is another address":  {`{"ipSecurityRestrictions":[{"ipAddress":"127.0.0.1","action":"Allow"}]}`, "[::1]", "", false, false},
		"a rule in the long form":  {`{"ipSecurityRestrictions":[{"ipAddress":"::ffff:127.0.0.0/104","action":"Deny"}],"ipSecurityRestrictionsDefaultAction":"Allow"}`, "127.0.0.1", "", false, false},
		"IPv4 written as IPv6 too": {`{"ipSecurityRestrictions":[{"ipAddress":"127.0.0.1","action":"Allow"}]}`, "[::ffff:127.0.0.1]", "", false, true},
	} {
		var cfg map[string]any
		if err := json.Unmarshal([]byte(c.cfg), &cfg); err != nil {
			t.Fatal(name, err)
		}
		if aerr := checkSiteRules(cfg); aerr != nil {
			t.Error(name, aerr)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.from + ":1234"
		r.Header.Set("X-Azure-FDID", c.header)
		if why := siteRestricted(map[string]any{"properties": map[string]any{"siteConfig": cfg}}, c.scm, r, siteCaller{}); (why == "") != c.in {
			t.Errorf("%s: %q", name, why)
		}
	}
	for _, bad := range []string{`{"ipSecurityRestrictions":{}}`, `{"ipSecurityRestrictions":["x"]}`, `{"ipSecurityRestrictions":[{"ipAddress":"Any","headers":["a"]}]}`, `{"ipSecurityRestrictions":[{"ipAddress":"Any","headers":{"x-azure-fdid":"a"}}]}`, `{"ipSecurityRestrictions":[{"ipAddress":"::ffff:10.0.0.0/8"}]}`,
		`{"ipSecurityRestrictions":[{"ipAddress":"10.0.0.999","action":"Allow"}]}`, `{"ipSecurityRestrictions":[{"ipAddress":"Any","action":"Maybe"}]}`, `{"scmIpSecurityRestrictionsDefaultAction":"No"}`, `{"ipSecurityRestrictions":[{"ipAddress":"1.1.1.1,1.1.1.1,1.1.1.1,1.1.1.1,1.1.1.1,1.1.1.1,1.1.1.1,1.1.1.1,1.1.1.1"}]}`} {
		var cfg map[string]any
		_ = json.Unmarshal([]byte(bad), &cfg)
		if checkSiteRules(cfg) == nil {
			t.Error("taken:", bad)
		}
	}
}

func TestIPRestrictionsOfAContainerApp(t *testing.T) {
	props := func(rules string) map[string]any {
		var p map[string]any
		_ = json.Unmarshal([]byte(`{"configuration":{"ingress":{"ipSecurityRestrictions":`+rules+`}}}`), &p)
		return p
	}
	allow, deny := props(`[{"name":"a","action":"Allow","ipAddressRange":"127.0.0.0/8"}]`), props(`[{"name":"a","action":"Deny","ipAddressRange":"127.0.0.1"}]`)
	for i, ok := range []bool{
		appRestricted(props(`[]`), "127.0.0.1:1") == "", appRestricted(nil, "127.0.0.1:1") == "",
		appRestricted(allow, "127.0.0.1:1") == "", appRestricted(allow, "10.0.0.1:1") != "",
		appRestricted(deny, "127.0.0.1:1") != "", appRestricted(deny, "10.0.0.1:1") == "",
		appRestricted(allow, "what") != "",
		checkAppRules(allow) == nil && checkAppRules(nil) == nil,
		checkAppRules(props(`[{"action":"Allow","ipAddressRange":"1.1.1.1"},{"action":"Deny","ipAddressRange":"2.2.2.2"}]`)) != nil,
		checkAppRules(props(`[{"action":"Allow","ipAddressRange":"::1"}]`)) != nil,
		checkAppRules(props(`[{"action":"Allow","ipAddressRange":"here"}]`)) != nil,
	} {
		if !ok {
			t.Error(i)
		}
	}
}

// The rules are asked where the requests arrive: at both names of a site.
func TestARefusedCallerReachesNoSite(t *testing.T) {
	s, rg := newTestServerWithGroup(t)
	site := "/subscriptions/" + DefaultSubscriptionID + "/resourceGroups/" + rg + "/providers/Microsoft.Web/sites/shut"
	if w := doReq(t, s, "PUT", site, `{"location":"eastus","kind":"app","properties":{"siteConfig":{"ipSecurityRestrictions":[{"ipAddress":"300.0.0.1","action":"Allow"}]}}}`); w.Code != 400 {
		t.Fatal(w.Code, w.Body)
	}
	if w := doReq(t, s, "PUT", site, `{"location":"eastus","kind":"app","properties":{}}`); w.Code > 202 {
		t.Fatal(w.Code, w.Body)
	}
	if w := doReq(t, s, "PATCH", site+"/config/web", `{"properties":{"ipSecurityRestrictions":[{"ipAddress":"300.0.0.1","action":"Allow"}]}}`); w.Code != 400 {
		t.Fatal(w.Code, w.Body)
	}
	if w := doReq(t, s, "PATCH", site+"/config/web", `{"properties":{"scmIpSecurityRestrictionsUseMain":true,"ipSecurityRestrictions":[{"ipAddress":"10.0.0.0/8","action":"Allow"}]}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := doReq(t, s, "PUT", site, `{"location":"eastus","kind":"app","tags":{"a":"b"},"properties":{}}`); w.Code > 202 {
		t.Fatal(w.Code, w.Body)
	}
	// Event Grid's calls are Nimbus's own, so it is known who they are.
	if w := doReq(t, s, "PATCH", site+"/config/web", `{"properties":{"ipSecurityRestrictions":[{"ipAddress":"AzureEventGrid","tag":"ServiceTag","action":"Allow"}]}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if rep := s.localCall("GET", "https://"+s.functionAppHostname("shut")+"/", nil, nil); rep.status == 403 {
		t.Error("Event Grid is kept out:", string(rep.body))
	}
	if rep := s.localCallAs("ActionGroup", "GET", "https://"+s.functionAppHostname("shut")+"/", nil, nil); rep.status != 403 {
		t.Error("so is another service let in:", rep.status)
	}
	open := "/subscriptions/" + DefaultSubscriptionID + "/resourceGroups/" + rg + "/providers/Microsoft.Web/sites/private"
	for _, body := range []string{`{"location":"eastus","kind":"app","properties":{"publicNetworkAccess":"Disabled"}}`, `{"location":"eastus","kind":"app","tags":{"a":"b"},"properties":{}}`} {
		doReq(t, s, "PUT", open, body)
	}
	if w := doReq(t, s, "GET", open, ""); !strings.Contains(w.Body.String(), `"publicNetworkAccess":"Disabled"`) {
		t.Error(w.Body)
	}
	for _, host := range []string{s.functionAppHostname("shut"), s.scmHostname("shut")} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host, r.RemoteAddr = host, "127.0.0.1:5"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 403 || w.Header().Get("x-ms-forbidden-ip") != "127.0.0.1" {
			t.Error(host, w.Code, w.Body)
		}
	}
}

// An instance of Azure is known by its subnet, where that has a service endpoint.
func TestASiteAsksWhichSubnetCalls(t *testing.T) {
	l := newNetLab(t)
	l.put(l.at("virtualNetworks/v/subnets/served"), `{"properties":{"addressPrefix":"10.1.2.0/24","serviceEndpoints":[{"service":"Microsoft.Web"}]}}`)
	l.vm("plain", "v/subnets/a", "")
	l.vm("inside", "v/subnets/served", "")
	site := l.rg + "/providers/Microsoft.Web/sites/web1"
	ask := func(cfg, name string) bool {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"properties":{"siteConfig":`+cfg+`}}`), &body); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "198.18.0.1:1"
		r = r.WithContext(cloudnet.AsCaller(r.Context(), cloudnet.Caller{Cloud: "azure", ID: l.vmID(name)}))
		return siteRestricted(body, false, r, l.s.siteCallerOf(site, r)) == ""
	}
	named := func(subnet string) string {
		return `{"ipSecurityRestrictions":[{"vnetSubnetResourceId":"` + l.at("virtualNetworks/v/subnets/"+subnet) + `","action":"Allow"}]}`
	}
	if !ask(named("served"), "inside") || ask(named("served"), "plain") {
		t.Error("the rule names the subnet called served")
	}
	if ask(named("a"), "plain") {
		t.Error("its subnet has no service endpoint")
	}
	closed := `{"publicNetworkAccess":"Disabled"}`
	if ask(closed, "plain") {
		t.Error("it is closed")
	}
	l.put(l.at("privateEndpoints/asked"), `{"location":"eastus","properties":{"subnet":{"id":"`+l.at("virtualNetworks/v/subnets/served")+`"},"manualPrivateLinkServiceConnections":[{"name":"c","properties":{"privateLinkServiceId":"`+site+`","groupIds":["sites"],"privateLinkServiceConnectionState":{"status":"Approved"}}}]}}`)
	if ask(closed, "plain") {
		t.Error("a private endpoint that waits to be approved lets nobody in")
	}
	l.put(l.at("privateEndpoints/p"), `{"location":"eastus","properties":{"subnet":{"id":"`+l.at("virtualNetworks/v/subnets/served")+`"},"privateLinkServiceConnections":[{"name":"c","properties":{"privateLinkServiceId":"`+site+`","groupIds":["sites"]}}]}}`)
	if !ask(closed, "plain") {
		t.Error("its network has a private endpoint")
	}
}
