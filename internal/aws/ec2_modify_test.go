package aws

import (
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func TestModifyInstanceAttribute(t *testing.T) {
	s := newTestServer(t)
	f := docker.NewFakeFor(t)
	s.UseDocker(f)
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	sn := subnetIn(t, s, vpcID, "10.0.1.0/24")
	group := field(t, mustEC2(t, s, "Action=CreateSecurityGroup&GroupName=g&GroupDescription=g&VpcId="+vpcID), "groupId")
	id := launched(t, s, "InstanceType=t3.micro&DisableApiTermination=true&SubnetId="+sn)
	modify := "Action=ModifyInstanceAttribute&InstanceId=" + id
	attr := func(name string) string {
		return field(t, mustEC2(t, s, "Action=DescribeInstanceAttribute&InstanceId="+id+"&Attribute="+name), "value")
	}

	// What needs the instance off says so, and changes nothing.
	for _, change := range []string{"&InstanceType.Value=m5.large", "&UserData.Value=aGk=", "&EbsOptimized.Value=true", "&Attribute=instanceType&Value=m5.large"} {
		refusedEC2(t, s, modify+change, "IncorrectInstanceState")
	}
	mustEC2(t, s, modify+"&SourceDestCheck.Value=false")
	mustEC2(t, s, modify+"&InstanceInitiatedShutdownBehavior.Value=terminate")
	s.setRebooting(id, true)
	mustEC2(t, s, modify+"&GroupId.1="+group)
	if res, _ := s.store.Get(id); !strings.Contains(string(res.Body), rebootingField) {
		t.Error("a restart would not finish the reboot that is under way")
	}
	s.setRebooting(id, false)
	if attr("sourceDestCheck") != "false" || attr("instanceInitiatedShutdownBehavior") != "terminate" || s.liveInstance(id).Groups[0].GroupID != group {
		t.Error(s.liveInstance(id))
	}

	// Protected at launch, and from a stop since.
	refusedEC2(t, s, "Action=TerminateInstances&InstanceId.1="+id, "OperationNotPermitted")
	mustEC2(t, s, modify+"&DisableApiStop.Value=true")
	refusedEC2(t, s, "Action=StopInstances&InstanceId.1="+id, "OperationNotPermitted")
	if attr("disableApiStop") != "true" || attr("disableApiTermination") != "true" {
		t.Error("the protections are not read back")
	}
	mustEC2(t, s, modify+"&DisableApiStop.Value=false")
	mustEC2(t, s, modify+"&DisableApiTermination.Value=false")

	s.applyInstanceChange(id, "StopInstances")
	mustEC2(t, s, modify+"&Attribute=instanceType&Value=m5.large")
	mustEC2(t, s, modify+"&UserData.Value=aGk=")
	if attr("instanceType") != "m5.large" || attr("userData") != "aGk=" {
		t.Error(attr("instanceType"), attr("userData"))
	}
	mustEC2(t, s, modify+"&UserData.Value=")
	if attr("userData") != "" {
		t.Error("cleared:", attr("userData"))
	}
	s.applyInstanceChange(id, "StartInstances")
	if calls := strings.Join(f.AllCalls(), "\n"); !strings.Contains(calls, "update --cpus 2 --memory 8589934592 ") {
		t.Error(calls)
	}

	refusedEC2(t, s, modify, "InvalidParameterCombination")
	refusedEC2(t, s, modify+"&SourceDestCheck.Value=true&DisableApiStop.Value=true", "InvalidParameterCombination")
	refusedEC2(t, s, modify+"&InstanceType.Value=", "InvalidParameterValue")
	refusedEC2(t, s, modify+"&UserData.Value=%25%25", "InvalidParameterValue")
	refusedEC2(t, s, modify+"&GroupId.1=sg-none", "InvalidGroup.NotFound")
	refusedEC2(t, s, "Action=ModifyInstanceAttribute&InstanceId=i-none&SourceDestCheck.Value=true", "InvalidInstanceID.NotFound")
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+id)
}

func TestANATInstance(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	public, private := subnetIn(t, s, vpcID, "10.0.1.0/24"), subnetIn(t, s, vpcID, "10.0.2.0/24")
	gateway := attachedGateway(t, s, vpcID)
	route := func(subnet, target string) {
		id := field(t, mustEC2(t, s, "Action=CreateRouteTable&VpcId="+vpcID), "routeTableId")
		mustEC2(t, s, "Action=AssociateRouteTable&RouteTableId="+id+"&SubnetId="+subnet)
		mustEC2(t, s, "Action=CreateRoute&RouteTableId="+id+"&DestinationCidrBlock=0.0.0.0/0&"+target)
	}
	nat := launched(t, s, "NetworkInterface.1.SubnetId="+public+"&NetworkInterface.1.AssociatePublicIpAddress=true")
	inside := launched(t, s, "SubnetId="+private)
	route(public, "GatewayId="+gateway)
	route(private, "InstanceId="+nat)
	if s.networkOf(inside).Open {
		t.Error("through an instance that drops what is not its own")
	}
	mustEC2(t, s, "Action=ModifyInstanceAttribute&InstanceId="+nat+"&SourceDestCheck.Value=false")
	if !s.networkOf(inside).Open {
		t.Error("the NAT instance forwards now")
	}
	s.setInstanceState(nat, stateStopped)
	if s.networkOf(inside).Open {
		t.Error("through an instance that is off")
	}
	// Two that route to each other.
	s.setInstanceState(nat, stateRunning)
	mustEC2(t, s, "Action=ModifyInstanceAttribute&InstanceId="+inside+"&SourceDestCheck.Value=false")
	other := launched(t, s, "SubnetId="+private)
	table := s.routeTableOf(private, vpcID)
	mustEC2(t, s, "Action=ReplaceRoute&RouteTableId="+table.RouteTableID+"&DestinationCidrBlock=0.0.0.0/0&InstanceId="+inside)
	if s.networkOf(other).Open || s.networkOf(inside).Open {
		t.Error("in a circle")
	}
}
