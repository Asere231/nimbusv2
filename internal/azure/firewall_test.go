package azure

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/azure/storage"
	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// callAs sends a data-plane request as if it had come from an instance, or from an
// address that nobody has a name for.
func callAs(t *testing.T, s *Server, who cloudnet.Caller, addr string, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	r.RemoteAddr = addr + ":50000"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r.WithContext(cloudnet.AsCaller(r.Context(), who)))
	return rec
}

func TestAFirewallAsksWhereACallerIs(t *testing.T) {
	l := newNetLab(t)
	l.put(l.at("virtualNetworks/v/subnets/served"), `{"properties":{"addressPrefix":"10.1.2.0/24","serviceEndpoints":[{"service":"Microsoft.Storage"},{"service":"Microsoft.KeyVault"}]}}`)
	l.put(l.at("virtualNetworks/w"), `{"properties":{"addressSpace":{"addressPrefixes":["10.2.0.0/16"]}}}`)
	l.put(l.at("virtualNetworks/w/subnets/a"), `{"properties":{"addressPrefix":"10.2.1.0/24"}}`)
	l.vm("plain", "v/subnets/a", "")
	l.vm("inside", "v/subnets/served", "")
	l.vm("elsewhere", "w/subnets/a", "")
	az := func(name string) cloudnet.Caller { return cloudnet.Caller{Cloud: "azure", ID: l.vmID(name)} }

	account := l.rg + "/providers/Microsoft.Storage/storageAccounts/stfire"
	vault := l.rg + "/providers/Microsoft.KeyVault/vaults/kv-fire"
	set := func(rules string) {
		t.Helper()
		l.put(account, `{"location":"eastus","sku":{"name":"Standard_LRS"},"kind":"StorageV2","properties":{`+rules+`}}`)
		l.put(vault, `{"location":"eastus","properties":{"tenantId":"`+DefaultTenantID+`","sku":{"family":"A","name":"standard"},`+rules+`}}`)
	}
	blob := func(who cloudnet.Caller, addr string) string {
		r := httptest.NewRequest("GET", "https://stfire.blob.core.nimbus.localhost:4701/?comp=list", nil)
		signShared(t, l.s, "stfire", r)
		rec := callAs(t, l.s, who, addr, r)
		return outcome(rec, "AuthorizationFailure")
	}
	secret := func(who cloudnet.Caller, addr string) string {
		r := httptest.NewRequest("GET", "https://kv-fire.vault.nimbus.localhost:4701/secrets", nil)
		r.Header.Set("Authorization", "Bearer nimbus-test-token")
		return outcome(callAs(t, l.s, who, addr, r), "ForbiddenByFirewall")
	}
	nobody := cloudnet.Caller{}
	aws := cloudnet.Caller{Cloud: "aws", ID: "i-1"}
	deny := `"networkAcls":{"defaultAction":"Deny","ipRules":[{"value":"198.18.0.9"},{"value":"198.18.4.0/24"}],"virtualNetworkRules":[{"id":"` + l.at("virtualNetworks/v/subnets/served") + `"},{"id":"` + l.at("virtualNetworks/w/subnets/a") + `/"}]}`
	for _, c := range []struct {
		name, rules string
		who         cloudnet.Caller
		addr, want  string
	}{
		{"nobody is asked", `"networkAcls":{"defaultAction":"Allow"}`, az("plain"), "198.18.0.1", "in"},
		{"no rule names it", deny, az("plain"), "198.18.0.1", "out"},
		{"its subnet is named", deny, az("inside"), "198.18.0.1", "in"},
		{"its subnet is named and has no service endpoint", deny, az("elsewhere"), "198.18.0.1", "out"},
		{"its address is named", deny, az("plain"), "198.18.0.9", "in"},
		{"its range is named", deny, aws, "198.18.4.77", "in"},
		{"an instance of another cloud", deny, aws, "198.18.5.1", "out"},
		{"one that is known by no address", deny, aws, "10.9.9.9", "out"},
		{"a public address", deny, nobody, "203.0.113.7", "out"},
		{"this computer", deny, nobody, "127.0.0.1", "in"},
		{"another container", deny, nobody, "172.17.0.9", "in"},
		{"nobody is let in", `"publicNetworkAccess":"Disabled","networkAcls":{"defaultAction":"Allow","ipRules":[{"value":"198.18.0.9"}]}`, az("plain"), "198.18.0.9", "out"},
	} {
		set(c.rules)
		if got := blob(c.who, c.addr) + " " + secret(c.who, c.addr); got != c.want+" "+c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	// A private endpoint of the caller's own network, for the part it is for.
	set(`"publicNetworkAccess":"Disabled"`)
	for id, group := range map[string]string{account: "blob", vault: "vault"} {
		l.put(l.at("privateEndpoints/"+group), `{"location":"eastus","properties":{"subnet":{"id":"`+l.at("virtualNetworks/v/subnets/served")+`"},"privateLinkServiceConnections":[{"name":"c","properties":{"privateLinkServiceId":"`+id+`","groupIds":["`+group+`"]}}]}}`)
	}
	if got := blob(az("plain"), "10.1.1.4") + secret(az("plain"), "10.1.1.4") + blob(az("elsewhere"), "10.2.1.4"); got != "ininout" {
		t.Error("over a private endpoint:", got)
	}
	who := l.s.callerFrom("10.1.1.4:1", az("plain"))
	res, _ := l.s.store.Get(account)
	if !l.s.closedTo(res, "file", "Microsoft.Storage", who) {
		t.Error("the endpoint is for blobs, and it opened the file shares")
	}
}

func outcome(rec *httptest.ResponseRecorder, code string) string {
	switch {
	case rec.Code == 200:
		return "in"
	case rec.Code == 403 && strings.Contains(rec.Body.String(), code):
		return "out"
	}
	return rec.Result().Status + rec.Body.String()
}

func signShared(t *testing.T, s *Server, account string, r *http.Request) {
	t.Helper()
	r.Header.Set("x-ms-date", "Tue, 29 Dec 2026 10:00:00 GMT")
	r.Header.Set("x-ms-version", "2023-11-03")
	sig, err := storage.Sign(s.storage.Store().Account(account).Keys[0], storage.StringToSign(r, account, storage.ServiceBlob, false))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "SharedKey "+account+":"+sig)
}

