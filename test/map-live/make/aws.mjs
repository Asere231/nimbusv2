// One of every AWS type.

import { all, query, rest, tagOf, target, until, zip } from "./lib.mjs";

const trust = (s) => JSON.stringify({ Version: "2012-10-17", Statement: [{ Effect: "Allow", Principal: { Service: s }, Action: "sts:AssumeRole" }] });
const A = "arn:aws:iam::000000000000", tag = (type, name) => ({ "TagSpecification.1.ResourceType": type, "TagSpecification.1.Tag.1.Key": "Name", "TagSpecification.1.Tag.1.Value": name });
const iam = async () => {
  await all(query("iam", "CreateRole", { RoleName: "app", AssumeRolePolicyDocument: trust("lambda.amazonaws.com") }), query("iam", "CreateRole", { RoleName: "eks", AssumeRolePolicyDocument: trust("eks.amazonaws.com") }), query("iam", "CreateUser", { UserName: "dev" }), query("iam", "CreateGroup", { GroupName: "team" }), query("iam", "CreatePolicy", { PolicyName: "read", PolicyDocument: JSON.stringify({ Version: "2012-10-17", Statement: [{ Effect: "Allow", Action: "s3:GetObject", Resource: "arn:aws:s3:::map-docs/*" }] }) }), query("iam", "CreateInstanceProfile", { InstanceProfileName: "app" }), query("iam", "CreateVirtualMFADevice", { VirtualMFADeviceName: "phone" }), query("iam", "CreateOpenIDConnectProvider", { Url: "https://oidc.example.com", "ClientIDList.member.1": "sts.amazonaws.com", "ThumbprintList.member.1": "a".repeat(40) }));
  await all(query("iam", "AttachRolePolicy", { RoleName: "app", PolicyArn: `${A}:policy/read` }), query("iam", "AddUserToGroup", { GroupName: "team", UserName: "dev" }), query("iam", "AddRoleToInstanceProfile", { InstanceProfileName: "app", RoleName: "app" }));
};
let subnets = [];
const ec2 = async () => {
  const e = (a, p) => query("ec2", a, p), vpc = tagOf(await e("CreateVpc", { CidrBlock: "10.70.0.0/16", ...tag("vpc", "shop") }), "vpcId"), db = tagOf(await e("CreateVpc", { CidrBlock: "10.71.0.0/16", ...tag("vpc", "db") }), "vpcId");
  const [a, b, igw, rt, sg, eip] = await all(e("CreateSubnet", { VpcId: vpc, CidrBlock: "10.70.1.0/24", AvailabilityZone: "us-east-1a", ...tag("subnet", "public") }).then((t) => tagOf(t, "subnetId")), e("CreateSubnet", { VpcId: vpc, CidrBlock: "10.70.2.0/24", AvailabilityZone: "us-east-1b", ...tag("subnet", "private") }).then((t) => tagOf(t, "subnetId")), e("CreateInternetGateway", tag("internet-gateway", "door")).then((t) => tagOf(t, "internetGatewayId")), e("CreateRouteTable", { VpcId: vpc, ...tag("route-table", "public-rt") }).then((t) => tagOf(t, "routeTableId")), e("CreateSecurityGroup", { GroupName: "web", GroupDescription: "web", VpcId: vpc }).then((t) => tagOf(t, "groupId")), e("AllocateAddress", { Domain: "vpc", ...tag("elastic-ip", "nat-ip") }).then((t) => tagOf(t, "allocationId")));
  subnets = [a, b]; await e("AttachInternetGateway", { InternetGatewayId: igw, VpcId: vpc });
  await all(e("CreateRoute", { RouteTableId: rt, DestinationCidrBlock: "0.0.0.0/0", GatewayId: igw }), e("AssociateRouteTable", { RouteTableId: rt, SubnetId: a }), e("CreateNetworkAcl", { VpcId: vpc, ...tag("network-acl", "priv-acl") }), e("CreateNatGateway", { SubnetId: a, AllocationId: eip, ...tag("natgateway", "nat") }), e("AuthorizeSecurityGroupIngress", { GroupId: sg, "IpPermissions.1.IpProtocol": "tcp", "IpPermissions.1.FromPort": 80, "IpPermissions.1.ToPort": 80, "IpPermissions.1.IpRanges.1.CidrIp": "0.0.0.0/0" }),
    e("ImportKeyPair", { KeyName: "lab", PublicKeyMaterial: Buffer.from("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPQ7Wn0wC3n8m0pJ0m0x3Q0m5dJxk0p5mWk3v1QmZr9a lab").toString("base64") }),
    e("CreateVpcPeeringConnection", { VpcId: vpc, PeerVpcId: db, ...tag("vpc-peering-connection", "shop-db") }).then((t) => e("AcceptVpcPeeringConnection", { VpcPeeringConnectionId: tagOf(t, "vpcPeeringConnectionId") })),
    all(e("CreateVpnGateway", { Type: "ipsec.1", ...tag("vpn-gateway", "vgw") }).then((t) => tagOf(t, "vpnGatewayId")), e("CreateCustomerGateway", { Type: "ipsec.1", BgpAsn: 65000, IpAddress: "203.0.113.20", ...tag("customer-gateway", "office") }).then((t) => tagOf(t, "customerGatewayId"))).then(async ([v, c]) => { await e("AttachVpnGateway", { VpnGatewayId: v, VpcId: vpc }); await e("CreateVpnConnection", { Type: "ipsec.1", VpnGatewayId: v, CustomerGatewayId: c, "Options.StaticRoutesOnly": "true", ...tag("vpn-connection", "office") }); }));
  const [vol, i] = await all(e("CreateVolume", { AvailabilityZone: "us-east-1a", Size: 1, VolumeType: "gp3", ...tag("volume", "data") }).then((t) => tagOf(t, "volumeId")), e("RunInstances", { ImageId: "ami-12345678", InstanceType: "t3.micro", MinCount: 1, MaxCount: 1, SubnetId: a, "SecurityGroupId.1": sg, KeyName: "lab", "IamInstanceProfile.Name": "app", ...tag("instance", "web-map") }).then((t) => tagOf(t, "instanceId")));
  await until("the instance", () => e("DescribeInstances", { "InstanceId.1": i }), (r) => /<name>running/.test(r), 120);
  await e("AttachVolume", { VolumeId: vol, InstanceId: i, Device: "/dev/sdf" });
};
const lambda = async () => {
  const code = zip({ "app.py": "def handler(event, context):\n    print('ran')\n    return {'ok': True}\n" }).toString("base64"), layer = zip({ "python/common.py": "x = 1\n" }).toString("base64"), F = "/2015-03-31/functions";
  await all(target("dynamodb", "DynamoDB_20120810.CreateTable", { TableName: "orders-map", BillingMode: "PAY_PER_REQUEST", StreamSpecification: { StreamEnabled: true, StreamViewType: "NEW_IMAGE" }, AttributeDefinitions: [{ AttributeName: "id", AttributeType: "S" }], KeySchema: [{ AttributeName: "id", KeyType: "HASH" }] }), target("sqs", "AmazonSQS.CreateQueue", { QueueName: "orders-dead" }), rest("s3", "PUT", "/map-docs"), rest("lambda", "POST", "/2018-10-31/layers/common/versions", { Content: { ZipFile: layer }, CompatibleRuntimes: ["python3.12"] }));
  await target("sqs", "AmazonSQS.CreateQueue", { QueueName: "orders-map", Attributes: { RedrivePolicy: JSON.stringify({ deadLetterTargetArn: "arn:aws:sqs:us-east-1:000000000000:orders-dead", maxReceiveCount: "3" }) } });
  await rest("lambda", "POST", F, { FunctionName: "hello-map", Runtime: "python3.12", Handler: "app.handler", Role: `${A}:role/app`, Code: { ZipFile: code }, Layers: ["arn:aws:lambda:us-east-1:000000000000:layer:common:1"], Environment: { Variables: { TABLE: "arn:aws:dynamodb:us-east-1:000000000000:table/orders-map" } } });
  await until("the function", () => rest("lambda", "GET", `${F}/hello-map/configuration`), (c) => (c.State === "Failed" ? new Error(c.StateReason) : c.State === "Active"));
  await rest("lambda", "POST", `${F}/hello-map/versions`, {}); await rest("lambda", "POST", `${F}/hello-map/aliases`, { Name: "live", FunctionVersion: "1" });
  // Nimbus reads the stream of a table, and no queue.
  const table = await target("dynamodb", "DynamoDB_20120810.DescribeTable", { TableName: "orders-map" });
  await rest("lambda", "POST", "/2015-03-31/event-source-mappings/", { FunctionName: "hello-map", EventSourceArn: table?.Table?.LatestStreamArn, BatchSize: 1, StartingPosition: "LATEST" });
  await rest("lambda", "POST", `${F}/hello-map/invocations`, {});
};
const org = async () => {
  const o = (a, b = {}) => target("organizations", "AWSOrganizationsV20161128." + a, b); await o("CreateOrganization", { FeatureSet: "ALL" }); const root = (await o("ListRoots"))?.Roots?.[0]?.Id;
  await o("EnablePolicyType", { RootId: root, PolicyType: "SERVICE_CONTROL_POLICY" }); const ou = await o("CreateOrganizationalUnit", { ParentId: root, Name: "workloads" });
  await o("CreateAccount", { AccountName: "team-a", Email: "a@lab.example" }); const p = await o("CreatePolicy", { Name: "no-leaving", Description: "x", Type: "SERVICE_CONTROL_POLICY", Content: JSON.stringify({ Version: "2012-10-17", Statement: [{ Effect: "Deny", Action: "organizations:LeaveOrganization", Resource: "*" }] }) });
  await o("AttachPolicy", { PolicyId: p?.Policy?.PolicySummary?.Id, TargetId: ou?.OrganizationalUnit?.Id });
};
const eks = async () => {
  const r = (m, p, b) => rest("eks", m, p, b); await r("POST", "/clusters", { name: "shop-map", roleArn: `${A}:role/eks`, resourcesVpcConfig: { subnetIds: subnets }, accessConfig: { authenticationMode: "API" } });
  await until("the EKS cluster", () => r("GET", "/clusters/shop-map"), (c) => (c.cluster.status === "FAILED" ? new Error("FAILED") : c.cluster.status === "ACTIVE"), 420);
  await all(r("POST", "/clusters/shop-map/addons", { addonName: "vpc-cni" }), r("POST", "/clusters/shop-map/access-entries", { principalArn: `${A}:user/dev` }), r("POST", "/clusters/shop-map/fargate-profiles", { fargateProfileName: "fp1", podExecutionRoleArn: `${A}:role/eks`, subnets: [subnets[1]], selectors: [{ namespace: "serverless" }] }), r("POST", "/clusters/shop-map/node-groups", { nodegroupName: "ng1", nodeRole: `${A}:role/app`, subnets, scalingConfig: { minSize: 1, maxSize: 1, desiredSize: 1 } }));
  await until("the node group", () => r("GET", "/clusters/shop-map/node-groups/ng1"), (n) => (/FAILED/.test(n.nodegroup.status) ? new Error(n.nodegroup.status) : n.nodegroup.status === "ACTIVE"));
};

export async function aws() { await iam(); await all(ec2(), lambda(), org()); await eks(); }
