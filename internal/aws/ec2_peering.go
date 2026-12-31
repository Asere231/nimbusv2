package aws

import (
	"encoding/xml"
	"net/http"
	"net/netip"
	"strings"
)

// VPC peering connections (vpc/latest/peering/vpc-peering-basics.html and the
// API reference, read 2026-12-28). One VPC asks, the other's owner accepts, and
// then nothing happens yet: each side needs a route to the other's range. A
// security group may name a group of the other side. It is never passed on: what
// is peered with my peer is not peered with me, nor are its gateways mine.
//
// Here both VPCs are of one account and region, as Nimbus has one region and a
// VPC of another account is not looked up. A deleted connection is gone at once,
// where AWS shows it as `deleted` for hours.

const typePeering = "AWS::EC2::VPCPeeringConnection"

type peeringOptions struct {
	DNS     bool `xml:"allowDnsResolutionFromRemoteVpc" json:"allowDnsResolutionFromRemoteVpc"`
	Classic bool `xml:"allowEgressFromLocalClassicLinkToRemoteVpc" json:"allowEgressFromLocalClassicLinkToRemoteVpc"`
	ToLocal bool `xml:"allowEgressFromLocalVpcToRemoteClassicLink" json:"allowEgressFromLocalVpcToRemoteClassicLink"`
}

type peeringVpc struct {
	CidrBlock string `xml:"cidrBlock,omitempty" json:"cidrBlock,omitempty"`
	Ranges    []struct {
		CidrBlock string `xml:"cidrBlock" json:"cidrBlock"`
	} `xml:"cidrBlockSet>item" json:"cidrBlockSet"`
	OwnerID string          `xml:"ownerId" json:"ownerId"`
	Options *peeringOptions `xml:"peeringOptions,omitempty" json:"peeringOptions,omitempty"`
	Region  string          `xml:"region" json:"region"`
	VpcID   string          `xml:"vpcId" json:"vpcId"`
}

type peering struct {
	ID         string     `xml:"vpcPeeringConnectionId" json:"vpcPeeringConnectionId"`
	Requester  peeringVpc `xml:"requesterVpcInfo" json:"requesterVpcInfo"`
	Accepter   peeringVpc `xml:"accepterVpcInfo" json:"accepterVpcInfo"`
	Expiration string     `xml:"expirationTime,omitempty" json:"expirationTime,omitempty"`
	Status     struct {
		Code    string `xml:"code" json:"code"`
		Message string `xml:"message" json:"message"`
	} `xml:"status" json:"status"`
	TagSet []tag `xml:"tagSet>item" json:"tagSet"`
}

func (c *peering) id() string      { return c.ID }
func (c *peering) tags() []tag     { return c.TagSet }
func (c *peering) setTags(t []tag) { c.TagSet = t }
func (c *peering) field(name string) ([]string, bool) {
	side, rest := c.Requester, strings.TrimPrefix(name, "requester-vpc-info.")
	if strings.HasPrefix(name, "accepter-vpc-info.") {
		side, rest = c.Accepter, strings.TrimPrefix(name, "accepter-vpc-info.")
	}
	switch {
	case name == "vpc-peering-connection-id":
		return []string{c.ID}, true
	case name == "status-code":
		return []string{c.Status.Code}, true
	case name == "status-message":
		return []string{c.Status.Message}, true
	case rest == name:
		return nil, false
	case rest == "vpc-id":
		return []string{side.VpcID}, true
	case rest == "cidr-block":
		return []string{side.CidrBlock}, true
	case rest == "owner-id":
		return []string{side.OwnerID}, true
	}
	return nil, false
}

func (c *peering) says(code, message string) { c.Status.Code, c.Status.Message = code, message }

// other is the VPC at the other end, or "" for a connection that is not active
// or not of this VPC.
func (c *peering) other(vpcID string) string {
	switch {
	case c.Status.Code != "active":
	case c.Requester.VpcID == vpcID:
		return c.Accepter.VpcID
	case c.Accepter.VpcID == vpcID:
		return c.Requester.VpcID
	}
	return ""
}

func (s *Server) savePeering(c *peering) *apiError {
	if err := s.save(c, typePeering, nameOf(c), c.Requester.VpcID); err != nil {
		return errorf(500, "InternalError", "storing the peering connection: %v", err)
	}
	return nil
}

