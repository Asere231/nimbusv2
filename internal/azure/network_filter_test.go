package azure

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// netLab is a resource group whose network parts are written in a word each.
type netLab struct {
	t   *testing.T
	srv *httptest.Server
	s   *Server
	rg  string
}

func newNetLab(t *testing.T) netLab {
	srv, s, _ := vmTestServer(t)
	l := netLab{t, srv, s, sub + "/resourceGroups/rg-net"}
	l.put(l.rg, `{"location":"eastus"}`)
	l.put(l.at("virtualNetworks/v"), `{"properties":{"addressSpace":{"addressPrefixes":["10.1.0.0/16"]}}}`)
	l.put(l.at("virtualNetworks/v/subnets/a"), `{"properties":{"addressPrefix":"10.1.1.0/24"}}`)
	return l
}

func (l netLab) at(part string) string { return l.rg + "/providers/Microsoft.Network/" + part }

func (l netLab) send(method, id, body string) (int, map[string]any) {
	l.t.Helper()
	var b map[string]any
	if body != "" {
		if err := json.Unmarshal([]byte(body), &b); err != nil {
			l.t.Fatal(err, body)
		}
		return do(l.t, l.srv, method, id, b)
	}
	return do(l.t, l.srv, method, id, nil)
}

func (l netLab) put(id, body string) map[string]any {
	l.t.Helper()
	code, got := l.send("PUT", id, body)
	if code > 299 {
		l.t.Fatalf("PUT %s = %d %v", id, code, got)
	}
	return got
}

func (l netLab) refused(method, id, body, code string) {
	l.t.Helper()
	status, got := l.send(method, id, body)
	if status != 400 || str(objAt(got, "error")["code"]) != code {
		l.t.Errorf("%s %s = %d %v, want 400 %s", method, id, status, got, code)
	}
}

func (l netLab) nic(name, subnet, more string) string {
	l.t.Helper()
	got := l.put(l.at("networkInterfaces/"+name), nicJSON(l.at("virtualNetworks/"+subnet), more))
	return str(objAt(asList(objAt(got, "properties")["ipConfigurations"])[0].(map[string]any), "properties")["privateIPAddress"])
}

func nicJSON(subnet, more string) string {
	return `{"location":"eastus","properties":{"ipConfigurations":[{"name":"c","properties":{"subnet":{"id":"` + subnet + `"}` + more + `}}]}}`
}

func (l netLab) vmID(name string) string {
	return l.rg + "/providers/Microsoft.Compute/virtualMachines/" + name
}

// vm makes a machine and its interface, and gives its address.
func (l netLab) vm(name, subnet, more string) string {
	l.t.Helper()
	ip := l.nic(name, subnet, more)
	l.put(l.vmID(name), strings.Replace(vmBody(""), sub+"/resourceGroups/rg-vm/providers/Microsoft.Network/networkInterfaces/nic", l.at("networkInterfaces/"+name), 1))
	waitForProvisioning(l.t, l.srv, l.vmID(name), "Succeeded")
	return ip
}

func (l netLab) want(vm string) cloudnet.Want { return l.s.networkOf(l.vmID(vm)) }

func saidRules(rules []cloudnet.Rule) string {
	var out []string
	for _, r := range rules {
		s := "+"
		if r.Deny {
			s = "-"
		}
		s += r.Proto
		if r.From != nil {
			s += fmt.Sprintf(" from %d-%d", r.From[0], r.From[1])
		}
		if r.Ports != nil {
			s += fmt.Sprintf(":%d-%d", r.Ports[0], r.Ports[1])
		}
		out = append(out, s+"<"+r.Peer)
	}
	return strings.Join(out, " ")
}

func rule(name, direction, access string, priority int, protocol, from, to, ports string) string {
	return fmt.Sprintf(`{"name":%q,"properties":{"direction":%q,"access":%q,"priority":%d,"protocol":%q,"sourceAddressPrefix":%q,"sourcePortRange":"*","destinationAddressPrefix":%q,"destinationPortRange":%q}}`,
		name, direction, access, priority, protocol, from, to, ports)
}

