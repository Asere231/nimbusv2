package aws

import (
	"regexp"
	"strings"
	"testing"
)

// Every VPC has a main route table, which subnets with none of their own use.
func TestAVPCHasItsMainRouteTable(t *testing.T) {
	s, _ := instanceServer(t)
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	net := makeSubnet(t, s, vpcID, "10.0.1.0/24")
	one := func(body, element string) string {
		t.Helper()
		m := regexp.MustCompile("<" + element + ">([^<]*)<").FindStringSubmatch(string(mustEC2(t, s, body)))
		if m == nil {
			t.Fatalf("no %s in the answer to %s", element, body)
		}
		return m[1]
	}
	const find = "Action=DescribeRouteTables&Filter.1.Name=association.main&Filter.1.Value.1=true&Filter.2.Name=vpc-id&Filter.2.Value.1="
	main := one(find+vpcID, "routeTableId")
	if again := one(find+vpcID, "routeTableId"); again != main || s.store.Exists(main) {
		t.Error("it is another one at each read, or in the picture before anybody uses it")
	}
	if one("Action=DescribeRouteTables&RouteTableId.1="+main, "destinationCidrBlock") != "10.0.0.0/16" {
		t.Error("its local route")
	}
	if code, out := ec2(t, s, "Action=DeleteRouteTable&RouteTableId="+main); code != 400 || !strings.Contains(string(out), "DependencyViolation") {
		t.Error("deleting it:", code)
	}
	if code, _ := ec2(t, s, "Action=DisassociateRouteTable&AssociationId="+one(find+vpcID, "routeTableAssociationId")); code != 400 {
		t.Error("a VPC without a main route table")
	}

	// It decides for the subnet, once it has a route out.
	gw := one("Action=CreateInternetGateway", "internetGatewayId")
	mustEC2(t, s, "Action=AttachInternetGateway&VpcId="+vpcID+"&InternetGatewayId="+gw)
	mustEC2(t, s, "Action=CreateTags&ResourceId.1="+main+"&Tag.1.Key=Name&Tag.1.Value=mine")
	mustEC2(t, s, "Action=CreateRoute&RouteTableId="+main+"&DestinationCidrBlock=0.0.0.0/0&GatewayId="+gw)
	if rt := s.routeTableOf(net, vpcID); rt == nil || rt.RouteTableID != main || len(rt.RouteSet) != 2 || nameOf(rt) != "mine" {
		t.Errorf("%+v", rt)
	}

	// Another becomes the main one, and the first is an ordinary table then.
	other := one("Action=CreateRouteTable&VpcId="+vpcID, "routeTableId")
	was := one(find+vpcID, "routeTableAssociationId")
	now := one("Action=ReplaceRouteTableAssociation&AssociationId="+was+"&RouteTableId="+other, "newAssociationId")
	if got := one(find+vpcID, "routeTableId"); got != other || now == was || s.routeTableOf(net, vpcID).RouteTableID != other {
		t.Error("the main one is", got)
	}
	mustEC2(t, s, "Action=DeleteRouteTable&RouteTableId="+main)

	// And a subnet moves from one table to another.
	third := one("Action=CreateRouteTable&VpcId="+vpcID, "routeTableId")
	a := one("Action=AssociateRouteTable&SubnetId="+net+"&RouteTableId="+third, "associationId")
	fourth := one("Action=CreateRouteTable&VpcId="+vpcID, "routeTableId")
	mustEC2(t, s, "Action=ReplaceRouteTableAssociation&AssociationId="+a+"&RouteTableId="+fourth)
	if s.routeTableOf(net, vpcID).RouteTableID != fourth {
		t.Error("the subnet has", s.routeTableOf(net, vpcID).RouteTableID)
	}
	elsewhere := one("Action=CreateRouteTable&VpcId="+makeVPC(t, s, "10.5.0.0/16", "x"), "routeTableId")
	for _, q := range []string{"AssociationId=rtbassoc-none&RouteTableId=" + third, "AssociationId=" + now + "&RouteTableId=rtb-none", "AssociationId=" + now + "&RouteTableId=" + elsewhere} {
		if code, _ := ec2(t, s, "Action=ReplaceRouteTableAssociation&"+q); code != 400 {
			t.Error(q, code)
		}
	}
	if code, _ := ec2(t, s, "Action=DeleteRouteTable&RouteTableId="+fourth); code != 400 {
		t.Error("a table that a subnet uses was deleted")
	}
}
