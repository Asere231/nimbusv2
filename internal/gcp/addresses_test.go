package gcp

import (
	"net/http"
	"strings"
	"sync"
	"testing"
)

const inA = `"addressType":"INTERNAL","subnetwork":"regions/us-central1/subnetworks/a"`

func addressRefused(t *testing.T, s *Server, method, path, body, says string) {
	t.Helper()
	rec, _ := call(t, s, method, path, body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), says) {
		t.Errorf("%s %s %s: %d %s, want %q", method, path, body, rec.Code, rec.Body, says)
	}
}

func nicOf(t *testing.T, s *Server, name string) map[string]any {
	t.Helper()
	return must(t, s, "GET", natZone+"/"+name, "")["networkInterfaces"].([]any)[0].(map[string]any)
}

func TestAReservedExternalAddress(t *testing.T) {
	s, _ := natServer(t)
	addresses := natRegion + "addresses"
	must(t, s, "POST", addresses, `{"name":"web","labels":{"a":"b"}}`)
	web := must(t, s, "GET", addresses+"/web", "")
	ip := str(web["address"])
	if !strings.HasPrefix(ip, "198.1") || web["status"] != "RESERVED" || web["users"] != nil || web["addressType"] != "EXTERNAL" ||
		web["networkTier"] != "PREMIUM" || !strings.HasSuffix(str(web["region"]), "/regions/us-central1") || str(web["labelFingerprint"]) == "" {
		t.Fatal(web)
	}
	with := `,"accessConfigs":[{"natIP":"` + ip + `"}]`
	settled(t, s, "POST", natZone, anInstance("i", onA+with))
	web = must(t, s, "GET", addresses+"/web", "")
	if users, _ := web["users"].([]any); web["status"] != "IN_USE" || len(users) != 1 || !strings.HasSuffix(str(users[0]), "/instances/i") {
		t.Error(web)
	}
	// The same in every list, and a filter sees it.
	for _, path := range []string{addresses + "?filter=status%20eq%20IN_USE", computeBase + "aggregated/addresses?filter=status%20eq%20IN_USE"} {
		if rec, _ := call(t, s, "GET", path, ""); !strings.Contains(rec.Body.String(), `"IN_USE"`) {
			t.Error(path, rec.Body)
		}
	}
	addressRefused(t, s, "POST", natZone, anInstance("j", onA+with), "already in-use")
	addressRefused(t, s, "DELETE", addresses+"/web", "", "instances/i")
	addressRefused(t, s, "POST", natZone, anInstance("j", onA+`,"accessConfigs":[{"natIP":"192.0.2.7"}]`), "not reserved")
	addressRefused(t, s, "POST", strings.Replace(natZone, "us-central1-a", "europe-west1-b", 1), anInstance("j", `"network":"global/networks/n"`+with), "not reserved")
	settled(t, s, "POST", natZone, anInstance("j", onA))
	add := natZone + "/j/addAccessConfig?networkInterface=nic0"
	addressRefused(t, s, "POST", add, `{"natIP":"`+ip+`"}`, "already in-use")
	settled(t, s, "POST", natZone+"/i/deleteAccessConfig?networkInterface=nic0&accessConfig=External+NAT", "")
	settled(t, s, "POST", add, `{"natIP":"`+ip+`"}`)
	settled(t, s, "DELETE", natZone+"/j", "")
	must(t, s, "DELETE", addresses+"/web", "")

	// The ephemeral one of an instance can be kept, and no other chosen.
	settled(t, s, "POST", natZone, anInstance("e", onA+external))
	mine := str(nicOf(t, s, "e")["accessConfigs"].([]any)[0].(map[string]any)["natIP"])
	addressRefused(t, s, "POST", addresses, `{"name":"x","address":"192.0.2.7"}`, "192.0.2.7")
	must(t, s, "POST", addresses, `{"name":"x","address":"`+mine+`"}`)
	if x := must(t, s, "GET", addresses+"/x", ""); x["status"] != "IN_USE" || x["address"] != mine {
		t.Error(x)
	}
	for body, says := range map[string]string{
		`{"name":"y","addressType":"OTHER"}`:                            "addressType",
		`{"name":"y","ipVersion":"IPV6"}`:                               "IPv6",
		`{"name":"y","subnetwork":"regions/us-central1/subnetworks/a"}`: "EXTERNAL",
		`{"name":"y","addressType":"INTERNAL"}`:                         "names the subnetwork",
		`{"name":"y","network":"global/networks/n",` + inA + `}`:        "no network",
	} {
		addressRefused(t, s, "POST", addresses, body, says)
	}
}