func TestAnInterfaceHasAnAddressOfItsSubnet(t *testing.T) {
	l := newNetLab(t)
	if a, b := l.nic("one", "v/subnets/a", ""), l.nic("two", "v/subnets/a", ""); a != "10.1.1.4" || b != "10.1.1.5" {
		t.Error("the first four are Azure's own:", a, b)
	}
	if again := l.nic("two", "v/subnets/a", `,"privateIPAddress":"10.1.1.99"`); again != "10.1.1.5" {
		t.Error("a dynamic address is kept, and is not the client's:", again)
	}
	static := func(ip string) string { return `,"privateIPAllocationMethod":"Static","privateIPAddress":"` + ip + `"` }
	if ip := l.nic("three", "v/subnets/a", static("10.1.1.50")); ip != "10.1.1.50" {
		t.Error(ip)
	}
	subnet := l.at("virtualNetworks/v/subnets/a")
	for ip, code := range map[string]string{
		"10.1.1.50": "PrivateIPAddressInUse", "10.1.1.3": "PrivateIPAddressInReservedRange",
		"10.1.1.255": "PrivateIPAddressInReservedRange", "10.1.2.9": "PrivateIPAddressNotInSubnet",
	} {
		l.refused("PUT", l.at("networkInterfaces/no"), nicJSON(subnet, static(ip)), code)
	}
	l.refused("PUT", l.at("networkInterfaces/no"), nicJSON(l.at("virtualNetworks/v/subnets/none"), ""), "InvalidResourceReference")
	l.put(l.at("virtualNetworks/v/subnets/small"), `{"properties":{"addressPrefix":"10.1.9.0/29"}}`)
	for i := range 3 {
		l.nic(fmt.Sprint("s", i), "v/subnets/small", "")
	}
	l.refused("PUT", l.at("networkInterfaces/no"), nicJSON(l.at("virtualNetworks/v/subnets/small"), ""), "SubnetIsFull")

	// Several at once, as Terraform makes them.
	l.put(l.at("virtualNetworks/v/subnets/many"), `{"properties":{"addressPrefix":"10.1.10.0/24"}}`)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.send("PUT", l.at(fmt.Sprint("networkInterfaces/m", i)), nicJSON(l.at("virtualNetworks/v/subnets/many"), ""))
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	l.s.eachNIC(func(id string, n nicBody) {
		if ip := n.Properties.Configs[0].Properties.Address; strings.HasPrefix(ip, "10.1.10.") {
			seen[ip] = true
		}
	})
	if len(seen) != 20 {
		t.Error(len(seen), "addresses for 20 interfaces")
	}
}

