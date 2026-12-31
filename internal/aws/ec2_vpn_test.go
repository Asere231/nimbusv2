package aws

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vpn"
)

// vpnLab is a VPC with a gateway, a customer's, and an instance.
type vpnLab struct {
	t                                 *testing.T
	s                                 *Server
	f                                 *docker.Fake
	vpc, subnet, table, vgw, cgw, web string
}

func newVPNLab(t *testing.T) *vpnLab {
	s := newTestServer(t)
	f := docker.NewFakeFor(t)
	f.Images[vpn.Image] = true
	f.ExecStreamFunc = func(string, []string, io.Reader, io.Writer, io.Writer) int { return 0 }
	s.UseDocker(f)
	l := &vpnLab{t: t, s: s, f: f}
	l.vpc = makeVPC(t, s, "10.0.0.0/16", "v")
	l.subnet = subnetIn(t, s, l.vpc, "10.0.1.0/24")
	l.table = s.routeTableOf(l.subnet, l.vpc).RouteTableID
	l.web = launched(t, s, "SubnetId="+l.subnet+"&PrivateIpAddress=10.0.1.5")
	l.vgw = l.one("Action=CreateVpnGateway&Type=ipsec.1", "vpnGatewayId")
	l.cgw = l.one("Action=CreateCustomerGateway&Type=ipsec.1&IpAddress=203.0.113.5&BgpAsn=65010", "customerGatewayId")
	t.Cleanup(s.waitForStarts)
	return l
}

func (l *vpnLab) one(q, name string) string {
	l.t.Helper()
	return field(l.t, mustEC2(l.t, l.s, q), name)
}

func (l *vpnLab) refused(q, code string) {
	l.t.Helper()
	if status, out := ec2(l.t, l.s, q); status != 400 || !strings.Contains(string(out), code) {
		l.t.Errorf("%s: %d %s, want %s", q, status, out, code)
	}
}

// says has the ends of a connection answer so when they are asked.
func (l *vpnLab) says(id string, first, second string) {
	l.s.waitForStarts()
	said := map[string]string{docker.Name("nimbus-ec2-vpn", id, id+"-1"): first, docker.Name("nimbus-ec2-vpn", id, id+"-2"): second}
	l.f.ExecFunc = func(name string, _ []string) ([]byte, error, bool) {
		out, ok := said[name]
		return []byte(out), nil, ok
	}
	l.s.askVPNs()
}

