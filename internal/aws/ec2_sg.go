package aws

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
)

// Security groups, tags, and the two account-level reads the provider makes
// before it does anything else.

type ipRange struct {
	CidrIP      string `xml:"cidrIp" json:"cidrIp"`
	Description string `xml:"description,omitempty" json:"description,omitempty"`
	keptRule
}

type ipv6Range struct {
	CidrIpv6    string `xml:"cidrIpv6" json:"cidrIpv6"`
	Description string `xml:"description,omitempty" json:"description,omitempty"`
	keptRule
}

type userIDGroupPair struct {
	GroupID     string `xml:"groupId" json:"groupId"`
	UserID      string `xml:"userId,omitempty" json:"userId,omitempty"`
	Description string `xml:"description,omitempty" json:"description,omitempty"`
	keptRule
}

// ipPermission is one rule. The same shape serves ingress and egress.
type ipPermission struct {
	IPProtocol string            `xml:"ipProtocol" json:"ipProtocol"`
	FromPort   *int              `xml:"fromPort,omitempty" json:"fromPort,omitempty"`
	ToPort     *int              `xml:"toPort,omitempty" json:"toPort,omitempty"`
	IPRanges   []ipRange         `xml:"ipRanges>item,omitempty" json:"ipRanges,omitempty"`
	Ipv6Ranges []ipv6Range       `xml:"ipv6Ranges>item,omitempty" json:"ipv6Ranges,omitempty"`
	Groups     []userIDGroupPair `xml:"groups>item,omitempty" json:"groups,omitempty"`
}

type securityGroup struct {
	GroupID             string         `xml:"groupId" json:"groupId"`
	GroupName           string         `xml:"groupName" json:"groupName"`
	GroupDescription    string         `xml:"groupDescription" json:"groupDescription"`
	VpcID               string         `xml:"vpcId" json:"vpcId"`
	OwnerID             string         `xml:"ownerId" json:"ownerId"`
	IPPermissions       []ipPermission `xml:"ipPermissions>item" json:"ipPermissions"`
	IPPermissionsEgress []ipPermission `xml:"ipPermissionsEgress>item" json:"ipPermissionsEgress"`
	TagSet              []tag          `xml:"tagSet>item" json:"tagSet"`
}

func (g *securityGroup) id() string      { return g.GroupID }
func (g *securityGroup) tags() []tag     { return g.TagSet }
func (g *securityGroup) setTags(t []tag) { g.TagSet = t }
func (g *securityGroup) field(name string) ([]string, bool) {
	switch name {
	case "group-id":
		return []string{g.GroupID}, true
	case "group-name":
		return []string{g.GroupName}, true
	case "vpc-id":
		return []string{g.VpcID}, true
	case "description":
		return []string{g.GroupDescription}, true
	case "owner-id":
		return []string{g.OwnerID}, true
	}
	return nil, false
}

type createSGResponse struct {
	XMLName   xml.Name `xml:"CreateSecurityGroupResponse"`
	Xmlns     string   `xml:"xmlns,attr"`
	RequestID string   `xml:"requestId"`
	GroupID   string   `xml:"groupId"`
	TagSet    []tag    `xml:"tagSet>item,omitempty"`
}

func (s *Server) createSecurityGroup(w http.ResponseWriter, p params) *apiError {
	name := p.str("GroupName")
	if name == "" {
		return errorf(400, "MissingParameter", "the request must contain the parameter GroupName")
	}
	vpcID := p.str("VpcId")
	if vpcID != "" {
		if _, err := load(s, vpcID, &vpc{}); err != nil {
			return notFound(typeVPC, vpcID)
		}
	}
	if name == defaultGroupName {
		return errorf(400, "InvalidParameterValue", "Cannot use reserved security group name: %s", name)
	}
	for _, g := range list[securityGroup](s, typeSG) {
		if g.GroupName == name && g.VpcID == vpcID {
			return errorf(400, "InvalidGroup.Duplicate", "The security group '%s' already exists for VPC '%s'", name, vpcID)
		}
	}
	g := &securityGroup{
		GroupID:          newID("sg"),
		GroupName:        name,
		GroupDescription: p.strOr("GroupDescription", "Managed by Nimbus"),
		VpcID:            vpcID,
		OwnerID:          s.cfg.AccountID,
		IPPermissions:    []ipPermission{},
		// AWS gives every new group an allow-all IPv4 egress rule, and the
		// provider deletes it when the config declares its own. A group
		// created without it shows a permanent diff.
		//
		// There is deliberately no ::/0 rule beside it. AWS only adds one
		// in an IPv6-enabled VPC, and the provider tries to revoke it
		// regardless -- so an apply against a v4-only VPC logs one
		// InvalidPermission.NotFound and carries on, here exactly as
		// against real AWS. The red line in the activity feed is accurate,
		// not a gap.
		IPPermissionsEgress: []ipPermission{{
			IPProtocol: "-1",
			IPRanges:   []ipRange{{CidrIP: "0.0.0.0/0", keptRule: keptRule{RuleID: newID("sgr")}}},
		}},
		TagSet: readTagSpecifications(p, "security-group"),
	}
	parent := vpcID
	if parent == "" {
		parent = s.accountARN()
	}
	if err := s.save(g, typeSG, nameOf(g), parent); err != nil {
		return errorf(500, "InternalError", "storing the security group: %v", err)
	}
	writeXML(w, 200, createSGResponse{
		Xmlns: namespaceFor("ec2"), RequestID: requestID(), GroupID: g.GroupID, TagSet: g.TagSet,
	})
	return nil
}

