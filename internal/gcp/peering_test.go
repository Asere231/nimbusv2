package gcp

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// twoNetworks are a and b, each with a subnetwork and an instance: 10.1.0.5 in
// us-central1 and 10.2.0.5 in us-east1.
func twoNetworks(t *testing.T) (s *Server, reach func(want bool)) {
	t.Helper()
	s = newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	for i, n := range []string{"a", "b"} {
		region := []string{"us-central1", "us-east1"}[i]
		must(t, s, "POST", computeBase+"global/networks", `{"name":"`+n+`","autoCreateSubnetworks":false}`)
		must(t, s, "POST", computeBase+"regions/"+region+"/subnetworks", fmt.Sprintf(`{"name":"%s","ipCidrRange":"10.%d.0.0/24","network":"global/networks/%s"}`, n, i+1, n))
		settled(t, s, "POST", computeBase+"zones/"+region+"-b/instances", fmt.Sprintf(`{"name":"%s","networkInterfaces":[{"network":"global/networks/%s","subnetwork":"regions/%s/subnetworks/%s","networkIP":"10.%d.0.5"}],"tags":{"items":["t"]}}`, n, n, region, n, i+1))
	}
	a, b := s.instanceLink("zones/us-central1-b", "a"), s.instanceLink("zones/us-east1-b", "b")
	return s, func(want bool) {
		t.Helper()
		if x, y := s.networkOf(a).Peers["10.2.0.5"] == b, s.networkOf(b).Peers["10.1.0.5"] == a; x != want || y != want {
			t.Errorf("a reaches b %v, b reaches a %v, want %v", x, y, want)
		}
	}
}

func TestAPeeringConnectsOnceBothSidesHaveOne(t *testing.T) {
	s, reach := twoNetworks(t)
	nets := computeBase + "global/networks/"
	state := func(n, want string) {
		t.Helper()
		if got := str(mapOf(asList(must(t, s, "GET", nets+n, "")["peerings"])[0])["state"]); got != want {
			t.Errorf("%s: %q, want %q", n, got, want)
		}
	}
	peer := func(n, other string) string {
		return `{"networkPeering":{"name":"to-` + other + `","network":"projects/nimbus-local/global/networks/` + other + `","exchangeSubnetRoutes":true}}`
	}
	settled(t, s, "POST", nets+"a/addPeering", peer("a", "b"))
	state("a", "INACTIVE")
	reach(false)
	settled(t, s, "POST", nets+"b/addPeering", peer("b", "a"))
	state("a", "ACTIVE")
	state("b", "ACTIVE")
	reach(true)
	if n := s.net.Stale(); n != 0 {
		t.Error(n, "containers do not have it")
	}

	// Its ranges count in a firewall rule, and its tags do not.
	settled(t, s, "POST", computeBase+"global/firewalls", `{"name":"f","network":"global/networks/b","allowed":[{"IPProtocol":"tcp"}],"sourceTags":["t"]}`)
	if got := saidRules(s.networkOf(s.instanceLink("zones/us-east1-b", "b")).In); strings.Contains(got, "10.1.0.5") {
		t.Error("a tag of the other network:", got)
	}

	settled(t, s, "PATCH", nets+"a/updatePeering", `{"networkPeering":{"name":"to-b","exportCustomRoutes":true}}`)
	if p := mapOf(asList(must(t, s, "GET", nets+"a", "")["peerings"])[0]); p["exportCustomRoutes"] != true || p["importCustomRoutes"] != false {
		t.Error(p)
	}
	for body, why := range map[string]string{peer("a", "a"): "itself", peer("a", "b"): "a second one", `{}`: "no name"} {
		if code, _ := do(t, s, "POST", nets+"a/addPeering", body); code != http.StatusBadRequest {
			t.Error(why, code)
		}
	}
	settled(t, s, "POST", nets+"b/removePeering", `{"name":"to-a"}`)
	state("a", "INACTIVE")
	reach(false)

	// Networks with the same addresses do not connect.
	must(t, s, "POST", computeBase+"global/networks", `{"name":"c","autoCreateSubnetworks":false}`)
	must(t, s, "POST", computeBase+"regions/us-east1/subnetworks", `{"name":"c","ipCidrRange":"10.1.0.0/25","network":"global/networks/c"}`)
	settled(t, s, "POST", nets+"a/addPeering", peer("a", "c"))
	if code, out := do(t, s, "POST", nets+"c/addPeering", peer("c", "a")); code != 400 || !strings.Contains(string(out), "overlaps") {
		t.Error(code, string(out))
	}
}

