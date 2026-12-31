package aws

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// said is a list of rules in short: "+tcp:80-80<10.0.0.5".
func said(rules []cloudnet.Rule) string {
	var out []string
	for _, r := range rules {
		s := "+"
		if r.Deny {
			s = "-"
		}
		s += r.Proto
		if r.Ports != nil {
			s += fmt.Sprintf(":%d-%d", r.Ports[0], r.Ports[1])
		}
		if r.ICMP != nil {
			s += fmt.Sprintf(":%d/%d", r.ICMP[0], r.ICMP[1])
		}
		out = append(out, s+"<"+r.Peer)
	}
	return strings.Join(out, " ")
}

func TestSecurityGroupsDecideWhatGetsIn(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	sn := subnetIn(t, s, vpcID, "10.0.1.0/24")
	group := func(name string) string {
		return field(t, mustEC2(t, s, "Action=CreateSecurityGroup&GroupName="+name+"&GroupDescription=g&VpcId="+vpcID), "groupId")
	}
	web, db := group("web"), group("db")
	allow := func(action, id, rule string) {
		mustEC2(t, s, "Action="+action+"&GroupId="+id+"&"+rule)
	}
	const one = "IpPermissions.1."
	allow("AuthorizeSecurityGroupIngress", web, one+"IpProtocol=tcp&"+one+"FromPort=80&"+one+"ToPort=80&"+one+"IpRanges.1.CidrIp=0.0.0.0/0")
	allow("AuthorizeSecurityGroupIngress", web, one+"IpProtocol=icmp&"+one+"FromPort=8&"+one+"ToPort=-1&"+one+"IpRanges.1.CidrIp=10.0.0.0/16")
	allow("AuthorizeSecurityGroupIngress", db, one+"IpProtocol=tcp&"+one+"FromPort=5432&"+one+"ToPort=5432&"+one+"Groups.1.GroupId="+web)
	allow("RevokeSecurityGroupEgress", db, one+"IpProtocol=-1&"+one+"IpRanges.1.CidrIp=0.0.0.0/0")

	w1 := launched(t, s, "SubnetId="+sn+"&PrivateIpAddress=10.0.1.10&SecurityGroupId.1="+web)
	w2 := launched(t, s, "SubnetId="+sn+"&PrivateIpAddress=10.0.1.11&SecurityGroupId.1="+web+"&SecurityGroupId.2="+db)
	d := launched(t, s, "SubnetId="+sn+"&PrivateIpAddress=10.0.1.20&SecurityGroupId.1="+db)
	n1 := launched(t, s, "SubnetId="+sn+"&PrivateIpAddress=10.0.1.30")
	launched(t, s, "SubnetId="+sn+"&PrivateIpAddress=10.0.1.31")
	other := makeVPC(t, s, "10.0.0.0/16", "other")
	launched(t, s, "PrivateIpAddress=10.0.1.10&SubnetId="+subnetIn(t, s, other, "10.0.1.0/24"))

	const fromWeb = "+tcp:80-80<0.0.0.0/0 +icmp:8/-1<10.0.0.0/16"
	for id, want := range map[string][2]string{
		w1: {fromWeb, "+<0.0.0.0/0"},
		w2: {fromWeb + " +tcp:5432-5432<10.0.1.10 +tcp:5432-5432<10.0.1.11", "+<0.0.0.0/0"},
		d:  {"+tcp:5432-5432<10.0.1.10 +tcp:5432-5432<10.0.1.11", ""},
		n1: {"+<10.0.1.30 +<10.0.1.31", "+<0.0.0.0/0"}, // the default group's
	} {
		net := s.networkOf(id)
		if in, out := said(net.In), said(net.Out); in != want[0] || out != want[1] || !net.Filter || net.EdgeIn != nil || net.EdgeOut != nil {
			t.Errorf("%s: in %q out %q, want %q", id, in, out, want)
		}
	}
	net := s.networkOf(d)
	if net.IP != "10.0.1.20" || len(net.Peers) != 4 || net.Peers["10.0.1.10"] != w1 || !slices.Equal(net.Within, []string{"10.0.0.0/16"}) {
		t.Error(net)
	}
	// The group of an instance that goes has one address less, and one that
	// changes its groups has their rules.
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+w1)
	s.waitForStarts()
	mustEC2(t, s, "Action=ModifyInstanceAttribute&InstanceId="+n1+"&GroupId.1="+db)
	if got := said(s.networkOf(n1).In); got != "+tcp:5432-5432<10.0.1.11" {
		t.Error(got)
	}
	if s.net.Stale() != 0 {
		t.Error("the containers do not have it")
	}
	refusedEC2(t, s, "Action=RunInstances&ImageId=ami-1&MinCount=1&MaxCount=1&SubnetId="+sn+"&SecurityGroupId.1=sg-none", "InvalidGroup.NotFound")
}