func TestInstancesGetDoorsWhereAFirewallIs(t *testing.T) {
	l := newNetLab(t)
	account := l.rg + "/providers/Microsoft.Storage/storageAccounts/stdoors"
	put := func(action string) {
		l.put(account, `{"location":"eastus","sku":{"name":"Standard_LRS"},"kind":"StorageV2","properties":{"networkAcls":{"defaultAction":"`+action+`"}}}`)
	}
	put("Allow")
	if l.s.asksWhoCalls() {
		t.Error("an account that lets everybody in asks who calls")
	}
	put("Deny")
	if !l.s.asksWhoCalls() {
		t.Error("an account that denies does not ask who calls")
	}
	l.send("DELETE", account, "")
	if l.s.asksWhoCalls() {
		t.Error("an account that is gone still asks")
	}
	site := l.rg + "/providers/Microsoft.Web/sites/web1"
	l.put(site, `{"location":"eastus","properties":{"siteConfig":{"scmIpSecurityRestrictions":[{"ipAddress":"10.1.0.0/16","action":"Allow"}]}}}`)
	if !l.s.asksWhoCalls() {
		t.Error("a site whose deployment site has rules does not ask")
	}
}

// By another address of this computer's an instance would come as nobody known.
func TestAFirewallKeepsOutWhoComesFromAfar(t *testing.T) {
	l := newNetLab(t)
	account := l.rg + "/providers/Microsoft.Storage/storageAccounts/stafar"
	closed := func(who cloudnet.Caller) bool { return l.s.storageClosedTo("stafar", "blob", "192.168.1.66:1", who) }
	for action, want := range map[string]bool{"Allow": false, "Deny": true} {
		l.put(account, `{"location":"eastus","sku":{"name":"Standard_LRS"},"kind":"StorageV2","properties":{"networkAcls":{"defaultAction":"`+action+`"}}}`)
		if closed(cloudnet.Caller{Afar: true}) != want {
			t.Error(action, "from afar is not", want)
		}
		if closed(cloudnet.Caller{}) {
			t.Error(action, "keeps this computer out")
		}
	}
}
