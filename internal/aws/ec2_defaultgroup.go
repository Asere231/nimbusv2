package aws

import (
	"slices"
	"strings"
)

// The security group a VPC comes with. "We create a default security group for
// each VPC", which lets its own members in and everybody out, and "if you
// don't associate a security group with your resource, we associate the default
// security group" (vpc/latest/userguide, default-security-group, read
// 2026-12-28). It cannot be deleted.
//
// As the default network ACL, it is worked out from the VPC and stored once
// somebody uses, changes or tags it.

const defaultGroupName = "default"

func defaultGroupID(vpcID string) string { return "sg-0" + stableID(vpcID+"/default-group", 16) }

// isDefault asks the id: before 2026-12-28 anybody could name a group "default".
func (g *securityGroup) isDefault() bool { return g.GroupID == defaultGroupID(g.VpcID) }

func (s *Server) defaultGroup(vpcID string) *securityGroup {
	id := defaultGroupID(vpcID)
	rule := func(what string) keptRule { return keptRule{RuleID: "sgr-0" + stableID(id+what, 16)} }
	return &securityGroup{GroupID: id, GroupName: defaultGroupName, GroupDescription: "default VPC security group", VpcID: vpcID, OwnerID: s.cfg.AccountID,
		IPPermissions:       []ipPermission{{IPProtocol: "-1", Groups: []userIDGroupPair{{GroupID: id, UserID: s.cfg.AccountID, keptRule: rule("in")}}}},
		IPPermissionsEgress: []ipPermission{{IPProtocol: "-1", IPRanges: []ipRange{{CidrIP: "0.0.0.0/0", keptRule: rule("out")}}}}}
}

// groups is every security group, each VPC's default among them.
func (s *Server) groups() []securityGroup {
	all := list[securityGroup](s, typeSG)
	stored := map[string]bool{}
	for _, g := range all {
		stored[g.GroupID] = true
	}
	for _, v := range list[vpc](s, typeVPC) {
		if g := s.defaultGroup(v.VpcID); !stored[g.GroupID] {
			all = append(all, *g)
		}
	}
	return all
}

// isDefaultGroup looks, and stores nothing.
func (s *Server) isDefaultGroup(id string) bool {
	return slices.ContainsFunc(s.groups(), func(g securityGroup) bool { return g.GroupID == id && g.isDefault() })
}

// group is a security group that something is about to name or to change, or
// nil. A default one is stored from then on.
func (s *Server) group(id string) *securityGroup {
	s.defaultMu.Lock()
	defer s.defaultMu.Unlock()
	if g, err := load(s, id, &securityGroup{}); err == nil && g.GroupID == id {
		return g
	}
	if strings.HasPrefix(id, "sg-") {
		for _, v := range list[vpc](s, typeVPC) {
			if defaultGroupID(v.VpcID) == id {
				g := s.defaultGroup(v.VpcID)
				_ = s.save(g, typeSG, g.GroupName, v.VpcID)
				return g
			}
		}
	}
	return nil
}

// groupFor refuses a security group that is not there or is in another VPC than
// what is to be in it. An instance launched without a subnet has no VPC here.
func (s *Server) groupFor(id, vpcID string) *apiError {
	g := s.group(id)
	switch {
	case g == nil:
		return notFound(typeSG, id)
	case vpcID != "" && g.VpcID != vpcID:
		return errorf(400, "InvalidParameter", "Security group %s and the instance's subnet belong to different networks.", id)
	}
	return nil
}
