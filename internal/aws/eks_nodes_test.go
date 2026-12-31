package aws

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// nodeCluster is runningCluster with two subnets in two zones.
func nodeCluster(t *testing.T) (*Server, *docker.Fake, func() map[string]*instance) {
	t.Helper()
	s, f, _ := runningCluster(t)
	for _, sn := range []*subnet{
		{SubnetID: "subnet-a", VpcID: "vpc-1", CidrBlock: "10.1.1.0/24", AvailabilityZone: "us-east-1a"},
		{SubnetID: "subnet-b", VpcID: "vpc-1", CidrBlock: "10.1.2.0/24", AvailabilityZone: "us-east-1b"},
	} {
		if err := s.save(sn, typeSubnet, sn.SubnetID, ""); err != nil {
			t.Fatal(err)
		}
	}
	return s, f, func() map[string]*instance { return s.liveNodes("c") }
}

func makeGroup(t *testing.T, s *Server, name string, nodes int) {
	t.Helper()
	eksOK(t, s, "POST", "/clusters/c/node-groups", fmt.Sprintf(`{"nodegroupName":%q,"nodeRole":"r","subnets":["subnet-a","subnet-b"],
		"instanceTypes":["m5.large"],"scalingConfig":{"minSize":0,"maxSize":9,"desiredSize":%d}}`, name, nodes))
	s.waitForStarts()
}

func resize(t *testing.T, s *Server, name string, nodes int) {
	t.Helper()
	eksOK(t, s, "POST", "/clusters/c/node-groups/"+name+"/update-config", fmt.Sprintf(`{"scalingConfig":{"desiredSize":%d}}`, nodes))
	s.waitForStarts()
}

func (i *instance) tagged(key string) string {
	for _, t := range i.TagSet {
		if t.Key == key {
			return t.Value
		}
	}
	return ""
}

func TestEveryNodeIsAnInstance(t *testing.T) {
	s, f, nodes := nodeCluster(t)
	makeGroup(t, s, "ng", 5)
	live := nodes()
	if len(live) != 5 {
		t.Fatalf("%d instances for 5 nodes", len(live))
	}
	zones, names := map[string]int{}, map[string]bool{}
	for container, i := range live {
		c, err := f.Inspect(t.Context(), container)
		if err != nil {
			t.Fatal(err)
		}
		if i.State.Name != stateRunning || i.InstanceType != "m5.large" || i.tagged("eks:nodegroup-name") != "ng" ||
			i.tagged("kubernetes.io/cluster/c") != "owned" || i.tagged("eks:cluster-name") != "c" {
			t.Errorf("%s: %+v", container, i)
		}
		if i.Node.Server {
			continue // this cluster was there before nodes were instances
		}
		if names[i.PrivateDNS] {
			t.Errorf("two nodes are called %s", i.PrivateDNS)
		}
		names[i.PrivateDNS] = true
		zones[i.Placement.AvailabilityZone]++
		if c.Hostname != i.PrivateDNS || !strings.HasPrefix(c.Hostname, "ip-10-1-") {
			t.Errorf("node %s and instance %s have different names", c.Hostname, i.PrivateDNS)
		}
		opts, _ := f.LastRunOptionsFor(container)
		args := strings.Join(opts.Args, " ")
		if want := "provider-id=aws:///" + i.Placement.AvailabilityZone + "/" + i.InstanceID; !strings.Contains(args, want) {
			t.Errorf("%s was started with %s, want %s", container, args, want)
		}
		for _, want := range []string{"node.kubernetes.io/instance-type=m5.large", "beta.kubernetes.io/instance-type=m5.large", "io/zone=" + i.Placement.AvailabilityZone, "region=us-east-1"} {
			if !strings.Contains(args, want) {
				t.Errorf("%s joins without its label %s: %s", container, want, args)
			}
		}
	}
	if zones["us-east-1a"] != 2 || zones["us-east-1b"] != 2 {
		t.Errorf("the nodes are not spread over the subnets: %v", zones)
	}

	// EC2 lists them, by the filter that tools use.
	_, out := query(t, s, "ec2", "Action=DescribeInstances&Filter.1.Name=tag:eks:nodegroup-name&Filter.1.Value.1=ng")
	if n := strings.Count(string(out), "<instanceId>"); n != 5 {
		t.Errorf("DescribeInstances lists %d", n)
	}
	if strings.Contains(string(out), "nimbus") {
		t.Errorf("a client sees Nimbus's own fields: %s", out)
	}

	// The Auto Scaling group that the node group names holds the same five.
	ng := eksOK(t, s, "GET", "/clusters/c/node-groups/ng", "")["nodegroup"]
	asgs, _ := at(ng, "resources", "autoScalingGroups").([]any)
	if len(asgs) != 1 {
		t.Fatalf("%v", ng)
	}
	name := fmt.Sprint(at(asgs[0], "name"))
	code, doc := query(t, s, "autoscaling", "Action=DescribeAutoScalingGroups&AutoScalingGroupNames.member.1="+name)
	if code != 200 || strings.Count(string(doc), "<InstanceId>") != 5 || !strings.Contains(string(doc), "<DesiredCapacity>5<") ||
		!strings.Contains(string(doc), "<AutoScalingGroupName>"+name+"<") || !strings.Contains(string(doc), "<member>us-east-1b</member>") {
		t.Errorf("%d %s", code, doc)
	}
	if _, doc := query(t, s, "autoscaling", "Action=DescribeAutoScalingGroups&AutoScalingGroupNames.member.1=other"); strings.Contains(string(doc), name) {
		t.Errorf("a group nobody asked for: %s", doc)
	}

	// Fewer nodes: their instances end, and the others keep their ids.
	before := nodes()
	resize(t, s, "ng", 2)
	after := nodes()
	if len(after) != 2 {
		t.Fatalf("%d instances for 2 nodes", len(after))
	}
	for container, i := range after {
		if before[container].InstanceID != i.InstanceID {
			t.Errorf("%s changed its id", container)
		}
	}
	for container, i := range before {
		if after[container] == nil {
			if got, _ := load(s, i.InstanceID, &instance{}); got.State.Name != stateTerminated {
				t.Errorf("the instance of a node that went is %s", got.State.Name)
			}
		}
	}
}