func TestInternalAddresses(t *testing.T) {
	s, _ := natServer(t)
	addresses := natRegion + "addresses"
	must(t, s, "POST", addresses, `{"name":"first",`+inA+`}`)
	must(t, s, "POST", addresses, `{"name":"ten","address":"10.0.0.10",`+inA+`}`)
	first := must(t, s, "GET", addresses+"/first", "")
	if first["address"] != "10.0.0.2" || first["purpose"] != "GCE_ENDPOINT" || !strings.HasPrefix(str(first["subnetwork"]), "http") {
		t.Fatal(first)
	}
	settled(t, s, "POST", natZone, anInstance("i", onA))
	settled(t, s, "POST", natZone, anInstance("j", onA+`,"networkIP":"10.0.0.10"`))
	settled(t, s, "POST", natZone, anInstance("k", strings.Replace(onA, "/a", "/b", 1)))
	if i, j, k := nicOf(t, s, "i")["networkIP"], nicOf(t, s, "j")["networkIP"], nicOf(t, s, "k")["networkIP"]; i != "10.0.0.3" || j != "10.0.0.10" || k != "10.0.0.2" {
		t.Error(i, j, k)
	}
	if ten := must(t, s, "GET", addresses+"/ten", ""); ten["status"] != "IN_USE" {
		t.Error(ten)
	}
	if first := must(t, s, "GET", addresses+"/first", ""); first["status"] != "RESERVED" {
		t.Error("used on another subnetwork:", first)
	}
	addressRefused(t, s, "POST", natZone, anInstance("l", onA+`,"networkIP":"10.0.0.10"`), "already being used")
	addressRefused(t, s, "POST", addresses, `{"name":"l","address":"10.0.0.10",`+inA+`}`, "already being used")
	for _, bad := range []string{"10.0.1.5", "10.0.0.0", "10.0.0.1", "10.0.0.254", "10.0.0.255", "::1", "x"} {
		addressRefused(t, s, "POST", natZone, anInstance("l", onA+`,"networkIP":"`+bad+`"`), bad)
	}
	// One that an instance has can be reserved for it, and holds the subnetwork.
	must(t, s, "POST", addresses, `{"name":"keep","address":"10.0.0.3",`+inA+`}`)
	for _, name := range []string{"i", "j"} {
		settled(t, s, "DELETE", natZone+"/"+name, "")
	}
	addressRefused(t, s, "DELETE", natRegion+"subnetworks/a", "", "addresses/")

	// A range that is full, and instances made at once.
	must(t, s, "POST", natRegion+"subnetworks", `{"name":"small","ipCidrRange":"10.9.0.0/29","network":"global/networks/n"}`)
	onSmall := strings.Replace(onA, "/a", "/small", 1)
	var wg sync.WaitGroup
	for _, name := range []string{"s1", "s2", "s3", "s4"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			call(t, s, "POST", natZone, anInstance(name, onSmall))
		}()
	}
	wg.Wait()
	has := map[any]bool{}
	for _, name := range []string{"s1", "s2", "s3", "s4"} {
		has[nicOf(t, s, name)["networkIP"]] = true
	}
	if len(has) != 4 {
		t.Error(has)
	}
	addressRefused(t, s, "POST", natZone, anInstance("s5", onSmall), "exhausted")
	// Without a subnetwork, from the network's own range.
	settled(t, s, "POST", natZone, anInstance("plain", `"network":"global/networks/n"`))
	if ip := str(nicOf(t, s, "plain")["networkIP"]); !strings.HasPrefix(ip, "10.128.") {
		t.Error(ip)
	}
}

