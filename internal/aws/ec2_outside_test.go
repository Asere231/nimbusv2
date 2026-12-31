package aws

import (
	"cmp"
	"context"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// launched starts an instance and waits until it runs.
func launched(t *testing.T, s *Server, params string) string {
	t.Helper()
	id := field(t, mustEC2(t, s, "Action=RunInstances&ImageId=ami-1&MinCount=1&MaxCount=1&"+params), "instanceId")
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if i := s.liveInstance(id); i != nil && i.State.Name == stateRunning {
			return id
		}
	}
	t.Fatal(id, "does not run")
	return ""
}

func waysOut(f *docker.Fake) string {
	var out []string
	is := map[string]string{} // a container's way out, which begins open
	for _, o := range f.Ended {
		if o.Network == "" || o.Image != cloudnet.RouteImage {
			continue // a look at what stays reachable, or a filter
		}
		way := "open"
		if strings.Contains(o.Args[1], "replace unreachable default") {
			way = "close"
		}
		if was := cmp.Or(is[o.Network], "open"); was != way {
			out = append(out, way)
		}
		is[o.Network] = way
	}
	return strings.Join(out, " ")
}

func TestOnlyARouteAndAnAddressReachTheInternet(t *testing.T) {
	s := newTestServer(t)
	f := docker.NewFakeFor(t)
	s.UseDocker(f)
	want := func(ways string) {
		t.Helper()
		if got := waysOut(f); got != ways {
			t.Fatalf("%q, want %q", got, ways)
		}
	}
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	public, private := subnetIn(t, s, vpcID, "10.0.1.0/24"), subnetIn(t, s, vpcID, "10.0.2.0/24")
	gateway := attachedGateway(t, s, vpcID)
	table := func(subnet, target string) string {
		id := field(t, mustEC2(t, s, "Action=CreateRouteTable&VpcId="+vpcID), "routeTableId")
		mustEC2(t, s, "Action=AssociateRouteTable&RouteTableId="+id+"&SubnetId="+subnet)
		mustEC2(t, s, "Action=CreateRoute&RouteTableId="+id+"&DestinationCidrBlock=0.0.0.0/0&"+target)
		return id
	}
	group := field(t, mustEC2(t, s, "Action=CreateSecurityGroup&GroupName=g&GroupDescription=g&VpcId="+vpcID), "groupId")
	inPrivate := launched(t, s, "SubnetId="+private)
	want("close")
	inPublic := launched(t, s, "NetworkInterface.1.DeviceIndex=0&NetworkInterface.1.SubnetId="+public+
		"&NetworkInterface.1.AssociatePublicIpAddress=true&NetworkInterface.1.SecurityGroupId.1="+group)
	want("close close") // there is no route yet
	if i := s.liveInstance(inPublic); i.SubnetID != public || i.VpcID != vpcID || len(i.Groups) != 1 {
		t.Error("the interface's subnet and groups are not the instance's:", i.SubnetID, i.VpcID, i.Groups)
	}
	noAddress := launched(t, s, "SubnetId="+public)
	want("close close close")
	routes := table(public, "GatewayId="+gateway)
	want("close close close open")
	if s.networkOf(noAddress).Open || !s.networkOf(inPublic).Open {
		t.Error("an internet gateway is for a public address")
	}

	// An Elastic IP address does as well as one from the launch.
	e := allocate(t, s)
	mustEC2(t, s, "Action=AssociateAddress&AllocationId="+e+"&InstanceId="+noAddress)
	want("close close close open open")
	mustEC2(t, s, "Action=DisassociateAddress&AssociationId="+address(t, s, e).AssociationID)
	want("close close close open open close")

	// A NAT gateway serves a private subnet if its own has the way out, and
	// if it is public.
	alone := field(t, mustEC2(t, s, "Action=CreateNatGateway&ConnectivityType=private&SubnetId="+public), "natGatewayId")
	nat := field(t, mustEC2(t, s, "Action=CreateNatGateway&AllocationId="+e+"&SubnetId="+public), "natGatewayId")
	private1 := table(private, "NatGatewayId="+alone)
	if s.networkOf(inPrivate).Open {
		t.Error("through a private NAT gateway")
	}
	mustEC2(t, s, "Action=ReplaceRoute&RouteTableId="+private1+"&DestinationCidrBlock=0.0.0.0/0&NatGatewayId="+nat)
	want("close close close open open close open")
	mustEC2(t, s, "Action=DeleteRoute&RouteTableId="+routes+"&DestinationCidrBlock=0.0.0.0/0")
	if got := strings.Fields(waysOut(f)); len(got) != 9 || got[7]+got[8] != "closeclose" {
		t.Error("the NAT gateway's own subnet has no way out, nor the public one:", got)
	}

	// With no subnet it is where AWS's default network would be.
	if id := launched(t, s, ""); !s.networkOf(id).Open || s.publicIPOf(s.liveInstance(id)) == "" {
		t.Error("an instance in no subnet")
	}
	// A gateway taken off its network leaves the route a black hole.
	mustEC2(t, s, "Action=CreateRoute&RouteTableId="+routes+"&DestinationCidrBlock=0.0.0.0/0&GatewayId="+gateway)
	if !s.networkOf(inPublic).Open {
		t.Error("the route is back")
	}
	g, _ := load(s, gateway, &internetGateway{})
	g.AttachmentSet = nil
	_ = s.save(g, typeIGW, "", "")
	if s.networkOf(inPublic).Open {
		t.Error("through a gateway that is attached to nothing")
	}
	// The main route table is each network's own.
	other := makeVPC(t, s, "10.9.0.0/16", "other")
	bare := subnetIn(t, s, other, "10.9.1.0/24")
	_ = s.save(&routeTable{RouteTableID: "rtb-main", VpcID: vpcID, AssociationSet: []routeAssociation{{Main: true}}}, typeRouteTbl, "", vpcID)
	if got := s.routeTableOf(bare, other); got == nil || got.RouteTableID != mainTableID(other) {
		t.Error("another network's main route table")
	}

	if s.networkOf("i-gone").Open {
		t.Error("an instance that is not there")
	}

	before, n := len(f.Ended), 0
	for _, i := range s.vms.All() {
		s.net.Adopt(context.Background(), i.Container, i.ResourceID)
		n++
	}
	s.settleRoutes()
	if got := len(f.Ended) - before; n == 0 || got < n || s.net.Stale() != 0 {
		t.Error("a restart asks for every instance's again, not for", got, "of", n)
	}
}

