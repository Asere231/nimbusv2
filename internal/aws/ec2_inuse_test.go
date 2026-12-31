package aws

import (
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// Both went, with the records of what ran in them, whose containers then stayed.
func TestASubnetOrVPCInUseIsNotDeleted(t *testing.T) {
	s, f := newLambdaTestServer(t)
	f.Answer = true
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	sn := subnetIn(t, s, vpcID, "10.0.1.0/24")
	inUse := func(why string, used bool) {
		t.Helper()
		if !used {
			mustEC2(t, s, "Action=DescribeSubnets&SubnetId.1="+sn)
			return
		}
		refusedEC2(t, s, "Action=DeleteSubnet&SubnetId="+sn, "DependencyViolation")
		refusedEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID, "DependencyViolation")
		if t.Failed() {
			t.Fatal(why)
		}
	}
	id := launched(t, s, "SubnetId="+sn)
	inUse("an instance", true)
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+id)
	s.waitForStarts()

	nat := field(t, mustEC2(t, s, "Action=CreateNatGateway&ConnectivityType=private&SubnetId="+sn), "natGatewayId")
	inUse("a NAT gateway", true)
	mustEC2(t, s, "Action=DeleteNatGateway&NatGatewayId="+nat)

	group := field(t, mustEC2(t, s, "Action=CreateSecurityGroup&GroupName=g&GroupDescription=g&VpcId="+vpcID), "groupId")
	createWriter(t, s)
	configure := func(body string) {
		if rec, _ := lambdaCall(t, s, "PUT", "/2015-03-31/functions/writer/configuration", `{"VpcConfig":`+body+`}`); rec.Code != 200 {
			t.Fatal(rec.Body)
		}
		s.waitForStarts()
	}
	configure(`{"SubnetIds":["` + sn + `"],"SecurityGroupIds":["` + group + `"]}`)
	inUse("a function", true)
	configure(`{"SubnetIds":[],"SecurityGroupIds":[]}`)

	mustEC2(t, s, "Action=DeleteSubnet&SubnetId="+sn)
	refusedEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID, "DependencyViolation")
	mustEC2(t, s, "Action=DeleteSecurityGroup&GroupId="+group)
	igw := attachedGateway(t, s, vpcID)
	refusedEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID, "DependencyViolation")
	mustEC2(t, s, "Action=DetachInternetGateway&InternetGatewayId="+igw+"&VpcId="+vpcID)
	table := field(t, mustEC2(t, s, "Action=CreateRouteTable&VpcId="+vpcID), "routeTableId")
	refusedEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID, "DependencyViolation")
	mustEC2(t, s, "Action=DeleteRouteTable&RouteTableId="+table)
	mustEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID)
	refusedEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID, "InvalidVpcID.NotFound")
	if left, _ := f.List(t.Context(), docker.LabelRole+"=instance"); len(left) != 0 {
		t.Error(left)
	}
}