// What an Auto Scaling group does: an instance ended by hand is replaced by
// another, with an id and a name of its own.
func TestAnEndedNodeIsReplaced(t *testing.T) {
	for _, verb := range []string{"TerminateInstances", "StopInstances"} {
		s, _, nodes := nodeCluster(t)
		makeGroup(t, s, "ng", 2)
		var server, agent *instance
		for _, i := range nodes() {
			if i.Node.Server {
				server = i
			} else {
				agent = i
			}
		}
		// A request naming the server is refused whole, before the other goes.
		code, out := query(t, s, "ec2", "Action="+verb+"&InstanceId.1="+agent.InstanceID+"&InstanceId.2="+server.InstanceID)
		if code != 400 || !strings.Contains(string(out), "OperationNotPermitted") {
			t.Errorf("%s of the server: %d %s", verb, code, out)
		}
		if code, out := query(t, s, "ec2", "Action="+verb+"&InstanceId.1="+agent.InstanceID); code != 200 {
			t.Fatalf("%d %s", code, out)
		}
		s.waitForStarts()
		if got, _ := load(s, agent.InstanceID, &instance{}); got.State.Name != stateTerminated {
			t.Errorf("%s left it %s", verb, got.State.Name)
		}
		live := nodes()
		if len(live) != 2 || live[agent.Container] == nil || live[agent.Container].InstanceID == agent.InstanceID ||
			live[agent.Container].State.Name != stateRunning {
			t.Errorf("after %s: %+v", verb, live)
		}
		if code, _ := query(t, s, "ec2", "Action=StartInstances&InstanceId.1="+agent.InstanceID); code != 400 {
			t.Errorf("a terminated node was started: %d", code)
		}
	}
}

func TestTheServersInstanceGoesWithItsGroupAndComesBackWithTheNext(t *testing.T) {
	defer func(d time.Duration) { terminatedRetention = d }(terminatedRetention)
	terminatedRetention = 50 * time.Millisecond
	s, _, nodes := nodeCluster(t)
	c, _ := s.loadEKSCluster("c")
	id := s.serverNodeIdentity(c)
	s.setEKSClusterFields(c.Arn, map[string]any{"nimbusServerNode": id})
	makeGroup(t, s, "one", 1)
	eksOK(t, s, "DELETE", "/clusters/c/node-groups/one", "")
	waitUntil(t, "the delete to end", func() bool { return len(nodes()) == 0 && !s.store.Exists(s.eksNodegroupARN("c", "one")) })
	makeGroup(t, s, "two", 1)
	time.Sleep(3 * terminatedRetention) // the first group's removal of the record
	live := nodes()
	if len(live) != 1 {
		t.Fatalf("%+v", live)
	}
	for _, i := range live {
		if i.InstanceID != id.InstanceID || i.tagged("eks:nodegroup-name") != "two" {
			t.Errorf("%+v", i)
		}
	}
}

func TestADeletedClustersInstancesEnd(t *testing.T) {
	s, _, nodes := nodeCluster(t)
	makeGroup(t, s, "ng", 3)
	eksOK(t, s, "DELETE", "/clusters/c", "")
	waitUntil(t, "the delete to end", func() bool { return !s.store.Exists(s.eksClusterARN("c")) })
	if live := nodes(); len(live) != 0 {
		t.Errorf("%d instances outlived the cluster", len(live))
	}
}