func TestAnAddressFromTheLaunch(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	vpcID := makeVPC(t, s, "10.0.0.0/16", "main")
	sn := subnetIn(t, s, vpcID, "10.0.1.0/24")
	mustEC2(t, s, "Action=ModifySubnetAttribute&SubnetId="+sn+"&MapPublicIpOnLaunch.Value=true")
	id := launched(t, s, "SubnetId="+sn)
	shown := func(id string) string {
		return field(t, mustEC2(t, s, "Action=DescribeInstances&InstanceId.1="+id), "ipAddress")
	}
	ip := shown(id)
	if !strings.HasPrefix(ip, "198.18.") && !strings.HasPrefix(ip, "198.19.") {
		t.Fatal(ip)
	}
	if got, _ := s.metadataValue(s.liveInstance(id), "meta-data/public-ipv4"); got != ip {
		t.Error(got)
	}
	if got := shown(launched(t, s, "NetworkInterface.1.SubnetId="+sn+"&NetworkInterface.1.AssociatePublicIpAddress=false")); got != "" {
		t.Error("it asked for none:", got)
	}
	s.setInstanceState(id, stateStopped)
	if got := shown(id); got != "" {
		t.Error("an instance that is off has given its address back:", got)
	}
	if _, ok := s.metadataValue(s.liveInstance(id), "meta-data/public-ipv4"); ok {
		t.Error("the metadata names an address it has not")
	}
}

// The provider keeps a hash of what it reads here, and one of nothing at all is
// still a hash: every plan wanted to change the user data of an instance that
// has none (aws provider 5.x, measured 2026-12-27).
func TestAnInstanceWithoutUserDataSaysSo(t *testing.T) {
	s := newTestServer(t)
	s.UseDocker(docker.NewFakeFor(t))
	ask := func(id string) string {
		return string(mustEC2(t, s, "Action=DescribeInstanceAttribute&Attribute=userData&InstanceId="+id))
	}
	if out := ask(launched(t, s, "")); strings.Contains(out, "<value>") {
		t.Error(out)
	}
	if out := ask(launched(t, s, "UserData=aGk=")); !strings.Contains(out, "<value>aGk=</value>") {
		t.Error(out)
	}
	// Terraform's cloudinit_config sends gzip, whose bytes are no text.
	raw := []byte("\x1f\x8b\x08\x00\xff\xfe<&\x00")
	sent := base64.StdEncoding.EncodeToString(raw)
	id := launched(t, s, "UserData="+url.QueryEscape(sent))
	if out := ask(id); !strings.Contains(out, "<value>"+sent+"</value>") {
		t.Error(out)
	}
	waitForState(t, s, id, "running")
	if m := s.vms.Get(id); m == nil || m.CloudInit != string(raw) {
		t.Errorf("the engine has %+v", m)
	}
}

// Rows of AWS's own tables (ec2/latest/instancetypes and the DescribeInstanceTypes
// of an account). From large on, half the memory was reported until 2026-12-27.
func TestInstanceTypeSizes(t *testing.T) {
	for name, want := range map[string][2]int{
		"t3.micro": {2, 1024}, "t2.micro": {1, 1024}, "t2.medium": {2, 4096}, "t4g.nano": {2, 512}, "t3.large": {2, 8192},
		"m5.large": {2, 8192}, "m5.4xlarge": {16, 65536}, "c5.xlarge": {4, 8192}, "r6g.2xlarge": {8, 65536}, "m6g.medium": {1, 4096}, "c7g.medium": {1, 2048},
	} {
		family, size, _ := strings.Cut(name, ".")
		cpus, memory, known := sizeOf(family, size)
		if d := instanceTypeDetails(name); !known || cpus != want[0] || memory != want[1] || d.VCPUInfo.DefaultVCpus != want[0] || d.MemoryInfo.SizeInMiB != want[1] {
			t.Errorf("%s: %d, %d, want %v", name, cpus, memory, want)
		}
	}
	s := newTestServer(t)
	f := docker.NewFakeFor(t)
	s.UseDocker(f)
	launched(t, s, "InstanceType=t3.small")
	launched(t, s, "InstanceType=m5.metal")
	launched(t, s, "InstanceType=odd")
	if o := f.Runs; o[0].CPUs != 2 || o[0].Memory != 2<<30 || o[1].CPUs != 0 || o[1].Memory != 0 || o[2].Memory != 0 {
		t.Error(o)
	}
}