type describeSGsResponse struct {
	XMLName          xml.Name        `xml:"DescribeSecurityGroupsResponse"`
	Xmlns            string          `xml:"xmlns,attr"`
	RequestID        string          `xml:"requestId"`
	SecurityGroupSet []securityGroup `xml:"securityGroupInfo>item"`
}

func (s *Server) describeSecurityGroups(w http.ResponseWriter, p params) *apiError {
	fs := readFilters(p)
	wanted := append(p.list("GroupId", ""), p.list("SecurityGroupId", "")...)
	names := p.list("GroupName", "")
	out := []securityGroup{}
	for _, g := range s.groups() {
		g := g
		if len(wanted) > 0 && !contains(wanted, g.GroupID) {
			continue
		}
		if len(names) > 0 && !contains(names, g.GroupName) {
			continue
		}
		if !matches(&g, fs) {
			continue
		}
		out = append(out, g)
	}
	if len(wanted) > 0 && len(out) == 0 {
		return notFound(typeSG, wanted[0])
	}
	writeXML(w, 200, describeSGsResponse{Xmlns: namespaceFor("ec2"), RequestID: requestID(), SecurityGroupSet: out})
	return nil
}

// readPermissions pulls IpPermissions.N out of a request. A rule's ranges
// are nested one level deeper again: IpPermissions.1.IpRanges.1.CidrIp.
func readPermissions(p params) []ipPermission {
	var out []ipPermission
	for i := 1; ; i++ {
		prefix := fmt.Sprintf("IpPermissions.%d", i)
		proto := p.str(prefix + ".IpProtocol")
		if proto == "" {
			return out
		}
		perm := ipPermission{IPProtocol: proto}
		if v := p.str(prefix + ".FromPort"); v != "" {
			n := p.intOr(prefix+".FromPort", 0)
			perm.FromPort = &n
		}
		if v := p.str(prefix + ".ToPort"); v != "" {
			n := p.intOr(prefix+".ToPort", 0)
			perm.ToPort = &n
		}
		for j := 1; ; j++ {
			cidr := p.str(fmt.Sprintf("%s.IpRanges.%d.CidrIp", prefix, j))
			if cidr == "" {
				break
			}
			perm.IPRanges = append(perm.IPRanges, ipRange{
				CidrIP:      cidr,
				Description: p.str(fmt.Sprintf("%s.IpRanges.%d.Description", prefix, j)),
			})
		}
		for j := 1; ; j++ {
			cidr := p.str(fmt.Sprintf("%s.Ipv6Ranges.%d.CidrIpv6", prefix, j))
			if cidr == "" {
				break
			}
			perm.Ipv6Ranges = append(perm.Ipv6Ranges, ipv6Range{
				CidrIpv6:    cidr,
				Description: p.str(fmt.Sprintf("%s.Ipv6Ranges.%d.Description", prefix, j)),
			})
		}
		for j := 1; ; j++ {
			gid := p.str(fmt.Sprintf("%s.Groups.%d.GroupId", prefix, j))
			if gid == "" {
				break
			}
			perm.Groups = append(perm.Groups, userIDGroupPair{GroupID: gid, UserID: p.str(fmt.Sprintf("%s.Groups.%d.UserId", prefix, j))})
		}
		out = append(out, perm)
	}
}

// --- tags -----------------------------------------------------------------