func TestARuleIsInItsGroupHoweverItWasWritten(t *testing.T) {
	l := newNetLab(t)
	g := l.at("networkSecurityGroups/g")
	l.put(g, `{"location":"eastus","properties":{"securityRules":[`+rule("inside", "Inbound", "Allow", 100, "Tcp", "*", "*", "80")+`]}}`)
	l.put(g+"/securityRules/alone", rule("alone", "Inbound", "Deny", 110, "*", "*", "*", "*"))
	names := func() string {
		_, got := l.send("GET", g, "")
		var out []string
		for _, r := range asList(objAt(got, "properties")["securityRules"]) {
			out = append(out, str(r.(map[string]any)["name"]))
		}
		_, list := l.send("GET", g+"/securityRules", "")
		if len(asList(list["value"])) != len(out) {
			t.Errorf("listed %v, inside %v", list["value"], out)
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != "inside alone" {
		t.Error(got)
	}
	l.refused("PUT", g+"/securityRules/same", rule("same", "Inbound", "Allow", 110, "*", "*", "*", "*"), "SecurityRuleConflict")
	l.put(g+"/securityRules/other", rule("other", "Outbound", "Allow", 110, "*", "*", "*", "*"))
	l.refused("PUT", g+"/securityRules/low", rule("low", "Inbound", "Allow", 99, "*", "*", "*", "*"), "SecurityRuleInvalidPriority")
	l.put(g, `{"location":"eastus","tags":{"a":"b"}}`) // says nothing of rules
	l.send("DELETE", g+"/securityRules/inside", "")
	if got := names(); got != "alone other" {
		t.Error(got)
	}
	_, got := l.send("GET", g, "")
	if n := len(asList(objAt(got, "properties")["defaultSecurityRules"])); n != 6 {
		t.Error(n, "default rules")
	}
	l.put(g, `{"location":"eastus","properties":{"securityRules":[]}}`)
	if got := names(); got != "" {
		t.Error(got)
	}
}

func TestSecurityGroupsDecideWhoReachesAMachine(t *testing.T) {
	l := newNetLab(t)
	web := l.vm("web", "v/subnets/a", `,"applicationSecurityGroups":[{"id":"`+l.at("applicationSecurityGroups/web")+`"}]`)
	db := l.vm("db", "v/subnets/a", "")

	// Without a group a machine is reached from its network alone.
	w := l.want("db")
	if saidRules(w.In) != "+<10.1.0.0/16" || saidRules(w.Out) != "+<" || w.AlsoIn != nil || !w.Filter || w.IP != db || w.Peers[web] != l.vmID("web") || !w.Open {
		t.Errorf("%+v", w)
	}

	l.put(l.at("networkSecurityGroups/sn"), `{"location":"eastus","properties":{"securityRules":[`+
		rule("no", "Inbound", "Deny", 200, "*", "*", "*", "*")+","+
		rule("pg", "Inbound", "Allow", 100, "Tcp", "10.1.0.0/16", "10.1.1.0/24", "5432-5433")+","+
		rule("elsewhere", "Inbound", "Allow", 101, "Tcp", "*", "10.1.7.0/24", "1")+","+
		rule("out", "Outbound", "Deny", 100, "Udp", "*", "Internet", "53")+`]}}`)
	l.put(l.at("virtualNetworks/v/subnets/a"), `{"properties":{"addressPrefix":"10.1.1.0/24","networkSecurityGroup":{"id":"`+l.at("networkSecurityGroups/SN")+`"}}}`)
	w = l.want("db")
	if got := saidRules(w.In); got != "+tcp:5432-5433<10.1.0.0/16 -< +<10.1.0.0/16 +<168.63.129.16 -<" {
		t.Error(got)
	}
	if got := saidRules(w.Out); !strings.HasPrefix(got, "-udp:53-53<") || strings.Contains(got, "-udp:53-53<10.1.") || !strings.HasSuffix(got, " -<") {
		t.Error(got)
	}
	if l.s.net.Stale() != 0 {
		t.Error("the running machines do not have it")
	}

	// The interface's group has to allow as well.
	asg := `{"name":"asg","properties":{"direction":"Inbound","access":"Allow","priority":100,"protocol":"*","sourceApplicationSecurityGroups":[{"id":"` + l.at("applicationSecurityGroups/web") +
		`"}],"sourcePortRanges":["1000-2000"],"destinationAddressPrefixes":["10.1.1.9","` + db + `"],"destinationPortRanges":["80","443"]}}`
	l.put(l.at("networkSecurityGroups/nic"), `{"location":"eastus","properties":{"securityRules":[`+asg+`]}}`)
	l.put(l.at("networkInterfaces/db"), strings.Replace(nicJSON(l.at("virtualNetworks/v/subnets/a"), ""), `"properties":{`, `"properties":{"networkSecurityGroup":{"id":"`+l.at("networkSecurityGroups/nic")+`"},`, 1))
	w = l.want("db")
	if got := saidRules(w.AlsoIn); !strings.HasPrefix(got, "+tcp from 1000-2000:80-80<"+web+" +tcp from 1000-2000:443-443<"+web+" +udp from 1000-2000:80-80<"+web+" ") {
		t.Error(got)
	}
	if !strings.Contains(saidRules(w.In), "5432") || w.IP != db {
		t.Error("the subnet's rules, and the address, are as they were:", w)
	}

	for _, id := range []string{"networkSecurityGroups/sn", "networkSecurityGroups/nic"} {
		l.refused("DELETE", l.at(id), "", "InUseNetworkSecurityGroupCannotBeDeleted")
	}
	l.refused("DELETE", l.at("virtualNetworks/v/subnets/a"), "", "InUseSubnetCannotBeDeleted")
	l.refused("DELETE", l.at("virtualNetworks/v"), "", "InUseSubnetCannotBeDeleted")
	l.refused("DELETE", l.at("networkInterfaces/db"), "", "NicInUse")
	_, nic := l.send("GET", l.at("networkInterfaces/db"), "")
	if str(objAt(nic, "properties", "virtualMachine")["id"]) != l.vmID("db") {
		t.Error("az reads a machine's addresses from this:", nic)
	}
	l.send("DELETE", l.vmID("db"), "")
	if len(l.want("web").Peers) != 0 || l.s.net.Stale() != 0 {
		t.Error("one that is gone is still there")
	}
	if code, got := l.send("DELETE", l.at("networkInterfaces/db"), ""); code > 299 {
		t.Error(code, got)
	}
}

// What cannot be worked out is closed, and what would make it so is refused.
func TestAMachineIsNeverLeftWithoutItsRules(t *testing.T) {
	l := newNetLab(t)
	ip := l.vm("m", "v/subnets/a", "")
	l.refused("PUT", l.at("virtualNetworks/v"), `{"properties":{"addressSpace":{"addressPrefixes":["10.1.0.0/16"]},"subnets":[]}}`, "InUseSubnetCannotBeDeleted")
	l.refused("PUT", l.vmID("thief"), strings.Replace(vmBody(""), sub+"/resourceGroups/rg-vm/providers/Microsoft.Network/networkInterfaces/nic", l.at("networkInterfaces/M"), 1), "NicInUse")

	g := l.at("networkSecurityGroups/g")
	good := `"direction":"Inbound","access":"Allow","priority":100,"protocol":"Tcp","sourceAddressPrefix":"*","sourcePortRange":"*","destinationAddressPrefix":"*","destinationPortRange":"22"`
	for bad, code := range map[string]string{
		`"destinationPortRange":""`: "DestinationPortRange", `"destinationPortRange":"9-1"`: "DestinationPortRange", `"sourcePortRange":"x"`: "SourcePortRange",
		`"access":"Maybe"`: "Access", `"direction":""`: "Direction", `"protocol":"99"`: "Protocol",
		`"sourceAddressPrefix":""`: "SourceAddressPrefix", `"destinationAddressPrefix":"10.0.0.300"`: "DestinationAddressPrefix",
	} {
		l.refused("PUT", g, `{"location":"eastus","properties":{"securityRules":[{"name":"r","properties":{`+good+","+bad+`}}]}}`, "SecurityRuleInvalid"+code)
	}
	l.refused("PUT", g, `{"location":"eastus","properties":{"securityRules":[{"name":"r","properties":{`+good+`,"destinationPortRange":22}}]}}`, "InvalidRequestFormat")

	for _, a := range []string{" 10.0.0.0/8", "10.0.0.0-10.0.0.9", "not a tag", "::ffff:10.0.0.0/104", "::ffff:10.0.0.1", "[::1]"} {
		l.refused("PUT", g, `{"location":"eastus","properties":{"securityRules":[`+rule("r", "Inbound", "Deny", 100, "*", a, "*", "*")+`]}}`, "SecurityRuleInvalidSourceAddressPrefix")
	}
	// And one that an older Nimbus stored: a deny denies all, an allow nothing.
	unread := groupView{me: guest{ip: ip}}
	var deny securityRule
	_ = json.Unmarshal([]byte(rule("r", "Inbound", "Deny", 100, "*", " 10.0.0.0/8", "*", "*")), &deny)
	if in, _ := unread.lists([]securityRule{deny}); saidRules(in) != "-<" {
		t.Error(saidRules(in))
	}
	deny.Properties.Access = "Allow"
	if in, _ := unread.lists([]securityRule{deny}); len(in) != 0 {
		t.Error(saidRules(in))
	}

	// A group that went with its own resource group lets nothing in.
	l.put(l.at("networkInterfaces/m"), strings.Replace(nicJSON(l.at("virtualNetworks/v/subnets/a"), ""), `"properties":{`, `"properties":{"networkSecurityGroup":{"id":"`+g+`"},`, 1))
	if w := l.want("m"); len(w.In)+len(w.Out) != 0 || !w.Filter || w.IP != ip {
		t.Errorf("%+v", w)
	}

	// Saved by a Nimbus that gave no addresses.
	nic := l.at("networkInterfaces/m")
	_ = l.s.store.Update(nic, func(body map[string]any) error {
		delete(objAt(asList(objAt(body, "properties")["ipConfigurations"])[0].(map[string]any), "properties"), "privateIPAddress")
		return nil
	})
	if w := l.want("m"); w.Open || !w.Filter || w.IP != "" {
		t.Errorf("an interface without an address is no reason to be open: %+v", w)
	}
	l.s.addressOldNICs()
	if w := l.want("m"); w.IP != ip {
		t.Errorf("%+v", w)
	}
	// An IPv6 configuration names no IPv4 address.
	l.put(l.at("networkInterfaces/six"), nicJSON(l.at("virtualNetworks/v/subnets/a"), `,"privateIPAddressVersion":"IPv6","privateIPAddress":"`+ip+`"`))
	var six nicBody
	l.s.read(l.at("networkInterfaces/six"), &six)
	if len(l.want("m").Peers) != 0 {
		t.Error(six)
	}
	l.refused("PUT", l.at("networkInterfaces/seven"), nicJSON(l.at("virtualNetworks/v/subnets/a"), `,"privateIPAddressVersion":"v4","privateIPAddress":"`+ip+`"`), "InvalidRequestFormat")
	// The same interface with a slash at its end is the same interface, and
	// one that is being written to a machine is that machine's already.
	vm := func(nic string) map[string]any {
		return map[string]any{"properties": map[string]any{"networkProfile": map[string]any{"networkInterfaces": []any{map[string]any{"id": nic}}}}}
	}
	if aerr := l.s.refuseTakenNIC(l.vmID("thief"), vm(l.at("networkInterfaces/m")+"/")); aerr == nil {
		t.Error("an interface was given twice")
	}
	first := l.s.refuseTakenNIC(l.vmID("one"), vm(l.at("networkInterfaces/six")))
	if second := l.s.refuseTakenNIC(l.vmID("two"), vm(l.at("networkInterfaces/six"))); first != nil || second == nil {
		t.Error(first, second)
	}
	// Written twice at once, it lets go when the second is stored.
	_ = l.s.refuseTakenNIC(l.vmID("one"), vm(l.at("networkInterfaces/other")))
	l.s.releaseHold(&l.s.vmPending, l.vmID("one"))
	if l.s.refuseTakenNIC(l.vmID("two"), vm(l.at("networkInterfaces/six"))) == nil {
		t.Error("the first write let go of what the second had")
	}
	l.s.releaseHold(&l.s.vmPending, l.vmID("one"))
	if aerr := l.s.refuseTakenNIC(l.vmID("two"), vm(l.at("networkInterfaces/six"))); aerr != nil {
		t.Error(aerr)
	}
}

func TestTheWayOutOfAnAzureSubnet(t *testing.T) {
	l := newNetLab(t)
	l.vm("m", "v/subnets/a", "")
	table, gw := l.at("routeTables/t"), l.at("natGateways/n")
	l.put(gw, `{"location":"eastus"}`)
	subnet := func(more string) {
		t.Helper()
		l.put(l.at("virtualNetworks/v/subnets/a"), `{"properties":{"addressPrefix":"10.1.1.0/24"`+more+`}}`)
	}
	open := func(want bool, why string) {
		t.Helper()
		if l.want("m").Open != want || l.s.net.Stale() != 0 {
			t.Errorf("%s: open is %v, want %v; %d are not told", why, !want, want, l.s.net.Stale())
		}
	}
	open(true, "the default way out")
	const private = `,"defaultOutboundAccess":false`
	subnet(private)
	open(false, "a private subnet")
	subnet(private + `,"natGateway":{"id":"` + gw + `"}`)
	open(false, "a gateway without an address")
	l.put(gw, `{"location":"eastus","properties":{"publicIpAddresses":[{"id":"`+l.at("publicIPAddresses/p")+`"}]}}`)
	open(true, "a gateway with one")
	l.put(table, `{"location":"eastus"}`)
	routed := private + `,"natGateway":{"id":"` + gw + `"},"routeTable":{"id":"` + table + `"}`
	subnet(routed)
	open(true, "an empty table")
	l.put(table+"/routes/all", `{"properties":{"addressPrefix":"0.0.0.0/0","nextHopType":"VirtualAppliance","nextHopIpAddress":"10.1.0.4"}}`)
	open(false, "through an appliance that is not here")
	l.put(table+"/routes/all", `{"properties":{"addressPrefix":"0.0.0.0/0","nextHopType":"Internet"}}`)
	open(true, "straight out")
	l.put(table+"/routes/half", `{"properties":{"addressPrefix":"128.0.0.0/1","nextHopType":"None"}}`)
	open(false, "half of it")
	l.send("DELETE", table+"/routes/half", "")
	open(true, "whole again")
	l.refused("DELETE", table, "", "InUseRouteTableCannotBeDeleted")
	subnet(private)
	open(false, "private")
	l.put(l.at("networkInterfaces/m"), nicJSON(l.at("virtualNetworks/v/subnets/a"), `,"publicIPAddress":{"id":"`+l.at("publicIPAddresses/p")+`"}`))
	open(true, "an address of its own")
	pool := l.at("loadBalancers/lb/backendAddressPools/b")
	l.put(l.at("networkInterfaces/m"), nicJSON(l.at("virtualNetworks/v/subnets/a"), `,"loadBalancerBackendAddressPools":[{"id":"`+pool+`"}]`))
	open(false, "a pool of no balancer")
	l.put(l.at("loadBalancers/lb"), `{"location":"eastus","properties":{"outboundRules":[{"name":"o","properties":{"backendAddressPool":{"id":"`+strings.ToUpper(pool)+`"}}}]}}`)
	open(true, "an outbound rule")
	if got := l.put(l.at("publicIPAddresses/p"), `{"location":"eastus","properties":{"publicIPAllocationMethod":"Static"}}`); !strings.HasPrefix(str(objAt(got, "properties")["ipAddress"]), "198.1") {
		t.Error("a public address that nobody can read:", got)
	}
}

func TestPeeredNetworksReachEachOtherAndNoFurther(t *testing.T) {
	l := newNetLab(t)
	for i, n := range []string{"b", "c"} {
		l.put(l.at("virtualNetworks/"+n), fmt.Sprintf(`{"properties":{"addressSpace":{"addressPrefixes":["10.%d.0.0/16"]}}}`, i+2))
		l.put(l.at("virtualNetworks/"+n+"/subnets/a"), fmt.Sprintf(`{"properties":{"addressPrefix":"10.%d.1.0/24"}}`, i+2))
		l.vm(n, n+"/subnets/a", "")
	}
	l.vm("v", "v/subnets/a", "")
	peers := func(want string) {
		t.Helper()
		var got []string
		for _, n := range []string{"b", "c", "v"} {
			w := l.want(n)
			var ips []string
			for ip := range w.Peers {
				ips = append(ips, ip)
			}
			slices.Sort(ips)
			got = append(got, n+":"+strings.Join(ips, ","))
		}
		if s := strings.Join(got, " "); s != want || l.s.net.Stale() != 0 {
			t.Errorf("%s, want %s; %d are not told", s, want, l.s.net.Stale())
		}
	}
	peer := func(from, to, more string) string {
		t.Helper()
		got := l.put(l.at("virtualNetworks/"+from+"/virtualNetworkPeerings/"+to), `{"properties":{"remoteVirtualNetwork":{"id":"`+l.at("virtualNetworks/"+to)+`"}`+more+`}}`)
		return str(objAt(got, "properties")["peeringState"])
	}
	peers("b: c: v:")
	if got := peer("v", "b", ""); got != "Initiated" {
		t.Error(got)
	}
	peers("b: c: v:")
	if got := peer("b", "v", ""); got != "Connected" {
		t.Error(got)
	}
	peer("v", "c", "")
	peer("c", "v", "")
	peers("b:10.1.1.4 c:10.1.1.4 v:10.2.1.4,10.3.1.4")
	if got := saidRules(l.want("b").In); got != "+<10.2.0.0/16 +<10.1.0.0/16" {
		t.Error("the tag VirtualNetwork has the peered ranges in it:", got)
	}
	peer("c", "v", `,"allowVirtualNetworkAccess":false`)
	peers("b:10.1.1.4 c: v:10.2.1.4")

	// A route may take a peer away, and one as wide as the network's does.
	l.put(l.at("routeTables/t"), `{"location":"eastus","properties":{"routes":[{"name":"r","properties":{"addressPrefix":"10.1.0.0/16","nextHopType":"None"}}]}}`)
	l.put(l.at("virtualNetworks/b/subnets/a"), `{"properties":{"addressPrefix":"10.2.1.0/24","routeTable":{"id":"`+l.at("routeTables/t")+`"}}}`)
	peers("b: c: v:10.2.1.4")
	l.put(l.at("routeTables/t"), `{"location":"eastus","properties":{"routes":[{"name":"r","properties":{"addressPrefix":"10.0.0.0/8","nextHopType":"None"}}]}}`)
	peers("b:10.1.1.4 c: v:10.2.1.4")

	l.send("DELETE", l.at("virtualNetworks/v/virtualNetworkPeerings/b"), "")
	peers("b: c: v:")
	if _, got := l.send("GET", l.at("virtualNetworks/b/virtualNetworkPeerings/v"), ""); str(objAt(got, "properties")["peeringState"]) != "Disconnected" {
		t.Error(got)
	}
}

// Terraform makes both halves of a peering at once. Each looked for the other
// before either was stored, and both said Initiated for good.
func TestTwoPeeringsMadeAtOnceAreConnected(t *testing.T) {
	l := newNetLab(t)
	l.put(l.at("virtualNetworks/b"), `{"properties":{"addressSpace":{"addressPrefixes":["10.2.0.0/16"]}}}`)
	halves := [][2]string{{"v", "b"}, {"b", "v"}}
	path := func(h [2]string) string {
		return l.at("virtualNetworks/" + h[0] + "/virtualNetworkPeerings/" + h[1])
	}
	for round := 0; round < 100; round++ {
		var wg sync.WaitGroup
		for _, h := range halves {
			wg.Add(1)
			go func() {
				defer wg.Done()
				l.send("PUT", path(h), `{"properties":{"remoteVirtualNetwork":{"id":"`+l.at("virtualNetworks/"+h[1])+`"}}}`)
			}()
		}
		wg.Wait()
		for _, h := range halves {
			_, got := l.send("GET", path(h), "")
			if state := str(objAt(got, "properties")["peeringState"]); state != "Connected" {
				t.Fatalf("round %d: %s to %s is %q", round, h[0], h[1], state)
			}
		}
		for _, h := range halves {
			l.send("DELETE", path(h), "")
		}
	}
}

func TestWhatIsOutsideANetwork(t *testing.T) {
	for _, c := range []struct {
		near []string
		in   map[string]bool
	}{
		{nil, map[string]bool{"10.0.0.1": true}},
		{[]string{"10.1.0.0/16", "10.2.0.0/16", "x", "fd00::/8"}, map[string]bool{"10.1.0.0": false, "10.2.255.255": false, "10.0.255.255": true, "10.3.0.0": true, "255.255.255.255": true, "0.0.0.0": true}},
		{[]string{"0.0.0.0/0"}, map[string]bool{"1.1.1.1": false}},
	} {
		out := outsideOf(c.near)
		for ip, want := range c.in {
			n := 0
			for _, r := range out {
				if netip.MustParsePrefix(r).Contains(netip.MustParseAddr(ip)) {
					n++
				}
			}
			if n > 1 || (n == 1) != want {
				t.Errorf("%v: %s is in %d of %v", c.near, ip, n, out)
			}
		}
	}
}

func TestAMachineFindsTheOthersByName(t *testing.T) {
	l := newNetLab(t)
	l.put(l.at("virtualNetworks/w"), `{"properties":{"addressSpace":{"addressPrefixes":["10.2.0.0/16"]}}}`)
	l.put(l.at("virtualNetworks/w/subnets/a"), `{"properties":{"addressPrefix":"10.2.1.0/24"}}`)
	ip := map[string]string{"one": l.nic("one", "v/subnets/a", ""), "two": l.nic("two", "v/subnets/a", ""), "far": l.nic("far", "w/subnets/a", "")}
	for name := range ip {
		l.put(l.vmID(name), `{"location":"eastus","properties":{"osProfile":{"computerName":"host-`+name+`"},"networkProfile":{"networkInterfaces":[{"id":"`+l.at("networkInterfaces/"+name)+`"}]}}}`)
	}
	l.s.waitForProvisions()
	_, nic := l.send("GET", l.at("networkInterfaces/two"), "")
	suffix := str(objAt(nic, "properties", "dnsSettings")["internalDomainNameSuffix"])
	names := l.s.networkOf(l.vmID("one")).Names
	if len(names) != 2 || suffix == "" || strings.Join(names[ip["two"]], " ") != "host-two."+suffix+" host-two" {
		t.Error(suffix, names)
	}
	// A later machine takes neither its name nor one of the internet.
	for i, name := range []string{"HOST-two", "pypi.org", "localhost"} {
		nic := fmt.Sprint("late", i)
		at := l.nic(nic, "v/subnets/a", "")
		l.put(l.vmID(nic), `{"location":"eastus","properties":{"osProfile":{"computerName":"`+name+`"},"networkProfile":{"networkInterfaces":[{"id":"`+l.at("networkInterfaces/"+nic)+`"}]}}}`)
		if got := l.s.networkOf(l.vmID("one")).Names; name != "localhost" && len(got[at]) != 0 || len(got[ip["two"]]) != 2 {
			t.Error(name, got)
		}
	}
	// Nor does an older one that takes another name later, or comes from elsewhere.
	if code, got := l.send("PUT", l.vmID("one"), `{"location":"eastus","properties":{"osProfile":{"computerName":"host-two"},"networkProfile":{"networkInterfaces":[{"id":"`+l.at("networkInterfaces/one")+`"}]}}}`); code != 409 || errorCode(got) != "PropertyChangeNotAllowed" {
		t.Error(code, got)
	}
	mine := `"networkProfile":{"networkInterfaces":[{"id":"` + l.at("networkInterfaces/one") + `"}]}`
	l.put(l.vmID("one"), `{"location":"eastus","properties":{`+mine+`}}`)
	for _, os := range []string{`"osProfile":{"computerName":"host-two"}`, `"OSProfile":{"ComputerName":"host-two"}`, `"osProfile":{"computerName":"host-one"},"osprofile":{"computername":"host-two"}`} {
		if code, got := l.send("PUT", l.vmID("one"), `{"location":"eastus","properties":{`+os+`,`+mine+`}}`); code != 409 {
			t.Error(os, code, got)
		}
	}
	_, was := l.send("GET", l.at("networkInterfaces/one"), "")
	was["nimbuſNamedSince"], was["NimbusNamedSince"] = "2001-01-01T00:00:00Z", "2001-01-01T00:00:00Z"
	raw, _ := json.Marshal(was)
	l.send("PUT", l.at("networkInterfaces/one"), string(raw))
	one, _ := l.s.store.Get(l.vmID("one"))
	if g, _ := l.s.guestOf(one); g.since.Year() == 2001 {
		t.Error("a client said since when it has its name")
	}
	l.send("PATCH", l.at("networkInterfaces/one"), `{"properties":{"dnsSettings":{"internalDnsNameLabel":"host-two"}}}`)
	if got := l.s.networkOf(l.vmID("two")).Names; strings.Contains(strings.Join(got[ip["one"]], " "), "host-two") || len(got[ip["two"]]) != 2 {
		t.Error("an older machine took the name:", got)
	}
	l.s.waitForProvisions()
	_, far := l.send("GET", l.at("networkInterfaces/far"), "")
	if str(objAt(far, "properties", "dnsSettings")["internalDomainNameSuffix"]) == suffix {
		t.Error("two networks have one domain")
	}
	l.put(l.at("virtualNetworks/v"), `{"properties":{"addressSpace":{"addressPrefixes":["10.1.0.0/16"]},"dhcpOptions":{"dnsServers":["10.1.1.4"]},"subnets":[{"name":"a","properties":{"addressPrefix":"10.1.1.0/24"}}]}}`)
	if names := l.s.networkOf(l.vmID("one")).Names; len(names) != 0 {
		t.Error("a network with a name server of its own:", names)
	}
}
