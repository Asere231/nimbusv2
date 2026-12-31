package aws

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// The rules of a security group, one by one.
//
// A group is described in two ways: as permissions, where a port has a list of
// sources, and as rules, where each source is a rule with an id and tags. AWS
// keeps the second, and so does this: a permission that was authorized for two
// groups is two rules, and one of them is revoked alone. The two shapes and the
// requests are those of botocore's ec2 model (2016-11-15, read 2026-12-28).

type groupRule struct {
	RuleID      string        `xml:"securityGroupRuleId" json:"securityGroupRuleId"`
	GroupID     string        `xml:"groupId" json:"groupId"`
	OwnerID     string        `xml:"groupOwnerId" json:"groupOwnerId"`
	IsEgress    bool          `xml:"isEgress" json:"isEgress"`
	IPProtocol  string        `xml:"ipProtocol" json:"ipProtocol"`
	FromPort    int           `xml:"fromPort" json:"fromPort"`
	ToPort      int           `xml:"toPort" json:"toPort"`
	CidrIpv4    string        `xml:"cidrIpv4,omitempty" json:"cidrIpv4,omitempty"`
	CidrIpv6    string        `xml:"cidrIpv6,omitempty" json:"cidrIpv6,omitempty"`
	Referenced  *referencedSG `xml:"referencedGroupInfo,omitempty" json:"referencedGroupInfo,omitempty"`
	Description string        `xml:"description,omitempty" json:"description,omitempty"`
	TagSet      []tag         `xml:"tagSet>item,omitempty" json:"tagSet,omitempty"`
	ARN         string        `xml:"securityGroupRuleArn,omitempty" json:"-"`
}

type referencedSG struct {
	GroupID string `xml:"groupId" json:"groupId"`
	UserID  string `xml:"userId,omitempty" json:"userId,omitempty"`
}

func (r *groupRule) id() string      { return r.RuleID }
func (r *groupRule) tags() []tag     { return r.TagSet }
func (r *groupRule) setTags(t []tag) { r.TagSet = t }
func (r *groupRule) field(name string) ([]string, bool) {
	switch name {
	case "group-id":
		return []string{r.GroupID}, true
	case "security-group-rule-id":
		return []string{r.RuleID}, true
	}
	return nil, false
}

func (r groupRule) source() string {
	if r.Referenced != nil {
		return r.Referenced.GroupID
	}
	return r.CidrIpv4 + r.CidrIpv6
}

// same is what a duplicate is, and what a revoke by contents names. The
// description and the id do not count.
func (r groupRule) same(o groupRule) bool {
	return r.IsEgress == o.IsEgress && r.IPProtocol == o.IPProtocol && r.FromPort == o.FromPort && r.ToPort == o.ToPort && r.source() == o.source()
}

// normal puts a rule as AWS keeps it: a protocol by its name, and -1 for the
// ports of one that has none. That is required: aws provider 5.100.0 revokes
// the default egress rule with FromPort=0&ToPort=0 while DescribeSecurityGroups
// reports it with no ports, and compared strictly it was never found.
func (r *groupRule) normal() *apiError {
	r.IPProtocol = strings.ToLower(r.IPProtocol)
	if name := map[string]string{"6": "tcp", "17": "udp", "1": "icmp", "58": "icmpv6"}[r.IPProtocol]; name != "" {
		r.IPProtocol = name
	}
	switch r.IPProtocol {
	case "tcp", "udp":
		if r.FromPort < 0 || r.ToPort > 65535 || r.FromPort > r.ToPort {
			return errorf(400, "InvalidParameterValue", "Invalid port range %d-%d", r.FromPort, r.ToPort)
		}
	case "icmp", "icmpv6":
	case "":
		return errorf(400, "MissingParameter", "The request must contain the parameter ipProtocol")
	default:
		r.FromPort, r.ToPort = -1, -1
	}
	for _, c := range []*string{&r.CidrIpv4, &r.CidrIpv6} {
		if *c == "" {
			continue
		}
		p, err := netip.ParsePrefix(*c)
		if err != nil || p.Addr().Is4() != (c == &r.CidrIpv4) {
			return errorf(400, "InvalidParameterValue", "CIDR block %s is malformed", *c)
		}
		*c = p.Masked().String()
	}
	return nil
}

