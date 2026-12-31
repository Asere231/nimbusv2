package aws

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/k3s"
)

// A node group's nodes as the EC2 instances they are on AWS.
//
// The node is a k3s container either way. What this adds is its other half: a
// record in EC2 with an id, a subnet, an address and the tags EKS puts there,
// and in the cluster a Node that says the same. Three things tie the two
// together, and tools use all of them: the Node's name is the instance's
// private DNS name, its providerID ends in the instance's id, and its zone is
// the zone of the instance's subnet.
//
// Those are settled when a node joins and cannot change afterwards, so the
// record is made just before the container is, in pending.
//
// A group is an Auto Scaling group underneath, and that is what an instance
// somebody ends by hand shows: another takes its place. The one node this
// cannot be true of is the server, which runs the control plane here where AWS
// has it elsewhere, so ending that one is refused.

// nodeRef marks an instance as a node of a cluster.
type nodeRef struct {
	Cluster   string `json:"cluster"`
	Nodegroup string `json:"nodegroup"`
	Server    bool   `json:"server,omitempty"`
}

// nodeIdentity is what a node is called, on both sides.
type nodeIdentity struct {
	InstanceID string `json:"instanceId"`
	SubnetID   string `json:"subnetId"`
	VpcID      string `json:"vpcId"`
	Zone       string `json:"zone"`
	PrivateIP  string `json:"privateIp"`
	PrivateDNS string `json:"privateDns"`
}

func (n nodeIdentity) kubeletArg() string {
	return "--kubelet-arg=provider-id=aws:///" + n.Zone + "/" + n.InstanceID
}

const nodegroupPool = "nodegroup/"

// newNodeIdentity makes one in a subnet. No two live instances of a subnet may
// share an address, because a Node is named after its own. nodeMu is held.
func (s *Server) newNodeIdentity(subnetID string) nodeIdentity {
	n := nodeIdentity{InstanceID: newID("i"), SubnetID: subnetID, Zone: s.cfg.Region + "a"}
	sn, _ := load(s, subnetID, &subnet{})
	n.VpcID, n.Zone = sn.VpcID, azOr(sn.AvailabilityZone, n.Zone)
	n.PrivateIP = azOr(freePrivateIP(sn.CidrBlock, n.InstanceID, s.takenIPs(subnetID)), privateIPFor(sn.CidrBlock, n.InstanceID))
	n.PrivateDNS = privateDNSFor(n.PrivateIP, s.cfg.Region)
	return n
}

// serverNodeIdentity is for the cluster's own node, made with the cluster.
func (s *Server) serverNodeIdentity(c *eksCluster) *nodeIdentity {
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	subnetID := ""
	if len(c.ResourcesVpcConfig.SubnetIds) > 0 {
		subnetID = c.ResourcesVpcConfig.SubnetIds[0]
	}
	n := s.newNodeIdentity(subnetID)
	return &n
}

// liveNodes is a cluster's node instances that are not on their way out, by
// container.
func (s *Server) liveNodes(cluster string) map[string]*instance {
	return s.nodesIn(cluster, statePending, stateRunning)
}

// leavingNodes are those that are, and whose container may still be there.
func (s *Server) leavingNodes(cluster string) map[string]*instance {
	return s.nodesIn(cluster, stateShuttingDown, stateStopping)
}

func (s *Server) nodesIn(cluster string, states ...string) map[string]*instance {
	out := map[string]*instance{}
	for _, i := range list[instance](s, typeInstance) {
		if i.Node != nil && i.Node.Cluster == cluster && slices.Contains(states, i.State.Name) {
			out[i.Container] = &i
		}
	}
	return out
}

func (ng *eksNodegroup) nodeType() string {
	if len(ng.InstanceTypes) > 0 {
		return ng.InstanceTypes[0]
	}
	return "t3.medium" // EKS's default
}

