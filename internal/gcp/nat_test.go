package gcp

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

const (
	natRegion = computeBase + "regions/us-central1/"
	natZone   = computeBase + "zones/us-central1-a/instances"
)

func natServer(t *testing.T) (*Server, *docker.Fake) {
	t.Helper()
	s := newTestServer(t)
	f := docker.NewFakeFor(t)
	s.UseDocker(f)
	must(t, s, "POST", computeBase+"global/networks", `{"name":"n","autoCreateSubnetworks":false}`)
	must(t, s, "POST", computeBase+"global/networks", `{"name":"other","autoCreateSubnetworks":false}`)
	for _, sub := range []string{"a", "b"} {
		must(t, s, "POST", natRegion+"subnetworks", `{"name":"`+sub+`","ipCidrRange":"10.0.0.0/24","network":"global/networks/n"}`)
	}
	return s, f
}

// settled does a request and waits for its operation.
func settled(t *testing.T, s *Server, method, path, body string) {
	t.Helper()
	link := str(must(t, s, method, path, body)["selfLink"])
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if got := s.operations.get(link); got != nil && got.Status == "DONE" {
			if got.Error != nil {
				t.Fatal(got.Error)
			}
			return
		}
	}
	t.Fatalf("%s %s did not end", method, path)
}

func anInstance(name, nic string) string {
	return `{"name":"` + name + `","networkInterfaces":[{` + nic + `}]}`
}

const (
	onA      = `"subnetwork":"regions/us-central1/subnetworks/a"`
	external = `,"accessConfigs":[{}]`
)

// ways is what was done to each instance's way out, in order.
func ways(f *docker.Fake) string {
	var out []string
	is := map[string]string{} // a container's way out, which begins open
	for _, o := range f.Ended {
		if o.Network == "" || o.Image != cloudnet.RouteImage {
			continue // a look at what stays reachable, or a filter
		}
		way := "open"
		if strings.Contains(o.Args[1], "replace unreachable default") {
			way = "close"
		}
		if was := cmp.Or(is[o.Network], "open"); was != way {
			out = append(out, way)
		}
		is[o.Network] = way
	}
	return strings.Join(out, " ")
}

func TestOnlyANatOrAnExternalAddressReachesTheInternet(t *testing.T) {
	s, _ := natServer(t)
	settled(t, s, "POST", natZone, anInstance("i", onA))
	settled(t, s, "POST", natZone, anInstance("e", onA+external))
	settled(t, s, "POST", natZone, anInstance("second", onA+`},{"network":"global/networks/other"`+external))
	settled(t, s, "POST", natZone, anInstance("anywhere", `"network":"global/networks/n"`))
	settled(t, s, "POST", natRegion+"routers", `{"name":"r","network":"global/networks/n"}`)
	must(t, s, "POST", natRegion+"addresses", `{"name":"nat"}`)
	out := func(name string) bool { return s.reachesInternet(s.instanceLink("zones/us-central1-a", name)) }
	if out("i") || !out("e") || out("second") || out("gone") {
		t.Fatal(out("i"), out("e"), out("second"), out("gone"))
	}
	const all = `"sourceSubnetworkIpRangesToNat":"ALL_SUBNETWORKS_ALL_IP_RANGES"`
	list := func(subs string) string {
		return `"sourceSubnetworkIpRangesToNat":"LIST_OF_SUBNETWORKS","subnetworks":[` + subs + `]`
	}
	const a, b = `{"name":"projects/nimbus-local/regions/us-central1/subnetworks/a"`, `{"name":"regions/us-central1/subnetworks/b"}`
	for _, c := range []struct {
		nat         string
		i, anywhere bool
	}{
		{all, true, true},
		{`"sourceSubnetworkIpRangesToNat":"ALL_SUBNETWORKS_ALL_PRIMARY_IP_RANGES","type":"PUBLIC"`, true, true},
		{``, false, false},
		{list(a + `}`), true, false},
		{list(b), false, false},
		{list(b + "," + a + `,"sourceIpRangesToNat":["PRIMARY_IP_RANGE"]}`), true, false},
		{list(a + `,"sourceIpRangesToNat":["ALL_IP_RANGES"]}`), true, false},
		{list(a + `,"sourceIpRangesToNat":["LIST_OF_SECONDARY_IP_RANGES"]}`), false, false},
		{all + `,"type":"PRIVATE"`, false, false},
		{all + `,"natIpAllocateOption":"MANUAL_ONLY"`, false, false},
		{all + `,"natIpAllocateOption":"MANUAL_ONLY","natIps":["projects/nimbus-local/regions/us-central1/addresses/nat"]`, true, true},
		{all + `,"natIpAllocateOption":"AUTO_ONLY"`, true, true},
		{all + `,"endpointTypes":["ENDPOINT_TYPE_SWG"]`, false, false},
		{all + `,"endpointTypes":["ENDPOINT_TYPE_VM"]`, true, true},
	} {
		settled(t, s, "PATCH", natRegion+"routers/r", `{"nats":[{"name":"x",`+strings.TrimPrefix(c.nat+`,"minPortsPerVm":64}]}`, ","))
		if out("i") != c.i || out("anywhere") != c.anywhere {
			t.Errorf("%s: %v %v", c.nat, out("i"), out("anywhere"))
		}
	}
	// A NAT serves its own network in its own region.
	settled(t, s, "DELETE", natRegion+"routers/r", "")
	settled(t, s, "POST", natRegion+"routers", `{"name":"o","network":"global/networks/other","nats":[{`+all+`}]}`)
	settled(t, s, "POST", computeBase+"regions/europe-west1/routers", `{"name":"eu","network":"global/networks/n","nats":[{`+all+`}]}`)
	if out("i") {
		t.Error("another network's NAT, or another region's")
	}
}