func (s *Server) writePeering(w http.ResponseWriter, element string, c *peering) {
	writeXML(w, 200, struct {
		XMLName   xml.Name
		Xmlns     string   `xml:"xmlns,attr"`
		RequestID string   `xml:"requestId"`
		Peering   *peering `xml:"vpcPeeringConnection"`
	}{XMLName: xml.Name{Local: element}, Xmlns: namespaceFor("ec2"), RequestID: requestID(), Peering: c})
}

func (s *Server) createPeering(w http.ResponseWriter, p params) *apiError {
	mine, theirs := p.str("VpcId"), p.str("PeerVpcId")
	if mine == "" {
		return missing("VpcId")
	}
	if theirs == "" {
		return missing("PeerVpcId")
	}
	if owner := p.strOr("PeerOwnerId", s.cfg.AccountID); owner != s.cfg.AccountID {
		return errorf(400, "UnsupportedOperation", "Nimbus peers VPCs of one account only; PeerOwnerId is %s.", owner)
	}
	if region := p.strOr("PeerRegion", s.cfg.Region); region != s.cfg.Region {
		return errorf(400, "UnsupportedOperation", "Nimbus has one region, %s; PeerRegion is %s.", s.cfg.Region, region)
	}
	a, err := load(s, mine, &vpc{})
	if err != nil || a.VpcID == "" {
		return notFound(typeVPC, mine)
	}
	b, err := load(s, theirs, &vpc{})
	if err != nil || b.VpcID == "" {
		return notFound(typeVPC, theirs)
	}
	for _, c := range list[peering](s, typePeering) {
		if x, y := c.Requester.VpcID, c.Accepter.VpcID; c.Status.Code != "active" && c.Status.Code != "pending-acceptance" ||
			!(x == mine && y == theirs || x == theirs && y == mine) {
			continue
		}
		return errorf(400, "VpcPeeringConnectionAlreadyExists", "The VPCs %s and %s already have the peering connection %s.", mine, theirs, c.ID)
	}
	c := &peering{ID: newID("pcx"), Requester: s.peeringSide(a), Accepter: s.peeringSide(b),
		TagSet: readTagSpecifications(p, "vpc-peering-connection")}
	c.says("pending-acceptance", "Pending Acceptance by "+s.cfg.AccountID)
	x, xerr := netip.ParsePrefix(a.CidrBlock)
	y, yerr := netip.ParsePrefix(b.CidrBlock)
	if mine == theirs || xerr != nil || yerr != nil || x.Overlaps(y) {
		c.says("failed", "Failed due to incorrect VPC-ID, Account ID, or overlapping CIDR range")
	}
	if aerr := s.savePeering(c); aerr != nil {
		return aerr
	}
	s.writePeering(w, "CreateVpcPeeringConnectionResponse", c)
	return nil
}

func (s *Server) peeringSide(v *vpc) peeringVpc {
	side := peeringVpc{CidrBlock: v.CidrBlock, OwnerID: s.cfg.AccountID, Region: s.cfg.Region, VpcID: v.VpcID, Options: &peeringOptions{}}
	side.Ranges = append(side.Ranges, struct {
		CidrBlock string `xml:"cidrBlock" json:"cidrBlock"`
	}{v.CidrBlock})
	return side
}

func (s *Server) findPeering(p params) (*peering, *apiError) {
	id := p.str("VpcPeeringConnectionId")
	if id == "" {
		return nil, missing("VpcPeeringConnectionId")
	}
	c, err := load(s, id, &peering{})
	if err != nil || c.ID == "" {
		return nil, notFound(typePeering, id)
	}
	return c, nil
}

// answerPeering is the accepter's: yes or no.
func (s *Server) answerPeering(w http.ResponseWriter, p params, accept bool) *apiError {
	c, aerr := s.findPeering(p)
	if aerr != nil {
		return aerr
	}
	if c.Status.Code != "pending-acceptance" && !(accept && c.Status.Code == "active") {
		return errorf(400, "InvalidStateTransition", "Invalid state transition for %s, attempted to transition from %s", c.ID, c.Status.Code)
	}
	if accept {
		c.says("active", "Active")
	} else {
		c.says("rejected", "Rejected by "+s.cfg.AccountID)
	}
	if aerr := s.savePeering(c); aerr != nil {
		return aerr
	}
	if accept {
		s.tidyNetwork()
		s.writePeering(w, "AcceptVpcPeeringConnectionResponse", c)
	} else {
		writeEmpty(w, "RejectVpcPeeringConnectionResponse")
	}
	return nil
}