func TestAVPNLeadsWhereItsRoutesSay(t *testing.T) {
	l := newVPNLab(t)
	id := l.one("Action=CreateVpnConnection&Type=ipsec.1&CustomerGatewayId="+l.cgw+"&VpnGatewayId="+l.vgw+
		"&Options.StaticRoutesOnly=true&Options.TunnelOptions.1.PreSharedKey=abc.def_1&Options.TunnelOptions.1.TunnelInsideCidr=169.254.10.0/30&Options.TunnelOptions.2.IKEVersion.1.Value=ikev2", "vpnConnectionId")
	mustEC2(t, l.s, "Action=CreateVpnConnectionRoute&VpnConnectionId="+id+"&DestinationCidrBlock=192.168.50.0/24")
	l.s.waitForStarts()
	ends := func() (n int) {
		for _, c := range must(l.f.List(t.Context(), docker.LabelRole+"="+vpn.Role)) {
			if c.Running {
				n++
			}
		}
		return n
	}
	if ends() != 0 {
		t.Error("its gateway is on no VPC, and it runs")
	}
	mustEC2(t, l.s, "Action=AttachVpnGateway&VpnGatewayId="+l.vgw+"&VpcId="+l.vpc)
	l.says(id, "", "")
	if ends() != 2 {
		t.Fatal(ends(), "ends")
	}
	way := func(want map[string]string) {
		t.Helper()
		if got := l.s.networkOf(l.web).Via; !maps.Equal(got, want) {
			t.Errorf("%v, want %v", got, want)
		}
	}
	way(nil)
	mustEC2(t, l.s, "Action=CreateRoute&RouteTableId="+l.table+"&DestinationCidrBlock=192.168.0.0/16&GatewayId="+l.vgw)
	way(map[string]string{"192.168.0.0/16": ""}) // and not out by Docker's own way
	l.says(id, "up\n", "up\n")
	way(map[string]string{"192.168.0.0/16": "", "192.168.50.0/24": id + "/1"})
	if w := l.s.networkOf(id + "/1"); w.Peers["10.0.1.5"] != l.web || w.IP == "" || !w.Open {
		t.Error(w)
	}
	l.says(id, "", "up\n")
	way(map[string]string{"192.168.0.0/16": "", "192.168.50.0/24": id + "/2"})
	out := string(mustEC2(t, l.s, "Action=DescribeVpnConnections&VpnConnectionId.1="+id))
	if strings.Count(out, "<status>UP</status>") != 1 || !strings.Contains(out, "IPSEC IS DOWN") {
		t.Error(out)
	}

	// Propagation, while a tunnel is up.
	mustEC2(t, l.s, "Action=DeleteRoute&RouteTableId="+l.table+"&DestinationCidrBlock=192.168.0.0/16")
	way(map[string]string{})
	if len(l.s.networkOf(id+"/2").Peers) != 0 {
		t.Error("the other side reaches an instance that has no way back")
	}
	mustEC2(t, l.s, "Action=EnableVgwRoutePropagation&RouteTableId="+l.table+"&GatewayId="+l.vgw)
	way(map[string]string{"192.168.50.0/24": id + "/2"})
	if out := string(mustEC2(t, l.s, "Action=DescribeRouteTables&RouteTableId.1="+l.table)); !strings.Contains(out, "<origin>EnableVgwRoutePropagation</origin>") || !strings.Contains(strings.Join(strings.Fields(out), ""), "<gatewayId>"+l.vgw+"</gatewayId></item></propagatingVgwSet>") {
		t.Error(out)
	}
	mustEC2(t, l.s, "Action=CreateTags&ResourceId.1="+l.table+"&Tag.1.Key=a&Tag.1.Value=b")
	if res, _ := l.s.store.Get(l.table); strings.Contains(string(res.Body), "192.168.50") {
		t.Error("a propagated route was stored:", string(res.Body))
	}
	l.says(id, "", "")
	way(map[string]string{})

	// The keys are in the answer and nowhere else.
	var doc struct {
		Set []struct {
			Config  string `xml:"customerGatewayConfiguration"`
			Options struct {
				Tunnels []vpnTunnel `xml:"tunnelOptionSet>item"`
			} `xml:"options"`
		} `xml:"vpnConnectionSet>item"`
	}
	if err := xml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	var config struct {
		Tunnels []xmlTunnel `xml:"ipsec_tunnel"`
	}
	if err := xml.Unmarshal([]byte(doc.Set[0].Config), &config); err != nil {
		t.Fatal(err, doc.Set[0].Config)
	}
	first, second := config.Tunnels[0], config.Tunnels[1]
	if first.IKE.Key != "abc.def_1" || first.Gateway.Inside != "169.254.10.1" || first.Customer.Inside != "169.254.10.2" || first.Customer.Outside != "203.0.113.5" ||
		first.Gateway.Outside >= second.Gateway.Outside || len(second.IKE.Key) != 32 || second.IKE.Key != doc.Set[0].Options.Tunnels[1].PreSharedKey {
		t.Errorf("%+v", config)
	}
	res, _ := l.s.store.Get(id)
	if strings.Contains(string(res.Body), second.IKE.Key) || strings.Contains(string(res.Body), "abc.def_1") {
		t.Error("its body has a key:", string(res.Body))
	}

	// What is in use stays.
	l.refused("Action=DeleteVpnGateway&VpnGatewayId="+l.vgw, "IncorrectState")
	l.refused("Action=DeleteCustomerGateway&CustomerGatewayId="+l.cgw, "IncorrectState")
	l.refused("Action=DeleteVpnConnectionRoute&VpnConnectionId="+id+"&DestinationCidrBlock=10.9.0.0/16", "InvalidRoute.NotFound")
	mustEC2(t, l.s, "Action=DeleteVpnConnection&VpnConnectionId="+id)
	if ends() != 0 {
		t.Error("it was deleted, and it runs")
	}
	l.refused("Action=DescribeVpnConnections&VpnConnectionId.1="+id, "InvalidVpnConnectionID.NotFound")
	mustEC2(t, l.s, "Action=DetachVpnGateway&VpnGatewayId="+l.vgw+"&VpcId="+l.vpc)
	mustEC2(t, l.s, "Action=DeleteVpnGateway&VpnGatewayId="+l.vgw)
	if rt := l.s.findRouteTable(l.table); len(rt.PropagatingVgwSet) != 0 {
		t.Error("it is propagated from a gateway that is gone")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestADeviceAnnouncesItsRoutes(t *testing.T) {
	l := newVPNLab(t)
	mustEC2(t, l.s, "Action=AttachVpnGateway&VpnGatewayId="+l.vgw+"&VpcId="+l.vpc)
	mustEC2(t, l.s, "Action=EnableVgwRoutePropagation&RouteTableId="+l.table+"&GatewayId="+l.vgw)
	id := l.one("Action=CreateVpnConnection&Type=ipsec.1&CustomerGatewayId="+l.cgw+"&VpnGatewayId="+l.vgw, "vpnConnectionId")
	l.refused("Action=CreateVpnConnectionRoute&VpnConnectionId="+id+"&DestinationCidrBlock=192.168.50.0/24", "BGP")
	// One range is the VPC's own, and one is no range.
	l.says(id, "up\n192.168.60.0/24\n10.0.9.0/24\n$(reboot)\n", "up\n192.168.60.0/24\n")
	if got := l.s.networkOf(l.web).Via; got["192.168.60.0/24"] != id+"/1" || len(got) != 1 {
		t.Error(got)
	}
	if out := string(mustEC2(t, l.s, "Action=DescribeVpnConnections")); !strings.Contains(out, "2 BGP ROUTES") || !strings.Contains(out, "65010") {
		t.Error(out)
	}
	// A larger range goes there too, and the VPC's own addresses stay its own.
	l.says(id, "up\n0.0.0.0/0\n10.0.0.0/8\n10.0.0.0/16\n", "")
	if got := l.s.networkOf(l.web).Via; got["0.0.0.0/0"] != id+"/1" || got["10.0.0.0/8"] != id+"/1" || len(got) != 2 {
		t.Error(got)
	}
	// A route of the table's own goes before the one that is propagated, which
	// nobody can take away.
	l.refused("Action=DeleteRoute&RouteTableId="+l.table+"&DestinationCidrBlock=10.0.0.0/8", "InvalidRoute.NotFound")
	mustEC2(t, l.s, "Action=CreateRoute&RouteTableId="+l.table+"&DestinationCidrBlock=10.0.0.0/8&InstanceId="+l.web)
	if got := l.s.networkOf(l.web).Via; len(got) != 1 {
		t.Error("the table says otherwise:", got)
	}
	mustEC2(t, l.s, "Action=DeleteRoute&RouteTableId="+l.table+"&DestinationCidrBlock=10.0.0.0/8")
	l.says(id, "192.168.60.0/24\n", "")
	if got := l.s.networkOf(l.web).Via; len(got) != 0 {
		t.Error("the tunnel is down, and BGP has not noticed:", got)
	}

	// An end that stops is started again, by the next look but one.
	l.s.waitForStarts()
	if err := l.f.Remove(t.Context(), docker.Name("nimbus-ec2-vpn", id, id+"-1")); err != nil {
		t.Fatal(err)
	}
	l.s.vpnRetried = l.s.vpnRetried.Add(-1000 * vpnEvery)
	l.s.askVPNs()
	l.s.waitForStarts()
	if c, err := l.f.Inspect(t.Context(), docker.Name("nimbus-ec2-vpn", id, id+"-1")); err != nil || !c.Running {
		t.Error("it is not back:", err)
	}
}

func TestWhatAVPNIsNot(t *testing.T) {
	l := newVPNLab(t)
	create := "Action=CreateVpnConnection&Type=ipsec.1&CustomerGatewayId=" + l.cgw + "&VpnGatewayId=" + l.vgw
	for q, want := range map[string]string{
		"&TransitGatewayId=tgw-1":                                                                                          "transit",
		"&Options.EnableAcceleration=true":                                                                                 "EnableAcceleration",
		"&Options.TunnelInsideIpVersion=ipv6":                                                                              "TunnelInsideIpVersion",
		"&Options.TunnelOptions.1.PreSharedKey=short":                                                                      "PreSharedKey",
		"&Options.TunnelOptions.1.PreSharedKey=0bcdefghi":                                                                  "PreSharedKey",
		"&Options.TunnelOptions.1.PreSharedKey=abcdefgh%22%0Aid":                                                           "PreSharedKey",
		"&Options.TunnelOptions.1.TunnelInsideCidr=169.254.169.252/30":                                                     "reserves",
		"&Options.TunnelOptions.1.TunnelInsideCidr=10.0.0.0/30":                                                            "169.254.0.0/16",
		"&Options.TunnelOptions.2.StartupAction=start":                                                                     "StartupAction",
		"&Options.TunnelOptions.2.Phase1DHGroupNumber.1.Value=5":                                                           "phase 2",
		"&Options.TunnelOptions.2.Phase1EncryptionAlgorithm.1.Value=DES":                                                   "AES128",
		"&Options.TunnelOptions.1.TunnelInsideCidr=169.254.9.0/30&Options.TunnelOptions.2.TunnelInsideCidr=169.254.9.0/30": "Another tunnel",
		"&Options.TunnelOptions.1.LogOptions.CloudWatchLogOptions.LogEnabled=true":                                         "LogEnabled",
		"&Options.TunnelOptions.1.DPDTimeoutAction=none":                                                                   "only clear",
		"&Options.TunnelOptions.1.RekeyMarginTimeSeconds=1801":                                                             "half",
		"&Options.LocalIpv4NetworkCidr=x":                                                                                  "CIDR",
	} {
		l.refused(create+q, want)
	}
	l.refused("Action=CreateCustomerGateway&Type=ipsec.1&IpAddress=nowhere", "ipAddress")
	l.refused("Action=CreateCustomerGateway&Type=ipsec.1&CertificateArn=arn:x", "CertificateArn")
	if again := l.one("Action=CreateCustomerGateway&Type=ipsec.1&IpAddress=203.0.113.5&BgpAsn=65010", "customerGatewayId"); again != l.cgw {
		t.Error("the same device twice")
	}
	l.refused("Action=EnableVgwRoutePropagation&RouteTableId="+l.table+"&GatewayId="+l.vgw, "Gateway.NotAttached")
	mustEC2(t, l.s, "Action=AttachVpnGateway&VpnGatewayId="+l.vgw+"&VpcId="+l.vpc)
	other := l.one("Action=CreateVpnGateway&Type=ipsec.1&AmazonSideAsn=65500", "vpnGatewayId")
	l.refused("Action=AttachVpnGateway&VpnGatewayId="+other+"&VpcId="+l.vpc, "AttachmentLimitExceeded")
	l.refused("Action=DeleteVpc&VpcId="+l.vpc, "DependencyViolation")

	// Without the image nothing runs, and it says what to do.
	delete(l.f.Images, vpn.Image)
	id := l.one(create, "vpnConnectionId")
	l.s.waitForStarts()
	if out := string(mustEC2(t, l.s, "Action=DescribeVpnConnections&VpnConnectionId.1="+id)); !strings.Contains(out, "nimbus vpn get") {
		t.Error(out)
	}
}

func TestARestartKeepsAVPNAndFinishesItsDelete(t *testing.T) {
	l := newVPNLab(t)
	mustEC2(t, l.s, "Action=AttachVpnGateway&VpnGatewayId="+l.vgw+"&VpcId="+l.vpc)
	create := "Action=CreateVpnConnection&Type=ipsec.1&CustomerGatewayId=" + l.cgw + "&VpnGatewayId=" + l.vgw
	kept, gone := l.one(create, "vpnConnectionId"), l.one(create, "vpnConnectionId")
	l.s.waitForStarts()
	ran := len(l.f.Runs)
	l.s.store.MarkDeleting(gone)
	l.s.reattach(t.Context())
	l.s.waitForStarts()
	if l.s.store.Exists(gone) || !l.s.store.Exists(kept) {
		t.Error("the delete was not finished, or the other was deleted")
	}
	for id, want := range map[string]bool{kept: true, gone: false} {
		c, err := l.f.Inspect(t.Context(), docker.Name("nimbus-ec2-vpn", id, id+"-1"))
		if (err == nil && c.Running) != want {
			t.Error(id, "runs is not", want)
		}
	}
	if len(l.f.Runs) != ran {
		t.Error("an end that ran was replaced")
	}
	var b struct {
		Tunnels []json.RawMessage `json:"vgwTelemetry"`
	}
	res, _ := l.s.store.Get(kept)
	if json.Unmarshal(res.Body, &b); len(b.Tunnels) != 2 {
		t.Error(string(res.Body))
	}
}

// What a request names is what it is about: an id of another kind that has the
// field, or the id in other letters, was judged as one thing and used as another.
func TestAnIDIsItsOwnKinds(t *testing.T) {
	l := newVPNLab(t)
	mustEC2(t, l.s, "Action=AttachVpnGateway&VpnGatewayId="+l.vgw+"&VpcId="+l.vpc)
	id := l.one("Action=CreateVpnConnection&Type=ipsec.1&CustomerGatewayId="+l.cgw+"&VpnGatewayId="+l.vgw, "vpnConnectionId")
	for _, named := range []string{id, strings.ToUpper(l.vgw)} {
		l.refused("Action=DetachVpnGateway&VpnGatewayId="+named+"&VpcId="+l.vpc, "<Code>Invalid")
		l.refused("Action=EnableVgwRoutePropagation&GatewayId="+named+"&RouteTableId="+l.table, "<Code>Invalid")
	}
	l.refused("Action=CreateVpnConnection&Type=ipsec.1&CustomerGatewayId="+id+"&VpnGatewayId="+l.vgw, "NotFound")
	l.refused("Action=ModifyVpcAttribute&EnableDnsSupport.Value=true&VpcId="+l.subnet, "NotFound")

	other := l.one("Action=CreateVpnGateway&Type=ipsec.1", "vpnGatewayId")
	mustEC2(t, l.s, "Action=EnableVgwRoutePropagation&GatewayId="+l.vgw+"&RouteTableId="+l.table)
	mustEC2(t, l.s, "Action=DisableVgwRoutePropagation&GatewayId="+other+"&RouteTableId="+l.table)
	if tb := l.s.findRouteTable(l.table); len(tb.PropagatingVgwSet) != 1 {
		t.Errorf("another gateway's was turned off: %v", tb.PropagatingVgwSet)
	}
	mustEC2(t, l.s, "Action=DisableVgwRoutePropagation&GatewayId="+l.vgw+"&RouteTableId="+l.table)
	if tb := l.s.findRouteTable(l.table); len(tb.PropagatingVgwSet) != 0 {
		t.Error(tb.PropagatingVgwSet)
	}
}