// asgName is the Auto Scaling group's, fixed for the life of the node group.
func (ng *eksNodegroup) asgName() string {
	h := stableID(fmt.Sprintf("asg|%s|%f", ng.NodegroupArn, ng.CreatedAt), 32)
	return fmt.Sprintf("eks-%s-%s-%s-%s-%s-%s", ng.NodegroupName, h[:8], h[8:12], h[12:16], h[16:20], h[20:])
}

// nodeTags are those EKS and Auto Scaling put on an instance. A node group's
// own tags are not among them, as on AWS.
func (ng *eksNodegroup) nodeTags() []tag {
	return []tag{
		{Key: "aws:autoscaling:groupName", Value: ng.asgName()},
		{Key: "aws:eks:cluster-name", Value: ng.ClusterName},
		{Key: "eks:cluster-name", Value: ng.ClusterName},
		{Key: "eks:nodegroup-name", Value: ng.NodegroupName},
		{Key: "k8s.io/cluster-autoscaler/" + ng.ClusterName, Value: "owned"},
		{Key: "k8s.io/cluster-autoscaler/enabled", Value: "true"},
		{Key: "kubernetes.io/cluster/" + ng.ClusterName, Value: "owned"},
	}
}

func (s *Server) saveNode(ng *eksNodegroup, n nodeIdentity, container, state string, server bool) {
	i := &instance{
		InstanceID: n.InstanceID, ImageID: "ami-" + stableID("eks|"+ng.AmiType+"|"+ng.Version, 17),
		State:        instanceState{Code: stateCode(state), Name: state},
		InstanceType: ng.nodeType(), LaunchTime: time.Now().UTC().Format(time.RFC3339),
		Placement: placement{AvailabilityZone: n.Zone, Tenancy: "default"},
		SubnetID:  n.SubnetID, VpcID: n.VpcID, PrivateIP: n.PrivateIP, PrivateDNS: n.PrivateDNS,
		TagSet: ng.nodeTags(), ReservationID: newID("r"), Architecture: "x86_64",
		RootDeviceType: "ebs", RootDeviceName: "/dev/xvda", VirtualizationType: "hvm", Hypervisor: "xen",
		EnaSupport: true, SourceDestCheck: true, CPUCredits: defaultCredits(ng.nodeType()),
		Container: container, Node: &nodeRef{Cluster: ng.ClusterName, Nodegroup: ng.NodegroupName, Server: server},
	}
	if sn, err := load(s, n.SubnetID, &subnet{}); err == nil && sn.MapPublicIPOnLaunch {
		i.LaunchPublicIP = autoPublicIP(n.InstanceID)
	}
	i.Monitoring.State = "disabled"
	if err := s.save(i, typeInstance, ng.ClusterName+"-"+ng.NodegroupName, n.SubnetID); err != nil {
		log.Printf("nimbus: recording the instance of node %s: %v", container, err)
	}
}

// joining is asked by the engine as it is about to start another node of ng. It
// goes to the subnet with the fewest of the group's.
func (s *Server) joining(ng *eksNodegroup, container string) k3s.Joining {
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	// The name is free, so whoever had it has gone.
	for _, old := range []*instance{s.liveNodes(ng.ClusterName)[container], s.leavingNodes(ng.ClusterName)[container]} {
		if old != nil {
			s.retireInstance(old.InstanceID)
		}
	}
	in := map[string]int{}
	for _, i := range s.liveNodes(ng.ClusterName) {
		if i.Node.Nodegroup == ng.NodegroupName {
			in[i.SubnetID]++
		}
	}
	subnetID := ""
	if len(ng.Subnets) > 0 {
		subnetID = slices.MinFunc(ng.Subnets, func(a, b string) int { return in[a] - in[b] })
	}
	n := s.newNodeIdentity(subnetID)
	s.saveNode(ng, n, container, statePending, false)
	args := []string{n.kubeletArg()}
	// From its first moment: k3s's cloud controller calls the type of a node that
	// has none "k3s".
	labels := s.nodeLabels(ng, container)
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		args = append(args, "--node-label="+key+"="+labels[key])
	}
	return k3s.Joining{Hostname: n.PrivateDNS, Args: args}
}