func TestGlobalAddresses(t *testing.T) {
	s, _ := natServer(t)
	global := computeBase + "global/addresses"
	must(t, s, "POST", global, `{"name":"lb"}`)
	must(t, s, "POST", global, `{"name":"six","ipVersion":"IPV6"}`)
	peering := func(name, more string) string {
		return `{"name":"` + name + `","addressType":"INTERNAL","purpose":"VPC_PEERING","network":"global/networks/n"` + more + `}`
	}
	must(t, s, "POST", global, peering("p", `,"prefixLength":16`))
	must(t, s, "POST", global, peering("q", `,"prefixLength":16`))
	must(t, s, "POST", global, peering("r", `,"prefixLength":20,"address":"10.50.16.0"`))
	for name, want := range map[string]string{"lb": "198.1", "six": "2001:db8:", "p": "10.1.0.0", "q": "10.2.0.0", "r": "10.50.16.0"} {
		a := must(t, s, "GET", global+"/"+name, "")
		if !strings.HasPrefix(str(a["address"]), want) || a["region"] != nil || a["status"] != "RESERVED" {
			t.Error(a)
		}
	}
	addressRefused(t, s, "POST", global, peering("x", `,"prefixLength":24,"address":"10.0.0.0"`), "already being used") // a subnetwork's
	addressRefused(t, s, "POST", global, peering("x", `,"prefixLength":24,"address":"10.1.7.0"`), "already being used")
	addressRefused(t, s, "POST", global, peering("x", `,"prefixLength":16,"address":"10.70.1.0"`), "10.70.1.0")
	addressRefused(t, s, "POST", global, peering("x", `,"prefixLength":33`), "33")
	addressRefused(t, s, "POST", global, `{"name":"x","addressType":"INTERNAL"}`, "network")
	addressRefused(t, s, "DELETE", computeBase+"global/networks/n", "", "already being used")

	// The two kinds have one collection's name, and are told apart in all of it.
	must(t, s, "POST", natRegion+"addresses", `{"name":"lb"}`)
	if rec, _ := call(t, s, "GET", global, ""); strings.Contains(rec.Body.String(), "regions/") {
		t.Error(rec.Body)
	}
	rec, _ := call(t, s, "GET", computeBase+"aggregated/addresses", "")
	if !strings.Contains(rec.Body.String(), `"global":{"addresses":[`) || !strings.Contains(rec.Body.String(), `"regions/us-central1":{"addresses":[`) {
		t.Error(rec.Body)
	}
	must(t, s, "DELETE", global+"/lb", "")
	must(t, s, "GET", natRegion+"addresses/lb", "")
}

func TestAnAddressesLabelsAndVerbs(t *testing.T) {
	s, _ := natServer(t)
	one := natRegion + "addresses/one"
	must(t, s, "POST", natRegion+"addresses", `{"name":"one"}`)
	print := str(must(t, s, "GET", one, "")["labelFingerprint"])
	must(t, s, "POST", one+"/setLabels", `{"labels":{"a":"b"},"labelFingerprint":"`+print+`"}`)
	got := must(t, s, "GET", one, "")
	if mapOf(got["labels"])["a"] != "b" || got["labelFingerprint"] == print {
		t.Error(got)
	}
	if rec, _ := call(t, s, "POST", one+"/setLabels", `{"labels":{},"labelFingerprint":"`+print+`"}`); rec.Code != http.StatusPreconditionFailed {
		t.Error(rec.Code, rec.Body)
	}
	if rec, _ := call(t, s, "PATCH", one, `{"address":"1.2.3.4"}`); rec.Code != http.StatusNotFound {
		t.Error("an address has no patch", rec.Code)
	}
	// What follows a name is not ignored: this deleted the network.
	for _, method := range []string{"GET", "DELETE", "PATCH"} {
		if rec, _ := call(t, s, method, computeBase+"global/networks/n/getEffectiveFirewalls", `{}`); rec.Code != http.StatusNotFound {
			t.Error(method, rec.Code)
		}
	}
	must(t, s, "GET", computeBase+"global/networks/n", "")
}