// createTags applies to any resource the store holds, whatever kind, which
// is why it decodes into a bag rather than a type: the only fields it needs
// are the tags.
func (s *Server) createTags(w http.ResponseWriter, p params, add bool) *apiError {
	ids := p.list("ResourceId", "")
	incoming := readEC2Tags(p)
	for _, id := range ids {
		if strings.HasPrefix(id, "sgr-") {
			if aerr := s.tagRule(id, incoming, add); aerr != nil {
				return aerr
			}
			continue
		}
		s.keepDefaultNACL(id)
		s.keepMainTable(id)
		if strings.HasPrefix(id, "sg-") {
			s.group(id)
		}
		res, err := s.store.Get(id)
		// The store holds other services' resources too, and finds an id in any
		// casing. EC2 does neither, and nor did what was authorized.
		if err != nil || res.ID != id || !strings.HasPrefix(res.Type, "AWS::EC2::") {
			return errorf(400, "InvalidID", "The ID %q does not exist", id)
		}
		// store.Update keeps this atomic against anything else writing the
		// same resource -- see the comment on core.Store.Update.
		err = s.store.Update(id, func(body map[string]any) error {
			current := decodeTags(body["tagSet"])
			merged := mergeTags(current, incoming, add)
			body["tagSet"] = encodeTags(merged)
			return nil
		})
		if err != nil {
			return errorf(500, "InternalError", "tagging %s: %v", id, err)
		}
		// The card's label follows the Name tag, so the graph has to be
		// told as well as the body.
		if fresh, err := s.store.Get(id); err == nil {
			merged := decodeTags(bodyField(fresh.Body, "tagSet"))
			name := res.Name
			for _, t := range merged {
				if t.Key == "Name" && t.Value != "" {
					name = t.Value
				}
			}
			if name != fresh.Name {
				fresh.Name = name
				s.store.Put(fresh)
			}
		}
	}
	if add {
		writeEmpty(w, "CreateTagsResponse")
	} else {
		writeEmpty(w, "DeleteTagsResponse")
	}
	return nil
}

type describeTagsResponse struct {
	XMLName   xml.Name `xml:"DescribeTagsResponse"`
	Xmlns     string   `xml:"xmlns,attr"`
	RequestID string   `xml:"requestId"`
	TagSet    []struct {
		ResourceID   string `xml:"resourceId"`
		ResourceType string `xml:"resourceType"`
		Key          string `xml:"key"`
		Value        string `xml:"value"`
	} `xml:"tagSet>item"`
}

// describeTags HONOURS its filters, and it is the exception to the rule
// that an unknown filter is ignored.
//
// That rule holds because returning too much is something a client narrows
// itself. But the provider uses a filtered DescribeTags as a question with
// an expected cardinality -- "what is this instance's
// aws:ec2launchtemplate:id tag?" -- and more than one answer is an error it
// reports rather than something it filters:
//
//	reading EC2 Instance (i-0372...) launch template ID tag:
//	too many results: wanted 1, got 2
//
// Measured against aws provider 5.100.0, and only once instances existed:
// before that nothing asked DescribeTags a question like this, so answering
// with every tag in the store was harmless. The two it got back were a
// VPC's Name and an instance's Name.
func (s *Server) describeTags(w http.ResponseWriter, p params) *apiError {
	fs := readFilters(p)
	doc := describeTagsResponse{Xmlns: namespaceFor("ec2"), RequestID: requestID()}
	add := func(id, kind string, tags []tag) {
		for _, t := range tags {
			if !tagMatchesFilters(id, kind, t, fs) {
				continue
			}
			doc.TagSet = append(doc.TagSet, struct {
				ResourceID   string `xml:"resourceId"`
				ResourceType string `xml:"resourceType"`
				Key          string `xml:"key"`
				Value        string `xml:"value"`
			}{id, kind, t.Key, t.Value})
		}
	}
	for _, res := range s.store.List(func(r *core.Resource) bool { return r.Cloud == "aws" }) {
		add(res.ID, ec2TypeName(res.Type), decodeTags(bodyField(res.Body, "tagSet")))
	}
	for _, r := range s.allRules() {
		add(r.RuleID, "security-group-rule", r.TagSet)
	}
	writeXML(w, 200, doc)
	return nil
}

// tagMatchesFilters applies DescribeTags's own four filter names. An
// unknown one is still ignored -- the general rule is only wrong where a
// count is the answer, and these are the names that carry one.
func tagMatchesFilters(resourceID, resourceType string, t tag, fs []filter) bool {
	for _, f := range fs {
		var have string
		switch f.Name {
		case "resource-id":
			have = resourceID
		case "resource-type":
			have = resourceType
		case "key":
			have = t.Key
		case "value":
			have = t.Value
		default:
			continue
		}
		if !contains(f.Values, have) {
			return false
		}
	}
	return true
}

