package aws

import (
	"slices"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func TestEachSourceIsARuleOfItsOwn(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	group := func(name string) string {
		return field(t, mustEC2(t, s, "Action=CreateSecurityGroup&GroupName="+name+"&GroupDescription=g&VpcId="+vpcID), "groupId")
	}
	a, b, db := group("a"), group("b"), group("db")
	rules := func() []groupRule {
		g, err := load(s, db, &securityGroup{})
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(s.rulesOf(g), func(r groupRule) bool { return r.IsEgress })
	}
	const pg = "IpPermissions.1.IpProtocol=tcp&IpPermissions.1.FromPort=5432&IpPermissions.1.ToPort=5432&"
	in := "Action=AuthorizeSecurityGroupIngress&GroupId=" + db + "&" + pg
	out := "Action=RevokeSecurityGroupIngress&GroupId=" + db + "&"
	mustEC2(t, s, in+"IpPermissions.1.Groups.1.GroupId="+a)
	// Another group on the same port is another rule, and not a duplicate.
	made := string(mustEC2(t, s, in+"IpPermissions.1.Groups.1.GroupId="+b+"&IpPermissions.1.Groups.1.Description=why&IpPermissions.1.IpRanges.1.CidrIp=10.1.2.3/16"+
		"&TagSpecification.1.ResourceType=security-group-rule&TagSpecification.1.Tag.1.Key=k&TagSpecification.1.Tag.1.Value=v"))
	if !strings.Contains(made, "<cidrIpv4>10.1.0.0/16</cidrIpv4>") || strings.Count(made, "<securityGroupRuleId>sgr-") != 2 || strings.Contains(made, a) {
		t.Error(made)
	}
	refusedEC2(t, s, in+"IpPermissions.1.Groups.1.GroupId="+a, "InvalidPermission.Duplicate")
	refusedEC2(t, s, in+"IpPermissions.1.Groups.1.GroupId=sg-none", "InvalidGroup.NotFound")
	if got := rules(); len(got) != 3 {
		t.Fatal(got)
	}
	// Described as permissions, they are one with three sources.
	if doc := string(mustEC2(t, s, "Action=DescribeSecurityGroups&GroupId.1="+db)); strings.Count(doc, "<fromPort>5432</fromPort>") != 1 || strings.Contains(doc, "sgr-") {
		t.Error(doc)
	}
	mustEC2(t, s, out+pg+"IpPermissions.1.Groups.1.GroupId="+a)
	refusedEC2(t, s, out+pg+"IpPermissions.1.Groups.1.GroupId="+a, "InvalidPermission.NotFound")
	refusedEC2(t, s, "Action=DeleteSecurityGroup&GroupId="+b, "DependencyViolation")

	// By id: read, tagged, changed in place and revoked.
	cidr := slices.IndexFunc(rules(), func(r groupRule) bool { return r.CidrIpv4 != "" })
	id := rules()[cidr].RuleID
	one := "Action=DescribeSecurityGroupRules&SecurityGroupRuleId.1="
	if doc := string(mustEC2(t, s, one+id)); !strings.Contains(doc, "<value>v</value>") || !strings.Contains(doc, ":security-group-rule/"+id) || !strings.Contains(doc, "<isEgress>false</isEgress>") {
		t.Error(doc)
	}
	if doc := string(mustEC2(t, s, "Action=DescribeSecurityGroupRules&Filter.1.Name=group-id&Filter.1.Value.1="+db)); strings.Count(doc, "<securityGroupRuleId>") != 3 {
		t.Error("two in and one out:", doc)
	}
	mustEC2(t, s, "Action=CreateTags&ResourceId.1="+id+"&Tag.1.Key=k&Tag.1.Value=w")
	if doc := string(mustEC2(t, s, "Action=DescribeTags&Filter.1.Name=resource-id&Filter.1.Value.1="+id)); !strings.Contains(doc, "<resourceType>security-group-rule</resourceType>") {
		t.Error(doc)
	}
	if tags, stored := s.resourceTags("arn:aws:ec2:us-east-1:000000000000:security-group-rule/" + id); !stored || len(tags) != 1 || tags[0].Value != "w" {
		t.Error("a policy does not see its tags:", tags, stored)
	}
	modify := "Action=ModifySecurityGroupRules&GroupId=" + db + "&SecurityGroupRule.1.SecurityGroupRuleId=" + id + "&SecurityGroupRule.1.SecurityGroupRule."
	mustEC2(t, s, modify+"IpProtocol=udp&SecurityGroupRule.1.SecurityGroupRule.FromPort=53&SecurityGroupRule.1.SecurityGroupRule.ToPort=53&SecurityGroupRule.1.SecurityGroupRule.CidrIpv4=10.2.0.0/16")
	if doc := string(mustEC2(t, s, one+id)); !strings.Contains(doc, "10.2.0.0/16") || !strings.Contains(doc, "<ipProtocol>udp</ipProtocol>") || !strings.Contains(doc, "<value>w</value>") {
		t.Error(doc)
	}
	refusedEC2(t, s, modify+"IpProtocol=udp", "InvalidParameterCombination")
	refusedEC2(t, s, strings.Replace(modify, id, "sgr-none", 1)+"IpProtocol=udp", "InvalidSecurityGroupRuleId.NotFound")
	refusedEC2(t, s, "Action=RevokeSecurityGroupEgress&GroupId="+db+"&SecurityGroupRuleId.1="+id, "InvalidSecurityGroupRuleId.NotFound")
	mustEC2(t, s, out+"SecurityGroupRuleId.1="+id)
	refusedEC2(t, s, one+id, "InvalidSecurityGroupRuleId.NotFound")
	refusedEC2(t, s, "Action=CreateTags&ResourceId.1="+id+"&Tag.1.Key=k&Tag.1.Value=w", "InvalidID")

	// The short form, which was answered and did nothing, and what is no rule.
	short := "Action=AuthorizeSecurityGroupIngress&GroupId=" + db + "&IpProtocol=6&FromPort=443&ToPort=443"
	mustEC2(t, s, short+"&CidrIp=0.0.0.0/0")
	refusedEC2(t, s, short, "MissingParameter")
	refusedEC2(t, s, short+"&CidrIp=x", "InvalidParameterValue")
	refusedEC2(t, s, in+"IpPermissions.1.PrefixListIds.1.PrefixListId=pl-1", "InvalidParameterValue")
	refusedEC2(t, s, strings.Replace(short, "&FromPort=443&ToPort=443", "", 1)+"&CidrIp=0.0.0.0/0", "InvalidParameterValue")
	refusedEC2(t, s, strings.Replace(short, "FromPort=443", "FromPort=444", 1)+"&CidrIp=0.0.0.0/0", "InvalidParameterValue")
	if got := rules(); len(got) != 2 || got[1].IPProtocol != "tcp" {
		t.Error(got)
	}

	// The provider revokes the default egress rule with ports that it has not.
	mustEC2(t, s, "Action=RevokeSecurityGroupEgress&GroupId="+db+"&IpPermissions.1.IpProtocol=-1&IpPermissions.1.FromPort=0&IpPermissions.1.ToPort=0&IpPermissions.1.IpRanges.1.CidrIp=0.0.0.0/0")

	// A group from before rules had ids has the same one at each look.
	_ = updateTyped(s, a, func(g *securityGroup) { g.IPPermissionsEgress[0].IPRanges[0].RuleID = "" })
	g, _ := load(s, a, &securityGroup{})
	if x, y := s.rulesOf(g)[0].RuleID, s.rulesOf(g)[0].RuleID; x != y || !strings.HasPrefix(x, "sgr-") {
		t.Error(x, y)
	}
	id = launched(t, s, "SubnetId="+subnetIn(t, s, vpcID, "10.0.1.0/24")+"&SecurityGroupId.1="+a)
	refusedEC2(t, s, "Action=DeleteSecurityGroup&GroupId="+a, "DependencyViolation")
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+id)
	s.waitForStarts()
	mustEC2(t, s, "Action=DeleteSecurityGroup&GroupId="+a)
}