func TestANatUsesAReservedAddress(t *testing.T) {
	s, _ := natServer(t)
	must(t, s, "POST", natRegion+"addresses", `{"name":"out"}`)
	must(t, s, "POST", natRegion+"addresses", `{"name":"inside",`+inA+`}`)
	router := func(name, ip string) string {
		return `{"name":"` + name + `","network":"global/networks/n","nats":[{"name":"x","natIpAllocateOption":"MANUAL_ONLY","natIps":["regions/` + ip + `"]}]}`
	}
	addressRefused(t, s, "POST", natRegion+"routers", router("r", "us-central1/addresses/none"), "natIps")
	addressRefused(t, s, "POST", natRegion+"routers", router("r", "us-central1/addresses/inside"), "natIps")
	addressRefused(t, s, "POST", computeBase+"regions/us-east1/routers", router("r", "us-central1/addresses/out"), "natIps")
	must(t, s, "POST", natRegion+"routers", router("r", "us-central1/addresses/out"))
	addressRefused(t, s, "PATCH", natRegion+"routers/r", router("r", "us-central1/addresses/none"), "natIps")
	if out := must(t, s, "GET", natRegion+"addresses/out", ""); out["status"] != "IN_USE" {
		t.Error(out)
	}
	addressRefused(t, s, "DELETE", natRegion+"addresses/out", "", "routers/r")
}

// A field in another case is no field, neither when it is checked nor when
// what was stored is read again.
func TestNamesInAnotherCaseAreNoNames(t *testing.T) {
	s, _ := natServer(t)
	must(t, s, "POST", natRegion+"addresses", `{"name":"e","addresstype":"INTERNAL","addreſſType":"INTERNAL","ADDRESS":"9.9.9.9","labels":{"Network":"kept"}}`)
	e := must(t, s, "GET", natRegion+"addresses/e", "")
	if e["addresstype"] != nil || e["addreſſType"] != nil || e["ADDRESS"] != nil || e["addressType"] != "EXTERNAL" || mapOf(e["labels"])["Network"] != "kept" {
		t.Error(e)
	}
	ip := str(e["address"])
	settled(t, s, "POST", natZone, anInstance("i", onA+`,"accessConfigs":[{"natip":"`+ip+`"}]`))
	settled(t, s, "POST", natZone, anInstance("j", onA))
	settled(t, s, "POST", natZone+"/j/addAccessConfig?networkInterface=nic0", `{"NATIP":"`+ip+`"}`)
	if e := must(t, s, "GET", natRegion+"addresses/e", ""); e["status"] != "RESERVED" {
		t.Error("an instance that says natip has the address:", e)
	}
	if rec, _ := call(t, s, "POST", natZone+"/i/addAccessConfig?networkInterface=nic0", `{"natIP":`); rec.Code != http.StatusBadRequest {
		t.Error("half a body", rec.Code)
	}
}

func TestThePermissionForAnAddress(t *testing.T) {
	s, _ := natServer(t)
	must(t, s, "POST", natRegion+"addresses", `{"name":"i",`+inA+`}`)
	must(t, s, "POST", natRegion+"addresses", `{"name":"e"}`)
	for _, c := range [][4]string{
		{"POST", natRegion + "addresses", `{"addressType":"INTERNAL"}`, "compute.addresses.createInternal"},
		{"POST", natRegion + "addresses", `{}`, "compute.addresses.create"},
		{"DELETE", natRegion + "addresses/i", "", "compute.addresses.deleteInternal"},
		{"DELETE", natRegion + "addresses/e", "", "compute.addresses.delete"},
		{"GET", natRegion + "addresses/i", "", "compute.addresses.get"},
		{"POST", computeBase + "global/addresses", `{"addressType":"INTERNAL"}`, "compute.globalAddresses.createInternal"},
		{"GET", computeBase + "global/addresses", "", "compute.globalAddresses.list"},
		{"POST", computeBase + "global/addresses/x/setLabels", `{}`, "compute.globalAddresses.setLabels"},
		{"GET", computeBase + "aggregated/addresses", "", "compute.addresses.list"},
		// The handler reads neither of these as internal, nor the third as regional.
		{"POST", natRegion + "addresses", `{"addresstype":"INTERNAL"}`, "compute.addresses.create"},
		{"POST", natRegion + "addresses", `{"addressType":"EXTERNAL","ADDRESSTYPE":"INTERNAL"}`, "compute.addresses.create"},
		{"POST", computeBase + "addresses", `{}`, "compute.globalAddresses.create"},
	} {
		r, _ := http.NewRequest(c[0], c[1], strings.NewReader(c[2]))
		parts := pathParts(r.URL.Path)
		perm, _ := permissionFor(r, parts)
		if got := s.addressPermission(r, parts, perm); got != c[3] {
			t.Errorf("%s %s %s: %s, want %s", c[0], c[1], c[2], got, c[3])
		}
	}
}
