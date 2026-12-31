package aws

import (
	"slices"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func TestAFunctionInAVPCIsOnItsNetwork(t *testing.T) {
	s, f := newLambdaTestServer(t)
	f.Answer = true
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	private, public := subnetIn(t, s, vpcID, "10.0.1.0/24"), subnetIn(t, s, vpcID, "10.0.2.0/24")
	gateway := attachedGateway(t, s, vpcID)
	table := func(subnet, target string) {
		id := field(t, mustEC2(t, s, "Action=CreateRouteTable&VpcId="+vpcID), "routeTableId")
		mustEC2(t, s, "Action=AssociateRouteTable&RouteTableId="+id+"&SubnetId="+subnet)
		mustEC2(t, s, "Action=CreateRoute&DestinationCidrBlock=0.0.0.0/0&RouteTableId="+id+"&"+target)
	}
	table(public, "GatewayId="+gateway)
	group := func(name string) string {
		return field(t, mustEC2(t, s, "Action=CreateSecurityGroup&GroupName="+name+"&GroupDescription=g&VpcId="+vpcID), "groupId")
	}
	callers, db := group("callers"), group("db")
	mustEC2(t, s, "Action=AuthorizeSecurityGroupIngress&GroupId="+db+"&IpPermissions.1.IpProtocol=tcp&IpPermissions.1.FromPort=5432&IpPermissions.1.ToPort=5432&IpPermissions.1.Groups.1.GroupId="+callers)
	mustEC2(t, s, "Action=AuthorizeSecurityGroupIngress&GroupId="+callers+"&IpProtocol=-1&CidrIp=0.0.0.0/0")
	// It has the address the function would take, and then the function another.
	server := launched(t, s, "SubnetId="+private+"&SecurityGroupId.1="+db)

	createWriter(t, s)
	const arn = "arn:aws:lambda:us-east-1:000000000000:function:writer"
	if w := s.networkOf(arn); !w.Open || w.Filter || w.IP != "" || len(f.Ended) == 0 {
		t.Error("in no VPC it is as Docker makes it:", w)
	}
	configure := func(subnets, groups string) {
		t.Helper()
		if rec, _ := lambdaCall(t, s, "PUT", "/2015-03-31/functions/writer/configuration", `{"VpcConfig":{"SubnetIds":[`+subnets+`],"SecurityGroupIds":[`+groups+`]}}`); rec.Code != 200 {
			t.Fatal(rec.Code, rec.Body)
		}
		s.waitForStarts()
	}
	runs := func() int {
		return len(slices.DeleteFunc(slices.Clone(f.Runs), func(o docker.RunOptions) bool { return o.Labels[docker.LabelRole] != "function" }))
	}
	before := runs()
	configure(`"`+private+`"`, `"`+callers+`"`)
	if runs() != before+1 {
		t.Error("it goes on in a container that is on no network")
	}
	w := s.networkOf(arn)
	if w.Open || !strings.HasPrefix(w.IP, "10.0.1.") || said(w.In) != "" || said(w.Out) != "+<0.0.0.0/0" || !slices.Equal(w.Published, []int{8080}) || w.Peers[s.liveInstance(server).PrivateIP] != server {
		t.Errorf("%+v", w)
	}
	d := s.networkOf(server)
	if said(d.In) != "+tcp:5432-5432<"+w.IP || d.Peers[w.IP] != arn || d.IP == w.IP {
		t.Errorf("the database does not know it: %+v", d)
	}
	if s.net.Stale() != 0 {
		t.Error("the containers do not have it")
	}

	// A version is a container of its own, with an address of its own.
	publish(t, s, "writer", `{}`)
	if v := s.networkOf(arn + ":1"); v.IP == "" || v.IP == w.IP {
		t.Error(v.IP)
	}

	// Another subnet is a change to the container that runs. An internet gateway
	// is no way out for what has no public address, and a NAT gateway is one.
	before = runs()
	configure(`"`+public+`"`, `"`+callers+`"`)
	if p := s.networkOf(arn); p.Open || !strings.HasPrefix(p.IP, "10.0.2.") || runs() != before || s.net.Stale() != 0 {
		t.Error(p, runs()-before, s.net.Stale())
	}
	address := field(t, mustEC2(t, s, "Action=AllocateAddress&Domain=vpc"), "allocationId")
	table(private, "NatGatewayId="+field(t, mustEC2(t, s, "Action=CreateNatGateway&SubnetId="+public+"&AllocationId="+address), "natGatewayId"))
	configure(`"`+private+`","`+public+`"`, `"`+callers+`"`)
	if s.networkOf(arn).Open {
		t.Error("one of its subnets has no way out")
	}
	configure(`"`+private+`"`, `"`+callers+`"`)
	if !s.networkOf(arn).Open {
		t.Error("its NAT gateway is a way out")
	}
	refusedEC2(t, s, "Action=DeleteSecurityGroup&GroupId="+callers, "DependencyViolation")

	// An instance that is launched with its address has it.
	taken := s.networkOf(arn).IP
	refusedEC2(t, s, "Action=RunInstances&ImageId=ami-1&MinCount=1&MaxCount=1&SubnetId="+private+"&PrivateIpAddress="+taken, "InvalidIPAddress.InUse")

	// The next process has them all again.
	s.lambdaIPs = map[string]string{}
	s.lambda.Reattach(t.Context(), func(string) bool { return true })
	if s.net.Stale() == 0 {
		t.Error("a restart asks for it again")
	}
	s.settleRoutes()
	configure("", "")
	if w := s.networkOf(arn); w.Filter || !w.Open || s.net.Stale() != 0 {
		t.Error("it left the VPC:", w)
	}
}
