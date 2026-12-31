package aws

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

// Which instances reach the internet.
//
// By AWS's rules (vpc/latest/userguide/VPC_Internet_Gateway.html and
// vpc-nat-gateway.html): the route table of the instance's subnet has a route
// for 0.0.0.0/0, and that goes to an internet gateway, for which the instance
// needs a public address, or to a public NAT gateway whose own subnet has such
// a route. The engine carries it out (internal/engines/cloudnet), and
// Nimbus itself stays reachable either way.
//
// An instance launched without a subnet is in no VPC that Nimbus has. On AWS it
// would be in the default one, whose subnets are public, so it is treated so.
//
// The nodes of an EKS cluster are instances too, and theirs is the way of the
// pods on them (internal/engines/k3s/ways.go).

func (s *Server) outsideFrom(i *instance, hops int) bool {
	if i.SubnetID == "" {
		return true
	}
	r := s.wayOutOf(i.SubnetID, i.VpcID)
	if r != nil && strings.HasPrefix(r.GatewayID, "igw-") {
		return s.publicIPOf(i) != ""
	}
	return r != nil && s.routeReaches(r, hops)
}

// routeReaches says whether what a route goes to, that is no internet gateway,
// passes on to the internet.
func (s *Server) routeReaches(r *route, hops int) bool {
	switch {
	case hops > 2: // instances that route to each other go nowhere
		return false
	case r.NatGatewayID != "":
		n, err := load(s, r.NatGatewayID, &natGateway{})
		if err != nil || n.ConnectivityType != "public" {
			return false
		}
		up := s.wayOutOf(n.SubnetID, n.VpcID)
		return up != nil && strings.HasPrefix(up.GatewayID, "igw-")
	case r.InstanceID != "":
		// A NAT instance. One forwards what is not its own only with the
		// source/destination check off.
		via := s.liveInstance(r.InstanceID)
		return via != nil && !via.SourceDestCheck && via.State.Name == stateRunning && s.outsideFrom(via, hops+1)
	}
	return false
}

// publicSides is the address an instance is reached at from the internet, and
// the one it leaves by: its own, or that of the NAT gateway or instance.
func (s *Server) publicSides(i *instance) (at, as string) {
	r := s.wayOutOf(i.SubnetID, i.VpcID)
	if r != nil && strings.HasPrefix(r.GatewayID, "igw-") {
		at = s.publicIPOf(i)
		return at, at
	}
	return "", s.natAddress(r, 0)
}

func (s *Server) natAddress(r *route, hops int) string {
	if r == nil || hops > 2 {
		return ""
	}
	if n, err := load(s, r.NatGatewayID, &natGateway{}); r.NatGatewayID != "" && err == nil && len(n.NatGatewayAddresses) > 0 {
		return n.NatGatewayAddresses[0].PublicIP
	}
	if via := s.liveInstance(r.InstanceID); r.InstanceID != "" && via != nil {
		if up := s.wayOutOf(via.SubnetID, via.VpcID); up != nil && strings.HasPrefix(up.GatewayID, "igw-") {
			return s.publicIPOf(via)
		} else {
			return s.natAddress(up, hops+1)
		}
	}
	return ""
}

// wayOutOf is a subnet's route for everything else, if it has one that works.
func (s *Server) wayOutOf(subnetID, vpcID string) *route {
	t := s.routeTableOf(subnetID, vpcID)
	if t == nil {
		return nil
	}
	for _, r := range t.RouteSet {
		if r.DestinationCidrBlock == "0.0.0.0/0" && s.routeState(vpcID, r) == "active" {
			return &r
		}
	}
	return nil
}

// routeTableOf is a subnet's own route table, or its network's main one.
func (s *Server) routeTableOf(subnetID, vpcID string) *routeTable {
	var main *routeTable
	for _, t := range s.routeTables() {
		if t.VpcID != vpcID {
			continue
		}
		for _, a := range t.AssociationSet {
			if a.SubnetID == subnetID {
				return &t
			}
			if a.Main {
				main = &t
			}
		}
	}
	return main
}

// wantsPublicIP is what a launch says about an address of its own, or else what
// its subnet does.
func wantsPublicIP(p params, sn subnet) bool {
	if said := p.str("NetworkInterface.1.AssociatePublicIpAddress"); said != "" {
		return strings.EqualFold(said, "true")
	}
	return sn.SubnetID == "" || sn.MapPublicIPOnLaunch
}

// autoPublicIP is the address AWS gives an instance at launch. It is from
// 198.18.0.0/15, which is nobody's (RFC 2544), and the same after a stop, where
// AWS would give another.
func autoPublicIP(instanceID string) string {
	sum := sha256.Sum256([]byte("nimbus/aws/public-ip/" + instanceID))
	return fmt.Sprintf("198.%d.%d.%d", 18+int(sum[0])%2, sum[1], 1+int(sum[2])%254)
}

// publicIPOf is the instance's public address now: an Elastic IP address that
// is associated with it, or the one from its launch while it is not off.
func (s *Server) publicIPOf(i *instance) string {
	for _, e := range list[elasticIP](s, typeEIP) {
		if e.InstanceID == i.InstanceID {
			return e.PublicIP
		}
	}
	if i.State.Name == stateStopped || i.State.Name == stateTerminated {
		return ""
	}
	return i.LaunchPublicIP
}

// rerouteWait is how long an answer is held for the instances it changes.
const rerouteWait = 5 * time.Second

// reroute opens and closes what a change in a network has opened and closed.
// The caller holds its answer meanwhile, so that Terraform's next step finds it
// done; instances that are still booting may take longer, and get it then.
func (s *Server) reroute() {
	if s.net.Stale()+s.k3s.StaleWays() == 0 {
		return
	}
	done := make(chan struct{})
	s.background(func() {
		defer close(done)
		s.settleRoutes()
	})
	select {
	case <-done:
	case <-time.After(rerouteWait):
	}
}

func (s *Server) settleRoutes() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s.net.Settle(ctx)
	s.k3s.SettleWays(ctx)
}