// ec2TypeName is what DescribeTags calls a kind: lower-case and hyphenated,
// not the CloudFormation name the store uses.
func ec2TypeName(typ string) string {
	switch typ {
	case typeVPC:
		return "vpc"
	case typeSubnet:
		return "subnet"
	case typeIGW:
		return "internet-gateway"
	case typeRouteTbl:
		return "route-table"
	case typeSG:
		return "security-group"
	case typeNAT:
		return "natgateway"
	case typeInstance:
		return "instance"
	case typeKeyPair:
		return "key-pair"
	case typeEIP:
		return "elastic-ip"
	case typeNACL:
		return "network-acl"
	case typePeering:
		return "vpc-peering-connection"
	case typeVolume:
		return "volume"
	case typeVPNGateway:
		return "vpn-gateway"
	case typeCustomerGateway:
		return "customer-gateway"
	case typeVPNConnection:
		return "vpn-connection"
	}
	return "resource"
}

// --- the two reads the provider makes before anything else ----------------

type describeAZsResponse struct {
	XMLName   xml.Name `xml:"DescribeAvailabilityZonesResponse"`
	Xmlns     string   `xml:"xmlns,attr"`
	RequestID string   `xml:"requestId"`
	AZSet     []struct {
		ZoneName   string `xml:"zoneName"`
		ZoneID     string `xml:"zoneId"`
		ZoneState  string `xml:"zoneState"`
		RegionName string `xml:"regionName"`
		ZoneType   string `xml:"zoneType"`
	} `xml:"availabilityZoneInfo>item"`
}

func (s *Server) describeAZs(w http.ResponseWriter, p params) *apiError {
	doc := describeAZsResponse{Xmlns: namespaceFor("ec2"), RequestID: requestID()}
	for i, suffix := range []string{"a", "b", "c"} {
		doc.AZSet = append(doc.AZSet, struct {
			ZoneName   string `xml:"zoneName"`
			ZoneID     string `xml:"zoneId"`
			ZoneState  string `xml:"zoneState"`
			RegionName string `xml:"regionName"`
			ZoneType   string `xml:"zoneType"`
		}{
			ZoneName:   s.cfg.Region + suffix,
			ZoneID:     fmt.Sprintf("use1-az%d", i+1),
			ZoneState:  "available",
			RegionName: s.cfg.Region,
			ZoneType:   "availability-zone",
		})
	}
	writeXML(w, 200, doc)
	return nil
}

type describeAccountAttributesResponse struct {
	XMLName      xml.Name           `xml:"DescribeAccountAttributesResponse"`
	Xmlns        string             `xml:"xmlns,attr"`
	RequestID    string             `xml:"requestId"`
	AttributeSet []accountAttribute `xml:"accountAttributeSet>item"`
}

type accountAttribute struct {
	AttributeName   string `xml:"attributeName"`
	AttributeValues []struct {
		AttributeValue string `xml:"attributeValue"`
	} `xml:"attributeValueSet>item"`
}

func attr(name string, values ...string) accountAttribute {
	a := accountAttribute{AttributeName: name}
	for _, v := range values {
		a.AttributeValues = append(a.AttributeValues, struct {
			AttributeValue string `xml:"attributeValue"`
		}{v})
	}
	return a
}

func (s *Server) describeAccountAttributes(w http.ResponseWriter, p params) *apiError {
	writeXML(w, 200, describeAccountAttributesResponse{
		Xmlns:     namespaceFor("ec2"),
		RequestID: requestID(),
		AttributeSet: []accountAttribute{
			// Only VPC: EC2-Classic has been gone for years and a provider
			// that sees "EC2" in here takes a different, older code path.
			attr("supported-platforms", "VPC"),
			attr("default-vpc", "none"),
			attr("max-instances", "20"),
			attr("vpc-max-security-groups-per-interface", "5"),
			attr("max-elastic-ips", "5"),
			attr("vpc-max-elastic-ips", "5"),
		},
	})
	return nil
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

// --- the reads that exist only so a describe does not fail ---------------
//
// The provider asks about network interfaces while working out whether a
// subnet can be deleted. Nimbus models none, and an empty set is the
// truthful answer. Answering an error instead fails the apply over something
// nobody asked for.

type describeNetworkInterfacesResponse struct {
	XMLName             xml.Name   `xml:"DescribeNetworkInterfacesResponse"`
	Xmlns               string     `xml:"xmlns,attr"`
	RequestID           string     `xml:"requestId"`
	NetworkInterfaceSet []struct{} `xml:"networkInterfaceSet>item,omitempty"`
}

func (s *Server) describeNetworkInterfaces(w http.ResponseWriter, p params) *apiError {
	writeXML(w, 200, describeNetworkInterfacesResponse{Xmlns: namespaceFor("ec2"), RequestID: requestID()})
	return nil
}