// nodeLabels are what the cloud says about one node, which on AWS its cloud
// controller puts there. Spreading pods over zones needs them. Each has its old
// name too, as on EKS: the cloud controller k3s has copies an old one over the
// new, and wrote "k3s" as the type again after every change here.
func (s *Server) nodeLabels(ng *eksNodegroup, container string) map[string]string {
	labels := map[string]string{
		"node.kubernetes.io/instance-type": ng.nodeType(), "beta.kubernetes.io/instance-type": ng.nodeType(),
		"topology.kubernetes.io/region": s.cfg.Region, "failure-domain.beta.kubernetes.io/region": s.cfg.Region,
	}
	zone := ""
	if i := s.liveNodes(ng.ClusterName)[container]; i != nil {
		zone = i.Placement.AvailabilityZone
	} else if c, aerr := s.loadEKSCluster(ng.ClusterName); aerr == nil && c.ServerNode != nil && !strings.Contains(container, "-agent-") {
		zone = c.ServerNode.Zone
	}
	if zone != "" {
		labels["topology.kubernetes.io/zone"], labels["failure-domain.beta.kubernetes.io/zone"] = zone, zone
	}
	// They go on a command line, where a comma begins another label.
	maps.DeleteFunc(labels, func(_, value string) bool { return !labelValueShape.MatchString(value) })
	return labels
}

// syncNodes makes EC2 say what the cluster's containers are: poolOf is the pool
// each is in, nil when the cluster has gone. It is called in the cluster's
// turn, so poolOf is never older than what another change wrote.
func (s *Server) syncNodes(cluster string, poolOf map[string]string) {
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	live, leaving := s.liveNodes(cluster), s.leavingNodes(cluster)
	c, _ := s.loadEKSCluster(cluster)
	for container, pool := range poolOf {
		name, isGroup := strings.CutPrefix(pool, nodegroupPool)
		if !isGroup || c == nil {
			continue
		}
		ng, aerr := s.loadNodegroup(cluster, name)
		if aerr != nil {
			continue
		}
		i, server := live[container], !strings.Contains(container, "-agent-")
		delete(live, container)
		switch {
		case i == nil && leaving[container] != nil: // its own turn comes
		case i == nil && server && c.ServerNode != nil:
			s.saveNode(ng, *c.ServerNode, container, stateRunning, true)
		case i == nil: // from before nodes were instances
			subnetID := ""
			if len(ng.Subnets) > 0 {
				subnetID = ng.Subnets[0]
			}
			s.saveNode(ng, s.newNodeIdentity(subnetID), container, stateRunning, server)
		case i.State.Name == statePending || i.Node.Nodegroup != name:
			_ = updateTyped(s, i.InstanceID, func(i *instance) {
				if i.State.Name == statePending {
					i.State = instanceState{Code: stateCode(stateRunning), Name: stateRunning}
				}
				if i.Node.Nodegroup != name { // the server, lent to another group
					i.Node.Nodegroup, i.TagSet, i.InstanceType = name, ng.nodeTags(), ng.nodeType()
				}
			})
		}
	}
	for _, i := range live {
		s.retireInstance(i.InstanceID)
	}
	for container, i := range leaving {
		if _, there := poolOf[container]; !there {
			s.retireInstance(i.InstanceID)
		}
	}
}

// dropUnjoined retires the instances of nodes that never came up.
func (s *Server) dropUnjoined(cluster string) {
	cl := s.k3s.Get(s.eksClusterARN(cluster))
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	for container, i := range s.liveNodes(cluster) {
		if i.State.Name == statePending && (cl == nil || !slices.Contains(cl.Agents, container)) {
			s.retireInstance(i.InstanceID)
		}
	}
}