func TestAVPNCarriesOverABGPSession(t *testing.T) {
	s, reach := twoNetworks(t)
	region := func(r string) string { return computeBase + "regions/" + r + "/" }
	// Both ends of an HA VPN are in one region, so b has a router in a's.
	at := region("us-central1")
	for i, n := range []string{"a", "b"} {
		settled(t, s, "POST", at+"vpnGateways", `{"name":"`+n+`","network":"global/networks/`+n+`"}`)
		settled(t, s, "POST", at+"routers", fmt.Sprintf(`{"name":"%s","network":"global/networks/%s","bgp":{"asn":%d}}`, n, n, 64514+i))
	}
	tunnel := func(from, to, secret string) string {
		return `{"name":"` + from + `","vpnGateway":"regions/us-central1/vpnGateways/` + from + `","vpnGatewayInterface":0,"peerGcpGateway":"regions/us-central1/vpnGateways/` + to +
			`","router":"regions/us-central1/routers/` + from + `","sharedSecret":"` + secret + `"}`
	}
	status := func(want string) {
		t.Helper()
		if got := must(t, s, "GET", at+"vpnTunnels/a", ""); got["status"] != want || got["sharedSecret"] != "*************" {
			t.Error(got["status"], got["sharedSecret"], "want", want)
		}
	}
	settled(t, s, "POST", at+"vpnTunnels", tunnel("a", "b", "one"))
	status("FIRST_HANDSHAKE")
	settled(t, s, "POST", at+"vpnTunnels", tunnel("b", "a", "two"))
	status("AUTHORIZATION_ERROR")
	settled(t, s, "DELETE", at+"vpnTunnels/b", "")
	settled(t, s, "POST", at+"vpnTunnels", tunnel("b", "a", "one"))
	status("ESTABLISHED")
	reach(false) // no route is told yet

	session := func(n, own, peer string, asn int) {
		t.Helper()
		settled(t, s, "PATCH", at+"routers/"+n, fmt.Sprintf(`{"interfaces":[{"name":"i","ipRange":"%s/30","linkedVpnTunnel":"regions/us-central1/vpnTunnels/%s"}],
			"bgpPeers":[{"name":"p","interfaceName":"i","peerIpAddress":"%s","peerAsn":%d}]}`, own, n, peer, asn))
	}
	session("a", "169.254.0.1", "169.254.0.2", 64515)
	session("b", "169.254.0.2", "169.254.0.1", 64514)
	reach(false) // b's instance is in another region than its router
	settled(t, s, "PATCH", computeBase+"global/networks/b", `{"routingConfig":{"routingMode":"GLOBAL"}}`)
	reach(true)
	if n := s.net.Stale(); n != 0 {
		t.Error(n, "containers do not have it")
	}
	session("a", "169.254.0.1", "169.254.0.2", 65000)
	reach(false) // another AS number than b has

	for path, by := range map[string]string{"vpnGateways/a": "vpnTunnels/a", "routers/b": "vpnTunnels/b"} {
		if code, out := do(t, s, "DELETE", at+path, ""); code != 400 || !strings.Contains(string(out), by) {
			t.Error(path, "is in use:", code, string(out))
		}
	}
	for body, why := range map[string]string{
		`{"name":"x","targetVpnGateway":"y","sharedSecret":"s"}`:                                                                         "Classic VPN",
		`{"name":"x","vpnGateway":"regions/us-central1/vpnGateways/a","sharedSecret":"s"}`:                                               "router",
		strings.Replace(strings.Replace(tunnel("a", "b", "s"), `"name":"a"`, `"name":"x"`, 1), "vpnGateways/b", "vpnGateways/nobody", 1): "does not exist",
		strings.Replace(strings.Replace(tunnel("a", "b", "s"), `"name":"a"`, `"name":"x"`, 1), `Interface":0`, `Interface":2`, 1):        "interfaces 0 and 1",
	} {
		if code, out := do(t, s, "POST", at+"vpnTunnels", body); code != 400 || !strings.Contains(string(out), why) {
			t.Errorf("%s: %d %s", why, code, out)
		}
	}
	// A device that is nobody's here.
	must(t, s, "POST", computeBase+"global/externalVpnGateways", `{"name":"office","redundancyType":"SINGLE_IP_INTERNALLY_REDUNDANT","interfaces":[{"id":0,"ipAddress":"203.0.113.9"}]}`)
	must(t, s, "POST", at+"vpnTunnels", `{"name":"o","vpnGateway":"regions/us-central1/vpnGateways/a","vpnGatewayInterface":1,"peerExternalGateway":"global/externalVpnGateways/office","peerExternalGatewayInterface":0,"router":"regions/us-central1/routers/a","sharedSecret":"s"}`)
	if got := must(t, s, "GET", at+"vpnTunnels/o", ""); got["status"] != "NO_INCOMING_PACKETS" {
		t.Error(got["status"])
	}
}

