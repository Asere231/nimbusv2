package aws

import (
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func TestAPeeringCarriesWhatBothSidesRoute(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	one := func(q, name string) string { t.Helper(); return field(t, mustEC2(t, s, q), name) }
	a, b := makeVPC(t, s, "10.1.0.0/16", "a"), makeVPC(t, s, "10.2.0.0/16", "b")
	na, nb := subnetIn(t, s, a, "10.1.1.0/24"), subnetIn(t, s, b, "10.2.1.0/24")
	group := one("Action=CreateSecurityGroup&GroupName=web&GroupDescription=g&VpcId="+a, "groupId")
	mustEC2(t, s, "Action=AuthorizeSecurityGroupIngress&GroupId="+defaultGroupID(b)+"&IpPermissions.1.IpProtocol=tcp&IpPermissions.1.FromPort=80&IpPermissions.1.ToPort=80&IpPermissions.1.Groups.1.GroupId="+group)
	web := launched(t, s, "SubnetId="+na+"&PrivateIpAddress=10.1.1.5&SecurityGroupId.1="+group)
	db := launched(t, s, "SubnetId="+nb+"&PrivateIpAddress=10.2.1.5")
	reached := func(want bool) {
		t.Helper()
		x, y := s.networkOf(web), s.networkOf(db)
		if (x.Peers["10.2.1.5"] == db) != want || (y.Peers["10.1.1.5"] == web) != want || strings.Contains(said(y.In), "+tcp:80-80<10.1.1.5") != want {
			t.Errorf("want %v: %v %v %s", want, x.Peers, y.Peers, said(y.In))
		}
	}

	pcx := one("Action=CreateVpcPeeringConnection&VpcId="+a+"&PeerVpcId="+b+"&TagSpecification.1.ResourceType=vpc-peering-connection&TagSpecification.1.Tag.1.Key=Name&TagSpecification.1.Tag.1.Value=ab", "vpcPeeringConnectionId")
	ta, tb := s.routeTableOf(na, a).RouteTableID, s.routeTableOf(nb, b).RouteTableID
	if code, _ := ec2(t, s, "Action=CreateRoute&RouteTableId="+ta+"&DestinationCidrBlock=10.2.0.0/16&VpcPeeringConnectionId="+pcx); code != 400 {
		t.Error("a route over a connection that nobody accepted:", code)
	}
	if got := one("Action=AcceptVpcPeeringConnection&VpcPeeringConnectionId="+pcx, "code"); got != "active" {
		t.Error(got)
	}
	reached(false)
	mustEC2(t, s, "Action=CreateRoute&RouteTableId="+ta+"&DestinationCidrBlock=10.2.0.0/16&VpcPeeringConnectionId="+pcx)
	reached(false) // no way back
	mustEC2(t, s, "Action=CreateRoute&RouteTableId="+tb+"&DestinationCidrBlock=10.1.0.0/16&VpcPeeringConnectionId="+pcx)
	reached(true)

	// Not further than that, though both are peered with b.
	c := makeVPC(t, s, "10.3.0.0/16", "c")
	nc := subnetIn(t, s, c, "10.3.1.0/24")
	far := launched(t, s, "SubnetId="+nc+"&PrivateIpAddress=10.3.1.5")
	bc := one("Action=CreateVpcPeeringConnection&VpcId="+b+"&PeerVpcId="+c, "vpcPeeringConnectionId")
	mustEC2(t, s, "Action=AcceptVpcPeeringConnection&VpcPeeringConnectionId="+bc)
	mustEC2(t, s, "Action=CreateRoute&RouteTableId="+s.routeTableOf(nc, c).RouteTableID+"&DestinationCidrBlock=10.0.0.0/8&VpcPeeringConnectionId="+bc)
	if p := s.networkOf(far).Peers; len(p) != 0 {
		t.Error("a peer's peer:", p)
	}

	// Another between the same two is refused, and overlapping ranges fail.
	if code, _ := ec2(t, s, "Action=CreateVpcPeeringConnection&VpcId="+b+"&PeerVpcId="+a); code != 400 {
		t.Error("a second one:", code)
	}
	if got := one("Action=CreateVpcPeeringConnection&VpcId="+a+"&PeerVpcId="+makeVPC(t, s, "10.1.128.0/17", "d"), "code"); got != "failed" {
		t.Error("overlapping:", got)
	}
	for _, q := range []string{"&PeerOwnerId=111111111111", "&PeerRegion=eu-west-1"} {
		if code, out := ec2(t, s, "Action=CreateVpcPeeringConnection&VpcId="+a+"&PeerVpcId="+c+q); code != 400 || !strings.Contains(string(out), "UnsupportedOperation") {
			t.Error(q, code, string(out))
		}
	}
	x := one("Action=CreateVpcPeeringConnection&VpcId="+a+"&PeerVpcId="+c, "vpcPeeringConnectionId")
	mustEC2(t, s, "Action=RejectVpcPeeringConnection&VpcPeeringConnectionId="+x)
	if code, _ := ec2(t, s, "Action=AcceptVpcPeeringConnection&VpcPeeringConnectionId="+x); code != 400 {
		t.Error("accepted after a no")
	}

	mustEC2(t, s, "Action=DeleteVpcPeeringConnection&VpcPeeringConnectionId="+pcx)
	reached(false)
	if out := mustEC2(t, s, "Action=DescribeRouteTables&RouteTableId.1="+ta); !strings.Contains(string(out), "blackhole") {
		t.Error("its route goes nowhere:", string(out))
	}
	if code, out := ec2(t, s, "Action=DescribeVpcPeeringConnections&VpcPeeringConnectionId.1="+pcx); code != 400 || !strings.Contains(string(out), "InvalidVpcPeeringConnectionID.NotFound") {
		t.Error(code, string(out))
	}
}

func TestAPublicAddressIsTheInternetsAndANATsIsShared(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	one := func(q, name string) string { t.Helper(); return field(t, mustEC2(t, s, q), name) }
	v := makeVPC(t, s, "10.0.0.0/16", "v")
	open, closed := subnetIn(t, s, v, "10.0.1.0/24"), subnetIn(t, s, v, "10.0.2.0/24")
	gw := one("Action=CreateInternetGateway", "internetGatewayId")
	mustEC2(t, s, "Action=AttachInternetGateway&VpcId="+v+"&InternetGatewayId="+gw)
	table := one("Action=CreateRouteTable&VpcId="+v, "routeTableId")
	mustEC2(t, s, "Action=AssociateRouteTable&SubnetId="+open+"&RouteTableId="+table)
	mustEC2(t, s, "Action=CreateRoute&RouteTableId="+table+"&DestinationCidrBlock=0.0.0.0/0&GatewayId="+gw)
	web := launched(t, s, "NetworkInterface.1.SubnetId="+open+"&NetworkInterface.1.DeviceIndex=0&NetworkInterface.1.AssociatePublicIpAddress=true")
	quiet := launched(t, s, "NetworkInterface.1.SubnetId="+closed+"&NetworkInterface.1.DeviceIndex=0&NetworkInterface.1.AssociatePublicIpAddress=true")
	if w := s.networkOf(web); w.Public == "" || w.Public != w.LeavesAs {
		t.Error(w.Public, w.LeavesAs)
	}
	if w := s.networkOf(quiet); w.Public+w.LeavesAs != "" {
		t.Error("its subnet has no way to the internet, whatever address it has:", w.Public, w.LeavesAs)
	}
	alloc := one("Action=AllocateAddress&Domain=vpc", "allocationId")
	nat := one("Action=CreateNatGateway&SubnetId="+open+"&AllocationId="+alloc, "natGatewayId")
	mustEC2(t, s, "Action=CreateRoute&RouteTableId="+s.routeTableOf(closed, v).RouteTableID+"&DestinationCidrBlock=0.0.0.0/0&NatGatewayId="+nat)
	if w := s.networkOf(quiet); w.Public != "" || w.LeavesAs != one("Action=DescribeAddresses", "publicIp") {
		t.Error("through a NAT:", w.Public, w.LeavesAs)
	}
}