// refuseNodeVerb says why a verb may not be used on an instance that is a node,
// or nil.
func refuseNodeVerb(i *instance, action string) *apiError {
	switch {
	case i.Node == nil:
		return nil
	case i.State.Name != stateRunning && i.State.Name != statePending:
		if action == "TerminateInstances" {
			return nil // twice is ordinary
		}
		return errorf(400, "IncorrectInstanceState", "The instance '%s' is not in a state from which this can be done: it is %s", i.InstanceID, i.State.Name)
	case i.Node.Server:
		return errorf(400, "OperationNotPermitted", "Instance %s is the node that also runs the control plane of the EKS cluster %s in Nimbus, "+
			"where AWS runs that elsewhere, so it goes only with the cluster. The group's other nodes can be ended.", i.InstanceID, i.Node.Cluster)
	}
	return nil
}

// changeNode carries out a verb on a node. Ending one makes the group bring up
// another, which is what its Auto Scaling group does, and stopping one too: to
// that a stopped instance is an unhealthy one, which it replaces.
func (s *Server) changeNode(id, action string) {
	i, err := load(s, id, &instance{})
	if err != nil || i.Node == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	arn := s.eksClusterARN(i.Node.Cluster)
	still := func() bool {
		now, err := load(s, id, &instance{})
		return err == nil && now.State.Name != stateTerminated
	}
	switch action {
	case "RebootInstances":
		if err := s.k3s.RestartAgent(ctx, arn, i.Container, still); err != nil {
			log.Printf("nimbus: rebooting node %s: %v", id, err)
		}
		s.setRebooting(id, false)
	case "StopInstances", "TerminateInstances":
		if i.State.Name == stateTerminated {
			s.retireInstance(id)
			return
		}
		if err := s.k3s.RemoveAgent(ctx, arn, i.Container, still); err != nil {
			// Its container is still there, and so is the node.
			log.Printf("nimbus: ending node %s: %v", id, err)
			s.setInstanceState(id, stateRunning)
			return
		}
		s.retireInstance(id)
		if s.k3s.Get(arn) == nil {
			return
		}
		if ng, aerr := s.loadNodegroup(i.Node.Cluster, i.Node.Nodegroup); aerr == nil {
			if err := s.mayJoin(ng); err != nil {
				s.settleNodegroup(ng.NodegroupArn, err) // no replacement comes
			}
		}
		if err := s.scaleEKSCluster(ctx, i.Node.Cluster); err != nil {
			log.Printf("nimbus: replacing node %s: %v", id, err)
		}
	}
}

// nodeIsPrivate says whether the pods on a node have no way to the internet: by
// the routes of its subnet, as any instance.
func (s *Server) nodeIsPrivate(clusterARN, container string) bool {
	res, err := s.store.Get(clusterARN)
	if err != nil {
		return false
	}
	i := s.liveNodes(res.Name)[container]
	if i == nil {
		i = s.leavingNodes(res.Name)[container] // still there until it has gone
	}
	return i != nil && !s.outsideFrom(i, 0)
}

// adoptNodes brings the instances in step after a restart, and finishes the
// verbs one cut short.
func (s *Server) adoptNodes() {
	for _, i := range list[instance](s, typeInstance) {
		switch {
		case i.Node == nil || i.State.Name == stateTerminated:
		case !s.store.Exists(s.eksClusterARN(i.Node.Cluster)):
			s.retireInstance(i.InstanceID)
		case i.State.Name == stateShuttingDown || i.State.Name == stateStopping:
			s.background(func() { s.changeNode(i.InstanceID, "TerminateInstances") })
		}
	}
	for _, r := range s.store.List(func(r *core.Resource) bool { return r.Type == typeEKSCluster }) {
		if s.k3s.Get(r.ID) == nil {
			continue
		}
		s.background(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			err := s.k3s.PoolsOf(ctx, r.ID, func(poolOf map[string]string) { s.syncNodes(r.Name, poolOf) })
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("nimbus: the nodes of cluster %s could not be read: %v", r.Name, err)
			}
		})
	}
}
