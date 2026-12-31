package aws

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func TestAVPCsDefaultGroup(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	vpcID := field(t, mustEC2(t, s, "Action=CreateVpc&CidrBlock=10.0.0.0/16"), "vpcId")
	sub := field(t, mustEC2(t, s, "Action=CreateSubnet&CidrBlock=10.0.1.0/24&VpcId="+vpcID), "subnetId")
	find := "Action=DescribeSecurityGroups&Filter.1.Name=group-name&Filter.1.Value.1=default&Filter.2.Name=vpc-id&Filter.2.Value.1=" + vpcID
	out := mustEC2(t, s, find)
	id := field(t, out, "groupId")
	if s.store.Exists(id) || !strings.Contains(string(out), "<cidrIp>0.0.0.0/0</cidrIp>") {
		t.Errorf("a group nobody used is stored, or has no way out: %s", out)
	}
	refusedEC2(t, s, "Action=DeleteSecurityGroup&GroupId="+id, "CannotDelete")
	refusedEC2(t, s, "Action=CreateSecurityGroup&GroupDescription=x&GroupName=default&VpcId="+vpcID, "InvalidParameterValue")
	mustEC2(t, s, "Action=CreateSecurityGroup&GroupDescription=x&GroupName=web&VpcId="+vpcID)
	refusedEC2(t, s, "Action=CreateSecurityGroup&GroupDescription=x&GroupName=web&VpcId="+vpcID, "InvalidGroup.Duplicate")

	if tags, there := s.resourceTags("arn:aws:ec2:us-east-1:000000000000:security-group/" + id); !there || len(tags) != 0 || s.store.Exists(id) {
		t.Errorf("a condition on its tags sees %v, %v", tags, there)
	}
	// A group that was called "default" when anybody could be is not it.
	_ = s.save(&securityGroup{GroupID: "sg-old", GroupName: "default", VpcID: vpcID}, typeSG, "default", vpcID)
	refusedEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID, "DependencyViolation")
	mustEC2(t, s, "Action=DeleteSecurityGroup&GroupId=sg-old")

	other := field(t, mustEC2(t, s, "Action=CreateVpc&CidrBlock=10.1.0.0/16"), "vpcId")
	refusedEC2(t, s, "Action=RunInstances&ImageId=ami-1&SubnetId="+sub+"&SecurityGroupId.1="+defaultGroupID(other), "InvalidParameter")
	most := url.QueryEscape(base64.StdEncoding.EncodeToString(make([]byte, 16<<10+1)))
	refusedEC2(t, s, "Action=RunInstances&ImageId=ami-1&SubnetId="+sub+"&UserData="+most, "InvalidParameterValue")

	// Who names no group is in it, and it decides for them.
	one, two := launched(t, s, "SubnetId="+sub), launched(t, s, "SubnetId="+sub)
	if got := field(t, mustEC2(t, s, "Action=DescribeInstances&InstanceId.1="+one), "groupId"); got != id {
		t.Errorf("the instance is in %q", got)
	}
	peer := s.liveInstance(two).PrivateIP
	if w := s.networkOf(one); len(w.In) != 2 || len(w.Out) != 1 || !strings.Contains(peer, w.In[0].Peer) && !strings.Contains(peer, w.In[1].Peer) {
		t.Errorf("%+v", w)
	}
	refusedEC2(t, s, "Action=ModifyInstanceAttribute&InstanceId="+one+"&GroupId.1="+defaultGroupID(other), "InvalidParameter")
	refusedEC2(t, s, "Action=ModifyInstanceAttribute&InstanceId="+one+"&UserData.Value="+most, "InvalidParameterValue")
	// aws_default_security_group empties it first.
	mustEC2(t, s, "Action=RevokeSecurityGroupIngress&IpPermissions.1.IpProtocol=-1&IpPermissions.1.Groups.1.GroupId="+id+"&GroupId="+id)
	mustEC2(t, s, "Action=RevokeSecurityGroupEgress&IpPermissions.1.IpProtocol=-1&IpPermissions.1.IpRanges.1.CidrIp=0.0.0.0/0&GroupId="+id)
	mustEC2(t, s, "Action=CreateTags&ResourceId.1="+id+"&Tag.1.Key=k&Tag.1.Value=v")
	if out := string(mustEC2(t, s, find)); strings.Contains(out, "0.0.0.0/0") || !strings.Contains(out, "<value>v</value>") {
		t.Error(out)
	}
	if w := s.networkOf(one); len(w.In)+len(w.Out) != 0 {
		t.Errorf("emptied: %+v", w)
	}
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+one+"&InstanceId.2="+two)
	waitForState(t, s, one, "terminated")
	waitForState(t, s, two, "terminated")
	mustEC2(t, s, "Action=DeleteSubnet&SubnetId="+sub)
	for _, g := range s.groups() {
		if g.GroupName == "web" {
			mustEC2(t, s, "Action=DeleteSecurityGroup&GroupId="+g.GroupID)
		}
	}
	mustEC2(t, s, "Action=DeleteVpc&VpcId="+vpcID)
	if s.store.Exists(id) {
		t.Error("the group outlived its VPC")
	}
}
