package azure

import (
	"fmt"
	"github.com/Asere231/nimbusv2/internal/core"
	"strings"
	"testing"
)

func TestAVPNConnectsWhatBothSidesConnectWithOneKey(t *testing.T) {
	l := newNetLab(t)
	l.put(l.at("virtualNetworks/w"), `{"properties":{"addressSpace":{"addressPrefixes":["10.2.0.0/16"]}}}`)
	l.put(l.at("virtualNetworks/w/subnets/a"), `{"properties":{"addressPrefix":"10.2.1.0/24"}}`)
	near, far := l.vm("near", "v/subnets/a", ""), l.vm("far", "w/subnets/a", "")
	reach := func(want bool, why string) {
		t.Helper()
		x, y := l.want("near"), l.want("far")
		if (x.Peers[far] != "") != want || (y.Peers[near] != "") != want || strings.Contains(saidRules(y.In), "<10.1.0.0/16") != want {
			t.Errorf("%s: want %v: %v %v %s", why, want, x.Peers, y.Peers, saidRules(y.In))
		}
		if n := l.s.net.Stale(); n != 0 {
			t.Error(why, n, "machines are not told")
		}
	}
	gateway := func(name, vnet, subnet, ip string) string {
		return `{"location":"eastus","properties":{"gatewayType":"Vpn","vpnType":"RouteBased","sku":{"name":"VpnGw1"},"ipConfigurations":[{"name":"c","properties":{"subnet":{"id":"` +
			l.at("virtualNetworks/"+vnet+"/subnets/"+subnet) + `"},"publicIPAddress":{"id":"` + l.at("publicIPAddresses/"+ip) + `"}}}]}}`
	}
	address := map[string]string{}
	for i, n := range []string{"v", "w"} {
		l.put(l.at("virtualNetworks/"+n+"/subnets/GatewaySubnet"), fmt.Sprintf(`{"properties":{"addressPrefix":"10.%d.255.0/27"}}`, i+1))
		address[n] = str(objAt(l.put(l.at("publicIPAddresses/"+n), `{"location":"eastus","properties":{"publicIPAllocationMethod":"Static"}}`), "properties")["ipAddress"])
		if n == "v" {
			l.refused("PUT", l.at("virtualNetworkGateways/v"), gateway(n, n, "a", n), "BadRequest")
		}
		l.put(l.at("virtualNetworkGateways/"+n), gateway(n, n, "GatewaySubnet", n))
	}
	connect := func(from, far, key string) string {
		return `{"location":"eastus","properties":{"connectionType":"Vnet2Vnet","virtualNetworkGateway1":{"id":"` + l.at("virtualNetworkGateways/"+from) +
			`"},"virtualNetworkGateway2":{"id":"` + l.at("virtualNetworkGateways/"+far) + `"},"sharedKey":"` + key + `"}}`
	}
	status := func(want string) {
		t.Helper()
		_, got := l.send("GET", l.at("connections/v"), "")
		if p := objAt(got, "properties"); p["connectionStatus"] != want || p["sharedKey"] != nil {
			t.Error(p["connectionStatus"], p["sharedKey"], "want", want)
		}
	}
	l.put(l.at("connections/v"), connect("v", "w", "one"))
	status("NotConnected")
	reach(false, "one side")
	l.put(l.at("connections/w"), connect("w", "v", "two"))
	reach(false, "two keys")
	if code, got := l.send("PUT", l.at("connections/w/sharedkey"), `{"value":"one"}`); code != 200 || got["value"] != "one" {
		t.Error(code, got)
	}
	if _, got := l.send("GET", l.at("connections/w/sharedkey"), ""); got["value"] != "one" {
		t.Error(got)
	}
	status("Connected")
	reach(true, "both")
	l.refused("DELETE", l.at("virtualNetworkGateways/w"), "", "InUseGatewayCannotBeDeleted")

	table := l.at("routeTables/t")
	l.put(table, `{"location":"eastus","properties":{"disableBgpRoutePropagation":true}}`)
	subnet := l.at("virtualNetworks/w/subnets/a")
	l.put(subnet, `{"properties":{"addressPrefix":"10.2.1.0/24","routeTable":{"id":"`+table+`"}}}`)
	if x := l.want("near").Peers[far]; x != "" {
		t.Error("a subnet without the gateway's routes answers", x)
	}
	l.put(subnet, `{"properties":{"addressPrefix":"10.2.1.0/24"}}`)
	reach(true, "with them")

	// Described as devices: each by its address and the ranges behind it.
	device := func(n, ranges string) {
		l.put(l.at("localNetworkGateways/"+n), `{"location":"eastus","properties":{"gatewayIpAddress":"`+address[n]+`","localNetworkAddressSpace":{"addressPrefixes":["`+ranges+`"]}}}`)
	}
	device("v", "10.1.0.0/16")
	device("w", "10.2.7.0/24")
	for from, far := range map[string]string{"v": "w", "w": "v"} {
		l.put(l.at("connections/"+from), `{"location":"eastus","properties":{"connectionType":"IPsec","virtualNetworkGateway1":{"id":"`+l.at("virtualNetworkGateways/"+from)+
			`"},"localNetworkGateway2":{"id":"`+l.at("localNetworkGateways/"+far)+`"},"sharedKey":"k"}}`)
	}
	status("Connected")
	if x := l.want("near").Peers[far]; x != "" {
		t.Error("it is in no range that the connection says is there:", x)
	}
	device("w", "10.2.0.0/16")
	reach(true, "as devices")
	l.send("DELETE", l.at("connections/w"), "")
	status("NotConnected")
	reach(false, "one side gone")
}

