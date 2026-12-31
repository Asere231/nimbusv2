package aws

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/Asere231/nimbusv2/internal/core"
)

// deleteNetworkPart is DeleteSubnet and DeleteVpc, which AWS refuses while
// something is in it: "You must terminate all running instances in the subnet
// before you can delete the subnet" (DeleteSubnet), "you must detach or delete
// all gateways and resources that are associated with the VPC" (DeleteVpc; both
// API reference pages read 2026-12-28).
//
// The store's cascade follows how a resource is drawn, and an instance is drawn
// in its subnet: without this its record went and its container stayed.
func (s *Server) deleteNetworkPart(w http.ResponseWriter, p params, idParam, typ, word, element string) *apiError {
	id := p.str(idParam)
	if id == "" {
		return errorf(400, "MissingParameter", "the request must contain the parameter %s", idParam)
	}
	if res, err := s.store.Get(id); err != nil || res.Type != typ {
		return notFound(typ, id)
	}
	inUse := errors.New("in use")
	_, err := s.store.DeleteIf(id, func(all []*core.Resource) error {
		if slices.ContainsFunc(all, func(r *core.Resource) bool { return r.Cloud == "aws" && usesNetwork(r, id, typ) }) {
			return inUse
		}
		return nil
	})
	switch {
	case errors.Is(err, inUse):
		return errorf(400, "DependencyViolation", "The %s '%s' has dependencies and cannot be deleted.", word, id)
	case err != nil:
		return notFound(typ, id)
	}
	s.tidyNetwork()
	writeEmpty(w, element)
	return nil
}

// usesNetwork says whether r keeps a subnet or a VPC from being deleted. What a
// VPC comes with -- its main route table, its default ACL and group -- does not.
func usesNetwork(r *core.Resource, id, typ string) bool {
	in := func(subnetID, vpcID string) bool {
		return typ == typeSubnet && subnetID == id || typ == typeVPC && vpcID == id
	}
	read := func(into any) bool { return json.Unmarshal(r.Body, into) == nil }
	switch r.Type {
	case typeInstance:
		var i instance
		return read(&i) && i.State.Name != stateTerminated && in(i.SubnetID, i.VpcID)
	case typeNAT:
		var n natGateway
		return read(&n) && n.State != "deleted" && n.State != "failed" && in(n.SubnetID, n.VpcID)
	case typeLambdaFunction, typeLambdaVersion:
		var fn lambdaFunction
		return read(&fn) && fn.VpcConfig != nil && (in("", fn.VpcConfig.VpcId) || typ == typeSubnet && slices.Contains(fn.VpcConfig.SubnetIds, id))
	case typeEKSCluster:
		var c eksCluster
		return read(&c) && typ == typeSubnet && slices.Contains(c.ResourcesVpcConfig.SubnetIds, id)
	case typeSubnet:
		var n subnet
		return read(&n) && in("", n.VpcID)
	case typeSG:
		var g securityGroup
		return read(&g) && !g.isDefault() && in("", g.VpcID)
	case typeNACL:
		var a networkACL
		return read(&a) && !a.IsDefault && in("", a.VpcID)
	case typeIGW:
		var g internetGateway
		return read(&g) && slices.ContainsFunc(g.AttachmentSet, func(a igwAttachment) bool { return in("", a.VpcID) })
	case typeVPNGateway:
		var g vpnGateway
		return read(&g) && g.vpc() != "" && in("", g.vpc())
	case typeRouteTbl:
		var t routeTable
		return read(&t) && in("", t.VpcID) && !slices.ContainsFunc(t.AssociationSet, func(a routeAssociation) bool { return a.Main })
	}
	return false
}