func TestANetworkACLIsAskedAtTheSubnetsEdge(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	sn := subnetIn(t, s, vpcID, "10.0.1.0/24")
	id := launched(t, s, "SubnetId="+sn)
	acl := field(t, mustEC2(t, s, "Action=CreateNetworkAcl&VpcId="+vpcID), "networkAclId")
	entry := func(number, more string) {
		mustEC2(t, s, "Action=CreateNetworkAclEntry&NetworkAclId="+acl+"&CidrBlock=0.0.0.0/0&RuleNumber="+number+"&"+more)
	}
	entry("200", "Protocol=6&RuleAction=allow&PortRange.From=1&PortRange.To=65535")
	entry("100", "Protocol=6&RuleAction=deny&PortRange.From=22&PortRange.To=22")
	entry("100", "Protocol=-1&RuleAction=allow&Egress=true")
	assoc := s.nacls()
	for _, a := range assoc {
		for _, x := range a.AssociationSet {
			if x.SubnetID == sn {
				mustEC2(t, s, "Action=ReplaceNetworkAclAssociation&AssociationId="+x.ID+"&NetworkAclId="+acl)
			}
		}
	}
	net := s.networkOf(id)
	if in := said(net.EdgeIn); in != "+<10.0.1.0/24 -6:22-22<0.0.0.0/0 +6:1-65535<0.0.0.0/0 -<0.0.0.0/0" || net.EdgeOut != nil {
		t.Error(in, said(net.EdgeOut))
	}
	if s.net.Stale() != 0 {
		t.Error("the container does not have it")
	}
}

func TestAPrivateAddressIsFreeAndOfTheSubnet(t *testing.T) {
	for _, c := range []struct{ cidr, first, last string }{
		{"10.0.1.0/24", "10.0.1.4", "10.0.1.254"},
		{"10.0.1.128/28", "10.0.1.132", "10.0.1.142"},
		{"172.16.0.0/20", "172.16.0.4", "172.16.15.254"},
	} {
		taken := map[string]bool{}
		for ip := freePrivateIP(c.cidr, "i-1", taken); ip != ""; ip = freePrivateIP(c.cidr, "i-1", taken) {
			taken[ip] = true
		}
		within, _ := subnetRange(c.cidr)
		if want := 1<<(32-within.Bits()) - 5; len(taken) != want || !taken[c.first] || !taken[c.last] {
			t.Error(c, len(taken), want)
		}
	}
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	sn := subnetIn(t, s, vpcID, "10.0.1.16/28")
	const run = "Action=RunInstances&ImageId=ami-1&MinCount=1&MaxCount="
	for asked, code := range map[string]string{"10.0.2.1": "InvalidParameterValue", "10.0.1.17": "InvalidParameterValue", "10.0.1.31": "InvalidParameterValue", "x": "InvalidParameterValue"} {
		refusedEC2(t, s, run+"1&SubnetId="+sn+"&PrivateIpAddress="+asked, code)
	}
	refusedEC2(t, s, run+"2&SubnetId="+sn+"&PrivateIpAddress=10.0.1.20", "InvalidParameterCombination")
	mustEC2(t, s, run+"1&SubnetId="+sn+"&PrivateIpAddress=10.0.1.20")
	refusedEC2(t, s, run+"1&SubnetId="+sn+"&PrivateIpAddress=10.0.1.20", "InvalidIPAddress.InUse")
	mustEC2(t, s, run+"10&SubnetId="+sn)
	refusedEC2(t, s, run+"1&SubnetId="+sn, "InsufficientFreeAddressesInSubnet")
	s.waitForStarts()
}
