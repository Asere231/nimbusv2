package aws

import (
	"strings"
	"testing"
)

func TestTheWayOutOfANodeIsItsSubnets(t *testing.T) {
	s, f, _ := runningCluster(t)
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	sn := subnetIn(t, s, vpcID, "10.0.1.0/24")
	mustEC2(t, s, "Action=ModifySubnetAttribute&MapPublicIpOnLaunch.Value=true&SubnetId="+sn)
	n := s.newNodeIdentity(sn)
	ng := &eksNodegroup{ClusterName: "c", NodegroupName: "g"}
	container := s.k3s.Get(s.eksClusterARN("c")).Container
	s.saveNode(ng, n, container, stateRunning, true)
	arn := s.eksClusterARN("c")
	if !s.nodeIsPrivate(arn, container) {
		t.Error("its subnet has no route out")
	}
	if s.nodeIsPrivate(arn, "another") || s.nodeIsPrivate("gone", container) {
		t.Error("what is not known is left alone")
	}
	if s.k3s.StaleWays() != 1 {
		t.Error("its container has a way out")
	}
	// A change of the network reaches the node.
	table := field(t, mustEC2(t, s, "Action=CreateRouteTable&VpcId="+vpcID), "routeTableId")
	mustEC2(t, s, "Action=AssociateRouteTable&RouteTableId="+table+"&SubnetId="+sn)
	mustEC2(t, s, "Action=CreateRoute&DestinationCidrBlock=0.0.0.0/0&RouteTableId="+table+"&GatewayId="+attachedGateway(t, s, vpcID))
	if s.nodeIsPrivate(arn, container) || s.k3s.StaleWays() != 0 {
		t.Error("it has a public address and a route to the gateway")
	}
	mustEC2(t, s, "Action=DeleteRoute&DestinationCidrBlock=0.0.0.0/0&RouteTableId="+table)
	closed := 0
	for _, c := range f.AllCalls() {
		if strings.HasPrefix(c, "exec "+container) && strings.Contains(c, "-j DROP") {
			closed++
		}
	}
	if closed == 0 || s.k3s.StaleWays() != 0 {
		t.Error("the route is gone:", closed, s.k3s.StaleWays())
	}
}