// rulesOf takes a group's permissions apart.
func (s *Server) rulesOf(g *securityGroup) []groupRule {
	var out []groupRule
	for _, d := range []struct {
		egress bool
		perms  []ipPermission
	}{{false, g.IPPermissions}, {true, g.IPPermissionsEgress}} {
		for _, p := range d.perms {
			for _, r := range p.apart() {
				r.IsEgress, r.GroupID, r.OwnerID = d.egress, g.GroupID, g.OwnerID
				if r.RuleID == "" { // of a group from before rules had ids
					r.RuleID = "sgr-0" + stableID(fmt.Sprint(g.GroupID, d.egress, p.IPProtocol, r.FromPort, r.ToPort, r.source()), 16)
				}
				r.ARN = "arn:aws:ec2:" + s.cfg.Region + ":" + g.OwnerID + ":security-group-rule/" + r.RuleID
				out = append(out, r)
			}
		}
	}
	return out
}

func (p ipPermission) apart() []groupRule {
	base := groupRule{IPProtocol: p.IPProtocol, FromPort: -1, ToPort: -1}
	if p.FromPort != nil {
		base.FromPort = *p.FromPort
	}
	if p.ToPort != nil {
		base.ToPort = *p.ToPort
	}
	var out []groupRule
	add := func(id, description string, tags []tag, set func(*groupRule)) {
		r := base
		r.RuleID, r.Description, r.TagSet = id, description, tags
		set(&r)
		out = append(out, r)
	}
	for _, x := range p.IPRanges {
		add(x.RuleID, x.Description, x.RuleTags, func(r *groupRule) { r.CidrIpv4 = x.CidrIP })
	}
	for _, x := range p.Ipv6Ranges {
		add(x.RuleID, x.Description, x.RuleTags, func(r *groupRule) { r.CidrIpv6 = x.CidrIpv6 })
	}
	for _, x := range p.Groups {
		add(x.RuleID, x.Description, x.RuleTags, func(r *groupRule) { r.Referenced = &referencedSG{GroupID: x.GroupID, UserID: x.UserID} })
	}
	return out
}

// setRules puts rules together again: one permission for each protocol and
// range of ports.
func (g *securityGroup) setRules(rules []groupRule) {
	g.IPPermissions, g.IPPermissionsEgress = []ipPermission{}, []ipPermission{}
	for _, r := range rules {
		perms := &g.IPPermissions
		if r.IsEgress {
			perms = &g.IPPermissionsEgress
		}
		at := slices.IndexFunc(*perms, func(p ipPermission) bool {
			return p.IPProtocol == r.IPProtocol && (p.FromPort == nil && r.IPProtocol == "-1" ||
				p.FromPort != nil && *p.FromPort == r.FromPort && p.ToPort != nil && *p.ToPort == r.ToPort)
		})
		if at < 0 {
			p := ipPermission{IPProtocol: r.IPProtocol}
			if r.IPProtocol != "-1" {
				p.FromPort, p.ToPort = &r.FromPort, &r.ToPort
			}
			*perms = append(*perms, p)
			at = len(*perms) - 1
		}
		p, kept := &(*perms)[at], keptRule{r.RuleID, r.TagSet}
		switch {
		case r.Referenced != nil:
			p.Groups = append(p.Groups, userIDGroupPair{GroupID: r.Referenced.GroupID, UserID: r.Referenced.UserID, Description: r.Description, keptRule: kept})
		case r.CidrIpv6 != "":
			p.Ipv6Ranges = append(p.Ipv6Ranges, ipv6Range{CidrIpv6: r.CidrIpv6, Description: r.Description, keptRule: kept})
		default:
			p.IPRanges = append(p.IPRanges, ipRange{CidrIP: r.CidrIpv4, Description: r.Description, keptRule: kept})
		}
	}
}

// keptRule is what of a rule its permission does not say.
type keptRule struct {
	RuleID   string `xml:"-" json:"nimbusRuleId,omitempty"`
	RuleTags []tag  `xml:"-" json:"nimbusRuleTags,omitempty"`
}

