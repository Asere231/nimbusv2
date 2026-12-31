package aws

import (
	"encoding/xml"
	"net/http"
	"slices"
	"strings"
)

// A VPC's main route table. "Your VPC has an implicit router ... when you create a
// VPC, it automatically has a main route table", and a subnet that is associated
// with none uses it (VPC_Route_Tables, read 2026-12-28). Like the default network
// ACL it is worked out from the VPC, and stored once somebody uses it by name.

func mainTableID(vpcID string) string { return "rtb-0" + stableID(vpcID+"/main-route-table", 16) }

func isMain(a routeAssociation) bool { return a.Main }

// routeTables is every route table, each VPC's main one among them.
func (s *Server) routeTables() []routeTable {
	all := list[routeTable](s, typeRouteTbl)
	has := map[string]bool{}
	for _, t := range all {
		has[t.VpcID] = has[t.VpcID] || slices.ContainsFunc(t.AssociationSet, isMain)
	}
	for _, v := range list[vpc](s, typeVPC) {
		if has[v.VpcID] {
			continue
		}
		a := routeAssociation{RouteTableAssociationID: "rtbassoc-0" + stableID(v.VpcID+"/main-route-table", 16), RouteTableID: mainTableID(v.VpcID), Main: true}
		a.AssociationState.State = "associated"
		all = append(all, routeTable{RouteTableID: a.RouteTableID, VpcID: v.VpcID, OwnerID: s.cfg.AccountID, TagSet: []tag{}, AssociationSet: []routeAssociation{a},
			RouteSet: []route{{DestinationCidrBlock: v.CidrBlock, GatewayID: "local", State: "active", Origin: "CreateRouteTable"}}})
	}
	for i := range all {
		all[i] = s.withPropagated(all[i])
	}
	return all
}

func (s *Server) findRouteTable(id string) *routeTable {
	all := s.routeTables()
	if i := slices.IndexFunc(all, func(t routeTable) bool { return t.RouteTableID == id }); i >= 0 {
		return &all[i]
	}
	return nil
}

func (s *Server) saveRouteTable(t *routeTable) *apiError {
	if err := s.save(t, typeRouteTbl, nameOf(t), t.VpcID); err != nil {
		return errorf(500, "InternalError", "storing the route table: %v", err)
	}
	return nil
}

// keepMainTable stores a main route table that somebody is about to tag.
func (s *Server) keepMainTable(id string) {
	if strings.HasPrefix(id, "rtb-") && !s.store.Exists(id) {
		if t := s.findRouteTable(id); t != nil {
			_ = s.saveRouteTable(t)
		}
	}
}

func (s *Server) routeTableInUse(id string) *apiError {
	if t := s.findRouteTable(id); t != nil && len(t.AssociationSet) > 0 {
		return errorf(400, "DependencyViolation", "The routeTable '%s' has dependencies and cannot be deleted.", id)
	}
	return nil
}

type replaceRouteTableAssociationResponse struct {
	XMLName          xml.Name `xml:"ReplaceRouteTableAssociationResponse"`
	Xmlns            string   `xml:"xmlns,attr"`
	RequestID        string   `xml:"requestId"`
	NewAssociationID string   `xml:"newAssociationId"`
	AssociationState struct {
		State string `xml:"state"`
	} `xml:"associationState"`
}

// replaceRouteTableAssociation gives a subnet another route table, or a VPC
// another main one.
func (s *Server) replaceRouteTableAssociation(w http.ResponseWriter, p params) *apiError {
	want, all := p.str("AssociationId"), s.routeTables()
	at := -1
	from := slices.IndexFunc(all, func(t routeTable) bool {
		at = slices.IndexFunc(t.AssociationSet, func(a routeAssociation) bool { return a.RouteTableAssociationID == want })
		return at >= 0
	})
	if from < 0 {
		return errorf(400, "InvalidAssociationID.NotFound", "The association ID %q does not exist", want)
	}
	to := slices.IndexFunc(all, func(t routeTable) bool { return t.RouteTableID == p.str("RouteTableId") })
	if to < 0 {
		return notFound(typeRouteTbl, p.str("RouteTableId"))
	}
	if all[to].VpcID != all[from].VpcID {
		return errorf(400, "InvalidParameterValue", "route table %s and the association %s belong to different networks", all[to].RouteTableID, want)
	}
	a := all[from].AssociationSet[at]
	a.RouteTableAssociationID, a.RouteTableID = "rtbassoc-0"+hexID(16), all[to].RouteTableID
	all[from].AssociationSet = slices.Delete(all[from].AssociationSet, at, at+1)
	all[to].AssociationSet = append(all[to].AssociationSet, a)
	// The new one first: a VPC with no main table in between would get another.
	for _, t := range []*routeTable{&all[to], &all[from]} {
		if aerr := s.saveRouteTable(t); aerr != nil {
			return aerr
		}
	}
	s.tidyNetwork()
	doc := replaceRouteTableAssociationResponse{Xmlns: namespaceFor("ec2"), RequestID: requestID(), NewAssociationID: a.RouteTableAssociationID}
	doc.AssociationState.State = "associated"
	writeXML(w, 200, doc)
	return nil
}