func (s *Server) describePeerings(w http.ResponseWriter, p params) *apiError {
	fs, wanted := readFilters(p), p.list("VpcPeeringConnectionId", "")
	out, have := []peering{}, map[string]bool{}
	for _, c := range list[peering](s, typePeering) {
		have[c.ID] = true
		if (len(wanted) == 0 || contains(wanted, c.ID)) && matches(&c, fs) {
			out = append(out, c)
		}
	}
	for _, id := range wanted {
		if !have[id] {
			return notFound(typePeering, id)
		}
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name  `xml:"DescribeVpcPeeringConnectionsResponse"`
		Xmlns     string    `xml:"xmlns,attr"`
		RequestID string    `xml:"requestId"`
		Set       []peering `xml:"vpcPeeringConnectionSet>item"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Set: out})
	return nil
}

// modifyPeering keeps the options, which are about names: whether a public one
// of the other side means its private address. No instance has a public name here.
func (s *Server) modifyPeering(w http.ResponseWriter, p params) *apiError {
	c, aerr := s.findPeering(p)
	if aerr != nil {
		return aerr
	}
	if c.Status.Code != "active" {
		return errorf(400, "OperationNotPermitted", "Peering pcx options can be added only to active peerings; %s is %s.", c.ID, c.Status.Code)
	}
	type answer struct {
		DNS bool `xml:"allowDnsResolutionFromRemoteVpc"`
	}
	set := func(name string, side *peeringVpc) *answer {
		said := p.str(name + ".AllowDnsResolutionFromRemoteVpc")
		if said == "" {
			return nil
		}
		side.Options = &peeringOptions{DNS: strings.EqualFold(said, "true")}
		return &answer{side.Options.DNS}
	}
	accepter, requester := set("AccepterPeeringConnectionOptions", &c.Accepter), set("RequesterPeeringConnectionOptions", &c.Requester)
	if aerr := s.savePeering(c); aerr != nil {
		return aerr
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name `xml:"ModifyVpcPeeringConnectionOptionsResponse"`
		Xmlns     string   `xml:"xmlns,attr"`
		RequestID string   `xml:"requestId"`
		Accepter  *answer  `xml:"accepterPeeringConnectionOptions,omitempty"`
		Requester *answer  `xml:"requesterPeeringConnectionOptions,omitempty"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Accepter: accepter, Requester: requester})
	return nil
}

// peeringsOf are a VPC's active connections, by their ids, with the VPC at the
// other end of each.
func (s *Server) peeringsOf(vpcID string) map[string]string {
	out := map[string]string{}
	for _, c := range list[peering](s, typePeering) {
		if to := c.other(vpcID); to != "" {
			out[c.ID] = to
		}
	}
	return out
}

// routeFor is the most specific route of a subnet's table for an address.
func (s *Server) routeFor(subnetID, vpcID, ip string) *route {
	t := s.routeTableOf(subnetID, vpcID)
	a, err := netip.ParseAddr(ip)
	if t == nil || err != nil {
		return nil
	}
	var best *route
	bits := -1
	for i, r := range t.RouteSet {
		if to, err := netip.ParsePrefix(r.DestinationCidrBlock); err == nil && to.Contains(a) && to.Bits() > bits {
			best, bits = &t.RouteSet[i], to.Bits()
		}
	}
	return best
}

// acrossPeerings are those of other VPCs that something in this subnet reaches,
// and that reach it: both tables have to have the route, or there is no answer.
func (s *Server) acrossPeerings(vpcID, subnetID, ip string) []vpcMember {
	var out []vpcMember
	for id, other := range s.peeringsOf(vpcID) {
		for _, m := range s.membersOf(other) {
			there, back := s.routeFor(subnetID, vpcID, m.ip), s.routeFor(m.subnet, other, ip)
			if there != nil && back != nil && there.PeeringID == id && back.PeeringID == id {
				out = append(out, m)
			}
		}
	}
	return out
}