func TestAnExternalAddressIsReachedAndANATsIsShared(t *testing.T) {
	s, _ := natServer(t)
	settled(t, s, "POST", natZone, `{"name":"web","networkInterfaces":[{`+onA+`,"networkIP":"10.0.0.10","accessConfigs":[{}]}]}`)
	settled(t, s, "POST", natZone, `{"name":"db","networkInterfaces":[{`+onA+`,"networkIP":"10.0.0.20"}]}`)
	web, db := s.instanceLink("zones/us-central1-a", "web"), s.instanceLink("zones/us-central1-a", "db")
	if w := s.networkOf(web); w.Public == "" || w.Public != w.LeavesAs {
		t.Error(w.Public, w.LeavesAs)
	}
	if w := s.networkOf(db); w.Public+w.LeavesAs != "" {
		t.Error(w.Public, w.LeavesAs)
	}
	settled(t, s, "POST", natRegion+"addresses", `{"name":"out"}`)
	ip := str(must(t, s, "GET", natRegion+"addresses/out", "")["address"])
	settled(t, s, "POST", natRegion+"routers", `{"name":"r","network":"global/networks/n","nats":[{"name":"x","natIpAllocateOption":"MANUAL_ONLY","natIps":["regions/us-central1/addresses/out"],"sourceSubnetworkIpRangesToNat":"ALL_SUBNETWORKS_ALL_IP_RANGES"}]}`)
	if w := s.networkOf(db); w.Public != "" || w.LeavesAs != ip || ip == "" {
		t.Error(w.Public, w.LeavesAs, ip)
	}
	settled(t, s, "PATCH", natRegion+"routers/r", `{"nats":[{"name":"x","natIpAllocateOption":"AUTO_ONLY","sourceSubnetworkIpRangesToNat":"ALL_SUBNETWORKS_ALL_IP_RANGES"}]}`)
	if w := s.networkOf(db); w.LeavesAs == ip || w.LeavesAs == "" {
		t.Error(w.LeavesAs)
	}
}

func do(t *testing.T, s *Server, method, path, body string) (int, []byte) {
	t.Helper()
	rec, _ := call(t, s, method, path, body)
	return rec.Code, rec.Body.Bytes()
}
