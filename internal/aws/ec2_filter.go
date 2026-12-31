package aws

import (
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// What a VPC gives a running instance: the addresses of the others in it, a way
// out or none (ec2_outside.go), and what its security groups and its subnet's
// network ACL let through. The engine carries it out (internal/engines/cloudnet).
//
// AWS's rules, from the VPC user guide's pages on security groups and network
// ACLs, read 2026-12-28. A security group only allows, remembers connections,
// and one that names another group means the private addresses of the instances
// in it. A network ACL is asked for what enters or leaves the subnet, in the
// order of its numbers, and remembers nothing.
//
// A public address is reached over the internet, so by whoever has a way there
// and as the address they leave by, from within the VPC too.
//
// Not followed: IPv6 and prefix lists. An instance launched without a subnet is in no
// VPC that Nimbus has, so nobody reaches it.

func (s *Server) networkOf(id string) cloudnet.Want {
	if strings.HasPrefix(id, "arn:") {
		return s.networkOfFunction(id)
	}
	if strings.HasPrefix(id, "vpn-") {
		return s.networkOfEnd(id)
	}
	i := s.liveInstance(id)
	if i == nil {
		return cloudnet.Want{}
	}
	w := cloudnet.Want{Open: s.outsideFrom(i, 0)}
	if i.SubnetID == "" {
		return w
	}
	groups := make([]string, 0, len(i.Groups))
	for _, g := range i.Groups {
		groups = append(groups, g.GroupID)
	}
	w.Public, w.LeavesAs = s.publicSides(i)
	s.inVPC(&w, i.VpcID, i.SubnetID, i.PrivateIP, groups)
	return w
}

// inVPC fills in what is true of anything with an address in a subnet.
func (s *Server) inVPC(w *cloudnet.Want, vpcID, subnetID, ip string, groups []string) {
	w.IP, w.Filter, w.Peers = ip, true, map[string]string{}
	named := false
	if v, err := load(s, vpcID, &vpc{}); err == nil {
		w.Within, named = []string{v.CidrBlock}, v.Attributes["enableDnsSupport"]
	}
	w.Names = map[string][]string{}
	members := map[string][]string{} // a group's addresses
	for _, other := range s.membersOf(vpcID) {
		if other.ip != ip {
			w.Peers[other.ip] = other.id
		}
		// Of functions Amazon's name server knows none.
		if name := privateDNSFor(other.ip, s.cfg.Region); named && !strings.HasPrefix(other.id, "arn:") {
			short, _, _ := strings.Cut(name, ".")
			w.Names[other.ip] = []string{name, short}
		}
		for _, g := range groupsOr(other.groups, vpcID) {
			members[g] = append(members[g], other.ip)
		}
	}
	for _, other := range s.acrossPeerings(vpcID, subnetID, ip) {
		w.Peers[other.ip] = other.id
		w.Within = append(w.Within, other.ip+"/32")
		for _, g := range groupsOr(other.groups, other.vpc) {
			members[g] = append(members[g], other.ip)
		}
	}
	for _, id := range groupsOr(groups, vpcID) {
		g, err := load(s, id, &securityGroup{})
		if err != nil && id == defaultGroupID(vpcID) {
			g, err = s.defaultGroup(vpcID), nil
		}
		if err != nil {
			continue
		}
		w.In = append(w.In, permitted(g.IPPermissions, members)...)
		w.Out = append(w.Out, permitted(g.IPPermissionsEgress, members)...)
	}
	w.EdgeIn, w.EdgeOut = s.subnetEdge(subnetID)
	w.Via = s.waysOver(vpcID, subnetID)
}

// groupsOr is who somebody belongs to: a VPC's default group if to no other.
func groupsOr(groups []string, vpcID string) []string {
	if len(groups) == 0 {
		return []string{defaultGroupID(vpcID)}
	}
	return groups
}

// vpcMember is who has an address in a VPC: an instance or a function.
type vpcMember struct {
	id, ip, subnet, vpc string
	groups              []string
}

func (s *Server) membersOf(vpcID string) []vpcMember {
	var out []vpcMember
	for _, i := range list[instance](s, typeInstance) {
		if i.VpcID != vpcID || i.PrivateIP == "" || i.State.Name == stateTerminated {
			continue
		}
		m := vpcMember{id: i.InstanceID, ip: i.PrivateIP, subnet: i.SubnetID, vpc: vpcID}
		for _, g := range i.Groups {
			m.groups = append(m.groups, g.GroupID)
		}
		out = append(out, m)
	}
	for _, fn := range s.vpcFunctions() {
		if fn.VpcConfig.VpcId != vpcID {
			continue
		}
		// One without an address is nobody: a rule for "" would be for all.
		if ip := s.lambdaIP(&fn); ip != "" {
			out = append(out, vpcMember{id: fn.FunctionArn, ip: ip, subnet: fn.VpcConfig.SubnetIds[0], vpc: vpcID, groups: fn.VpcConfig.SecurityGroupIds})
		}
	}
	return out
}

func permitted(rules []ipPermission, members map[string][]string) []cloudnet.Rule {
	var out []cloudnet.Rule
	for _, p := range rules {
		r := cloudnet.Rule{Proto: p.IPProtocol}
		if r.Proto == "-1" {
			r.Proto = ""
		}
		from, to := -1, -1
		if p.FromPort != nil {
			from = *p.FromPort
		}
		if p.ToPort != nil {
			to = *p.ToPort
		}
		if r.Proto == "icmp" || r.Proto == "1" {
			r.ICMP = &[2]int{from, to}
		} else if r.Proto != "" { // ports that are not said are none that can be read, which lets nothing in
			r.Ports = &[2]int{from, to}
		}
		var peers []string
		for _, x := range p.IPRanges {
			peers = append(peers, x.CidrIP)
		}
		for _, g := range p.Groups {
			peers = append(peers, members[g.GroupID]...)
		}
		slices.Sort(peers)
		for _, peer := range slices.Compact(peers) {
			if peer == "" {
				continue
			}
			r.Peer = peer
			out = append(out, r)
		}
	}
	return out
}

// subnetEdge is the subnet's network ACL, or nothing for one that lets
// everything through, as each VPC's default does.
func (s *Server) subnetEdge(subnetID string) (in, out []cloudnet.Rule) {
	sn, err := load(s, subnetID, &subnet{})
	if err != nil {
		return nil, nil
	}
	all := s.nacls()
	at := slices.IndexFunc(all, func(a networkACL) bool {
		return slices.ContainsFunc(a.AssociationSet, func(x naclAssociation) bool { return x.SubnetID == subnetID })
	})
	if at < 0 {
		return nil, nil
	}
	own := cloudnet.Rule{Peer: sn.CidrBlock} // which it is not asked about
	in, out = []cloudnet.Rule{own}, []cloudnet.Rule{own}
	entries := slices.Clone(all[at].EntrySet)
	slices.SortStableFunc(entries, func(a, b naclEntry) int { return a.RuleNumber - b.RuleNumber })
	for _, e := range entries {
		if e.CidrBlock == "" {
			continue
		}
		r := cloudnet.Rule{Deny: e.RuleAction != "allow", Peer: e.CidrBlock, Proto: e.Protocol}
		if r.Proto == "-1" {
			r.Proto = ""
		}
		if e.PortRange != nil {
			r.Ports = &[2]int{e.PortRange.From, e.PortRange.To}
		}
		if e.Icmp != nil {
			r.ICMP = &[2]int{e.Icmp.Type, e.Icmp.Code}
		}
		if e.Egress {
			out = append(out, r)
		} else {
			in = append(in, r)
		}
	}
	everything := cloudnet.Rule{Peer: "0.0.0.0/0"}
	if len(in) > 1 && in[1] == everything {
		in = nil
	}
	if len(out) > 1 && out[1] == everything {
		out = nil
	}
	return in, out
}