// readRules takes the rules out of a request: IpPermissions.N with lists of
// sources, or one rule with its fields beside GroupId.
func (s *Server) readRules(p params, egress bool) ([]groupRule, *apiError) {
	perms := readPermissions(p)
	if proto := p.str("IpProtocol"); proto != "" && len(perms) == 0 {
		perm := ipPermission{IPProtocol: proto}
		from, to := p.intOr("FromPort", -1), p.intOr("ToPort", -1)
		perm.FromPort, perm.ToPort = &from, &to
		if cidr := p.str("CidrIp"); cidr != "" {
			perm.IPRanges = []ipRange{{CidrIP: cidr}}
		}
		perms = []ipPermission{perm}
	}
	var out []groupRule
	for i, perm := range perms {
		if p.str(fmt.Sprintf("IpPermissions.%d.PrefixListIds.1.PrefixListId", i+1)) != "" {
			return nil, errorf(400, "InvalidParameterValue", "Nimbus has no prefix lists, so no rule can name one")
		}
		rules := perm.apart()
		if len(rules) == 0 {
			return nil, errorf(400, "MissingParameter", "Source or destination of the rule must be specified")
		}
		for _, r := range rules {
			r.IsEgress = egress
			if aerr := r.normal(); aerr != nil {
				return nil, aerr
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// changeRules changes a group's rules in one step. netMu is held.
func (s *Server) changeRules(id string, change func(g *securityGroup, rules []groupRule) ([]groupRule, *apiError)) *apiError {
	g := s.group(id)
	if g == nil {
		return notFound(typeSG, id)
	}
	rules, aerr := change(g, s.rulesOf(g))
	if aerr != nil {
		return aerr
	}
	g.setRules(rules)
	if err := updateTyped(s, id, func(now *securityGroup) {
		now.IPPermissions, now.IPPermissionsEgress = g.IPPermissions, g.IPPermissionsEgress
	}); err != nil {
		return errorf(500, "InternalError", "storing the security group: %v", err)
	}
	return nil
}

type sgRulesResponse struct {
	XMLName   xml.Name
	Xmlns     string      `xml:"xmlns,attr"`
	RequestID string      `xml:"requestId"`
	Return    bool        `xml:"return"`
	Rules     []groupRule `xml:"securityGroupRuleSet>item,omitempty"`
}

func writeRules(w http.ResponseWriter, action string, rules []groupRule) {
	writeXML(w, 200, sgRulesResponse{XMLName: xml.Name{Local: action + "Response"}, Xmlns: namespaceFor("ec2"),
		RequestID: requestID(), Return: true, Rules: rules})
}

// authorizeSG is AuthorizeSecurityGroupIngress and Egress.
func (s *Server) authorizeSG(w http.ResponseWriter, p params, egress bool) *apiError {
	incoming, aerr := s.readRules(p, egress)
	if aerr != nil {
		return aerr
	}
	tags := readTagSpecifications(p, "security-group-rule")
	var made []groupRule
	if aerr := s.changeRules(p.str("GroupId"), func(g *securityGroup, rules []groupRule) ([]groupRule, *apiError) {
		for _, r := range incoming {
			if slices.ContainsFunc(rules, r.same) {
				return nil, errorf(400, "InvalidPermission.Duplicate", "the specified rule \"peer: %s, %s, from port: %d, to port: %d, ALLOW\" already exists",
					r.source(), strings.ToUpper(r.IPProtocol), r.FromPort, r.ToPort)
			}
			if r.Referenced != nil {
				if s.group(r.Referenced.GroupID) == nil {
					return nil, notFound(typeSG, r.Referenced.GroupID)
				}
				// Whose a group is, is said only of another account's. aws provider
				// 5.100.0 writes "account/group" into its state for any that is not
				// the account it looked up, and with skip_requesting_account_id it
				// has looked up none, so the plan would never be empty.
				r.Referenced.UserID = ""
			}
			r.RuleID, r.TagSet, r.GroupID, r.OwnerID = newID("sgr"), tags, g.GroupID, g.OwnerID
			rules, made = append(rules, r), append(made, r)
		}
		return rules, nil
	}); aerr != nil {
		return aerr
	}
	writeRules(w, p.str("Action"), made)
	return nil
}

// revokeSG names a rule by its id or by its contents. In the default VPC AWS
// answers a rule that is not there with success; in any other it is an error.
func (s *Server) revokeSG(w http.ResponseWriter, p params, egress bool) *apiError {
	incoming, aerr := s.readRules(p, egress)
	if aerr != nil {
		return aerr
	}
	ids := p.list("SecurityGroupRuleId", "")
	if aerr := s.changeRules(p.str("GroupId"), func(g *securityGroup, rules []groupRule) ([]groupRule, *apiError) {
		take := func(is func(groupRule) bool) bool {
			at := slices.IndexFunc(rules, is)
			if at >= 0 {
				rules = slices.Delete(rules, at, at+1)
			}
			return at >= 0
		}
		for _, id := range ids {
			if !take(func(r groupRule) bool { return r.RuleID == id && r.IsEgress == egress }) {
				return nil, noSuchRule(id)
			}
		}
		for _, r := range incoming {
			if !take(r.same) {
				return nil, errorf(400, "InvalidPermission.NotFound", "The specified rule does not exist in this security group.")
			}
		}
		return rules, nil
	}); aerr != nil {
		return aerr
	}
	writeRules(w, p.str("Action"), nil)
	return nil
}

func noSuchRule(id string) *apiError {
	return errorf(400, "InvalidSecurityGroupRuleId.NotFound", "The security group rule ID '%s' does not exist", id)
}

func (s *Server) allRules() []groupRule {
	var out []groupRule
	for _, g := range s.groups() {
		out = append(out, s.rulesOf(&g)...)
	}
	return out
}

func (s *Server) describeSGRules(w http.ResponseWriter, p params) *apiError {
	filters, ids := readFilters(p), p.list("SecurityGroupRuleId", "")
	found := map[string]bool{}
	out := []groupRule{}
	for _, r := range s.allRules() {
		if len(ids) > 0 && !slices.Contains(ids, r.RuleID) || !matches(&r, filters) {
			continue
		}
		found[r.RuleID] = true
		out = append(out, r)
	}
	for _, id := range ids {
		if !found[id] && len(filters) == 0 {
			return noSuchRule(id)
		}
	}
	writeRules(w, "DescribeSecurityGroupRules", out)
	return nil
}

// modifySGRules replaces rules by what is sent, and they keep their ids.
func (s *Server) modifySGRules(w http.ResponseWriter, p params) *apiError {
	if aerr := s.changeRules(p.str("GroupId"), func(g *securityGroup, rules []groupRule) ([]groupRule, *apiError) {
		for n := 1; ; n++ {
			at := fmt.Sprintf("SecurityGroupRule.%d.", n)
			id := p.str(at + "SecurityGroupRuleId")
			if id == "" {
				if n == 1 {
					return nil, errorf(400, "MissingParameter", "The request must contain the parameter SecurityGroupRules")
				}
				return rules, nil
			}
			i := slices.IndexFunc(rules, func(r groupRule) bool { return r.RuleID == id })
			if i < 0 {
				return nil, noSuchRule(id)
			}
			at += "SecurityGroupRule."
			r := groupRule{RuleID: id, IsEgress: rules[i].IsEgress, TagSet: rules[i].TagSet, IPProtocol: p.str(at + "IpProtocol"),
				FromPort: p.intOr(at+"FromPort", -1), ToPort: p.intOr(at+"ToPort", -1),
				CidrIpv4: p.str(at + "CidrIpv4"), CidrIpv6: p.str(at + "CidrIpv6"), Description: p.str(at + "Description")}
			sources := 0
			if ref := p.str(at + "ReferencedGroupId"); ref != "" {
				if s.group(ref) == nil {
					return nil, notFound(typeSG, ref)
				}
				r.Referenced = &referencedSG{GroupID: ref}
				sources++
			}
			for _, c := range []string{r.CidrIpv4, r.CidrIpv6} {
				if c != "" {
					sources++
				}
			}
			if sources != 1 {
				return nil, errorf(400, "InvalidParameterCombination", "A rule has exactly one source or destination")
			}
			if aerr := r.normal(); aerr != nil {
				return nil, aerr
			}
			for j, other := range rules {
				if j != i && r.same(other) {
					return nil, errorf(400, "InvalidPermission.Duplicate", "the specified rule already exists")
				}
			}
			rules[i] = r
		}
	}); aerr != nil {
		return aerr
	}
	writeRules(w, "ModifySecurityGroupRules", nil)
	return nil
}

// tagRule is CreateTags and DeleteTags on a rule, which is no resource of its
// own here.
func (s *Server) tagRule(id string, incoming []tag, add bool) *apiError {
	for _, r := range s.allRules() {
		if r.RuleID != id {
			continue
		}
		return s.changeRules(r.GroupID, func(g *securityGroup, rules []groupRule) ([]groupRule, *apiError) {
			for i := range rules {
				if rules[i].RuleID == id {
					rules[i].TagSet = mergeTags(rules[i].TagSet, incoming, add)
				}
			}
			return rules, nil
		})
	}
	return errorf(400, "InvalidID", "The ID %q does not exist", id)
}

// groupInUse refuses to delete a group that an instance is in or that another
// group's rule names.
func (s *Server) groupInUse(id string) *apiError {
	used := slices.ContainsFunc(list[instance](s, typeInstance), func(i instance) bool {
		return i.State.Name != stateTerminated && slices.ContainsFunc(i.Groups, func(g groupRef) bool { return g.GroupID == id })
	}) || slices.ContainsFunc(s.vpcFunctions(), func(fn lambdaFunction) bool {
		return slices.Contains(fn.VpcConfig.SecurityGroupIds, id)
	}) || slices.ContainsFunc(s.allRules(), func(r groupRule) bool {
		return r.GroupID != id && r.Referenced != nil && r.Referenced.GroupID == id
	})
	if used {
		return errorf(400, "DependencyViolation", "resource %s has a dependent object", id)
	}
	return nil
}