func TestAPublicAddressOfAMachine(t *testing.T) {
	l := newNetLab(t)
	ip := str(objAt(l.put(l.at("publicIPAddresses/p"), `{"location":"eastus","properties":{}}`), "properties")["ipAddress"])
	l.vm("web", "v/subnets/a", `,"publicIPAddress":{"id":"`+l.at("publicIPAddresses/p")+`"}`)
	l.vm("db", "v/subnets/a", "")
	if w := l.want("web"); w.Public != ip || w.LeavesAs != ip || ip == "" {
		t.Error(w.Public, w.LeavesAs, ip)
	}
	if w := l.want("db"); w.Public != "" || w.LeavesAs == "" || w.LeavesAs == ip {
		t.Error("it leaves by an address of Azure's:", w.Public, w.LeavesAs)
	}
	nat := str(objAt(l.put(l.at("publicIPAddresses/n"), `{"location":"eastus","properties":{}}`), "properties")["ipAddress"])
	l.put(l.at("natGateways/g"), `{"location":"eastus","properties":{"publicIpAddresses":[{"id":"`+l.at("publicIPAddresses/n")+`"}]}}`)
	l.put(l.at("virtualNetworks/v/subnets/a"), `{"properties":{"addressPrefix":"10.1.1.0/24","natGateway":{"id":"`+l.at("natGateways/g")+`"}}}`)
	if w := l.want("web"); w.Public != ip || w.LeavesAs != nat {
		t.Error("a NAT gateway comes first on the way out:", w.Public, w.LeavesAs)
	}
}

// A connection of a Nimbus from before 2026-12-28 has its key in the body.
func TestAnOldConnectionsKeyIsTakenOut(t *testing.T) {
	store, _ := core.NewStore(core.NewBus(10), "")
	id := "/subscriptions/s/resourceGroups/rg/providers/Microsoft.Network/connections/c"
	store.Put(&core.Resource{Cloud: "azure", ID: id, Type: typeConnection, Name: "c", Body: []byte(`{"id":"` + id + `","properties":{"sharedKey":"old"}}`)})
	New(Config{}, store, core.NewBus(10))
	res, err := store.Get(id)
	if err != nil || strings.Contains(string(res.Body), "sharedKey") || res.Secrets["sharedKey"] != "old" {
		t.Error(err, string(res.Body), res.Secrets)
	}
}