// An agent that cannot be started leaves no instance behind that says pending.
func TestANodeThatNeverCameUpIsNoInstance(t *testing.T) {
	s, f, nodes := nodeCluster(t)
	makeGroup(t, s, "ng", 1)
	f.FailRun = fmt.Errorf("no room")
	resize(t, s, "ng", 2)
	if live := nodes(); len(live) != 1 {
		t.Errorf("%+v", live)
	}
}

func TestARestartKeepsTheNodesInstances(t *testing.T) {
	s, _, nodes := nodeCluster(t)
	makeGroup(t, s, "ng", 3)
	ids := func() (out []string) {
		for _, i := range nodes() {
			out = append(out, i.InstanceID)
		}
		slices.Sort(out)
		return out
	}
	before := ids()
	s.reattach(t.Context())
	s.waitForStarts()
	if after := ids(); !slices.Equal(before, after) || len(after) != 3 {
		t.Errorf("%v became %v", before, after)
	}

	// Stopped between the answer to a terminate and the end of it.
	var agent *instance
	for _, i := range nodes() {
		if !i.Node.Server {
			agent = i
		}
	}
	s.setInstanceState(agent.InstanceID, stateShuttingDown)
	s.reattach(t.Context())
	s.waitForStarts()
	if got, _ := load(s, agent.InstanceID, &instance{}); got.State.Name != stateTerminated || len(nodes()) != 3 {
		t.Errorf("%s, and %d nodes", got.State.Name, len(nodes()))
	}
}

// Two nodes ended together: the first one's replacement is started while the
// second is still there. Found live, where a node had another's zone.
func TestANodeOnItsWayOutGetsNoSecondInstance(t *testing.T) {
	s, f, nodes := nodeCluster(t)
	makeGroup(t, s, "ng", 3)
	var agent *instance
	for _, i := range nodes() {
		if !i.Node.Server {
			agent = i
		}
	}
	s.setInstanceState(agent.InstanceID, stateShuttingDown)
	if err := s.scaleEKSCluster(t.Context(), "c"); err != nil { // somebody else's turn
		t.Fatal(err)
	}
	if live := nodes(); live[agent.Container] != nil {
		t.Errorf("%s has a second instance, %s", agent.Container, live[agent.Container].InstanceID)
	}
	// Ended twice, the second time after its replacement has its name.
	s.changeNode(agent.InstanceID, "TerminateInstances")
	next := nodes()[agent.Container]
	if next == nil || len(nodes()) != 3 {
		t.Fatalf("%+v", nodes())
	}
	removed := 0
	f.OnRemove = func(docker.Container) { removed++ }
	s.setInstanceState(agent.InstanceID, stateShuttingDown)
	s.retireInstance(agent.InstanceID)
	s.changeNode(agent.InstanceID, "TerminateInstances")
	s.changeNode(agent.InstanceID, "RebootInstances")
	if got := nodes()[agent.Container]; removed != 0 || got == nil || got.InstanceID != next.InstanceID {
		t.Errorf("%d containers removed for an instance that had ended", removed)
	}
	// Its container went with a smaller group before its own turn came.
	s.setInstanceState(next.InstanceID, stateShuttingDown)
	resize(t, s, "ng", 1)
	if got, _ := load(s, next.InstanceID, &instance{}); got.State.Name != stateTerminated {
		t.Errorf("its container has gone and it is %s", got.State.Name)
	}
}

func TestANodesTypeIsNoOtherArgument(t *testing.T) {
	s, _, _ := nodeCluster(t)
	eksRefused(t, s, "POST", "/clusters/c/node-groups", `{"nodegroupName":"x","nodeRole":"r","subnets":["subnet-a"],
		"instanceTypes":["m5.large,node-role.kubernetes.io/control-plane=true"],"scalingConfig":{"desiredSize":1}}`, "InvalidParameterException", "not an instance type")
	for _, args := range [][2]string{{"us-east-1a,x=y", ""}, {"us-east-1a", "us-east-1a"}} {
		_ = updateTyped(s, "subnet-a", func(sn *subnet) { sn.AvailabilityZone = args[0] })
		s.saveNode(&eksNodegroup{ClusterName: "c", NodegroupName: "n"}, s.newNodeIdentity("subnet-a"), "x-agent-9", stateRunning, false)
		if got := s.nodeLabels(&eksNodegroup{ClusterName: "c", NodegroupName: "n"}, "x-agent-9")["topology.kubernetes.io/zone"]; got != args[1] {
			t.Errorf("zone %q became the label %q", args[0], got)
		}
		s.retireInstance(s.liveNodes("c")["x-agent-9"].InstanceID)
	}
}