func TestARunningInstanceFollowsItsNat(t *testing.T) {
	s, f := natServer(t)
	settled(t, s, "POST", natZone, anInstance("i", onA))
	settled(t, s, "POST", natZone, anInstance("e", onA+external))
	const nat = `{"nats":[{"name":"x","sourceSubnetworkIpRangesToNat":"ALL_SUBNETWORKS_ALL_IP_RANGES"}]}`
	want := func(ways_ string) {
		t.Helper()
		if got := ways(f); got != ways_ {
			t.Fatalf("%q, want %q", got, ways_)
		}
	}
	want("close")
	settled(t, s, "POST", natRegion+"routers", `{"name":"r","network":"global/networks/n"}`)
	settled(t, s, "PATCH", natRegion+"routers/r", nat)
	want("close open")
	settled(t, s, "PATCH", natRegion+"routers/r", `{"description":"nothing about it"}`)
	want("close open")
	settled(t, s, "DELETE", natRegion+"routers/r", "")
	want("close open close")
	settled(t, s, "POST", natZone+"/i/addAccessConfig?networkInterface=nic0", `{"name":"ext","type":"ONE_TO_ONE_NAT"}`)
	want("close open close open")
	settled(t, s, "POST", natZone+"/e/deleteAccessConfig?networkInterface=nic0&accessConfig=External+NAT", "")
	want("close open close open close")

	// The next process finds both, and asks again for what they should have.
	s.settleRoutes()
	want("close open close open close")
	before := len(f.Ended)
	for _, i := range s.vms.All() {
		s.net.Adopt(context.Background(), i.Container, i.ResourceID)
	}
	s.settleRoutes()
	if n := len(f.Ended) - before; n != 4 {
		t.Error("each has its routes and its rules put in place again:", n)
	}
}

func TestANatHoldsTheSubnetworksItNames(t *testing.T) {
	s, _ := natServer(t)
	must(t, s, "POST", natRegion+"routers", `{"name":"r","network":"global/networks/n","nats":[{"name":"x",`+
		`"sourceSubnetworkIpRangesToNat":"LIST_OF_SUBNETWORKS","subnetworks":[{"name":"regions/us-central1/subnetworks/a"}]}]}`)
	if rec, _ := call(t, s, "DELETE", natRegion+"subnetworks/a", ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "routers/r") {
		t.Error(rec.Code, rec.Body)
	}
	must(t, s, "DELETE", natRegion+"subnetworks/b", "")
	must(t, s, "PATCH", natRegion+"routers/r", `{"nats":[]}`)
	must(t, s, "DELETE", natRegion+"subnetworks/a", "")
}

func TestAnExternalAddress(t *testing.T) {
	s, _ := natServer(t)
	must(t, s, "POST", natRegion+"addresses", `{"name":"mine","networkTier":"STANDARD"}`)
	kept := str(must(t, s, "GET", natRegion+"addresses/mine", "")["address"])
	settled(t, s, "POST", natZone, anInstance("e", onA+`,"accessConfigs":[{"natIP":"`+kept+`","networkTier":"STANDARD"}]`))
	settled(t, s, "POST", natZone, anInstance("i", onA))
	config := func(name string) map[string]any {
		nic := must(t, s, "GET", natZone+"/"+name, "")["networkInterfaces"].([]any)[0].(map[string]any)
		configs, _ := nic["accessConfigs"].([]any)
		if len(configs) == 0 {
			return nil
		}
		return configs[0].(map[string]any)
	}
	if c := config("e"); c["natIP"] != kept || c["networkTier"] != "STANDARD" || c["name"] != "External NAT" || c["type"] != "ONE_TO_ONE_NAT" {
		t.Error(c)
	}
	add := natZone + "/i/addAccessConfig?networkInterface="
	settled(t, s, "POST", add+"nic0", `{"name":"mine"}`)
	c := config("i")
	if !strings.HasPrefix(str(c["natIP"]), "198.1") || c["name"] != "mine" || c["networkTier"] != "PREMIUM" {
		t.Error(c)
	}
	if got := s.metadataDocument(must(t, s, "GET", natZone+"/i", ""))["instance/network-interfaces/0/access-configs/0/external-ip"]; got != c["natIP"] {
		t.Error(got)
	}
	for _, path := range []string{add + "nic0", add + "nic1", natZone + "/i/deleteAccessConfig?networkInterface=nic0&accessConfig=other"} {
		if rec, _ := call(t, s, "POST", path, `{}`); rec.Code != http.StatusBadRequest {
			t.Error(path, rec.Code, rec.Body)
		}
	}
	settled(t, s, "POST", natZone+"/i/deleteAccessConfig?networkInterface=nic0&accessConfig=mine", "")
	if c := config("i"); c != nil {
		t.Error(c)
	}
	if !slices.Contains([]string{"18", "19"}, strings.Split(externalIPFor("x"), ".")[1]) {
		t.Error(externalIPFor("x"))
	}
}
