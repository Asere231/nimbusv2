package gcp

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
)

// VPC Network Peering (docs.cloud.google.com/vpc/docs/vpc-peering, read
// 2026-12-28). A peering is a line in a network's own list and connects once the
// other network has one back; each then has the other's subnet routes, and there
// is no route to make. It is not passed on to a peer's peers, and a firewall
// rule's tags and service accounts are never about an instance of the other
// network, only its ranges are.
//
// Not followed: custom routes, which a peering exchanges when it says so, as
// Nimbus follows no route of a network's here.

type networkPeering struct {
	Name    string `json:"name"`
	Network string `json:"network"`
}

func peeringsIn(res *core.Resource) []networkPeering {
	var body struct {
		Peerings []networkPeering `json:"peerings"`
	}
	_ = json.Unmarshal(res.Body, &body)
	return body.Peerings
}

// peersOn says whether one network has a peering with the other, on its side.
func (s *Server) peersOn(network, other string) bool {
	res, err := s.store.Get(network)
	return err == nil && res.Type == TypeNetwork && slices.ContainsFunc(peeringsIn(res), func(p networkPeering) bool {
		return strings.EqualFold(s.linkFor(p.Network), other)
	})
}

func (s *Server) peered(a, b string) bool { return s.peersOn(a, b) && s.peersOn(b, a) }

// viewPeerings puts in each peering whether the other side has one: that is not
// this network's to keep.
func (s *Server) viewPeerings(link string, body map[string]any) {
	for _, one := range asList(body["peerings"]) {
		p := mapOf(one)
		if other := s.linkFor(str(p["network"])); s.peersOn(other, link) {
			p["state"], p["stateDetails"] = "ACTIVE", "[Connected]"
		} else {
			p["state"], p["stateDetails"] = "INACTIVE", "[Waiting for peer network to connect]"
		}
	}
}

func asList(v any) []any { l, _ := v.([]any); return l }

// changePeering is addPeering, updatePeering and removePeering.
func (s *Server) changePeering(w http.ResponseWriter, r *http.Request, name, verb string) string {
	link := s.globalLink("networks", name)
	fail := func(aerr *apiError) string { writeError(w, aerr); return verb + ": " + aerr.Message }
	if res, err := s.store.Get(link); err != nil || res.Type != TypeNetwork {
		return fail(notFound("The resource 'projects/%s/global/networks/%s' was not found", s.cfg.ProjectID, name))
	}
	var sent map[string]any
	if err := readJSON(r, &sent); err != nil {
		return fail(badRequest("%v", err))
	}
	exactNames(sent)
	want := mapOf(sent["networkPeering"])
	if len(want) == 0 && verb != "removePeering" { // the older form, with its fields beside each other
		want = map[string]any{"name": sent["name"], "network": sent["peerNetwork"], "autoCreateRoutes": true, "exchangeSubnetRoutes": true}
	}
	called := orDefault(want["name"], sent["name"])
	if str(called) == "" {
		return fail(badRequest("Required field 'networkPeering.name' not specified"))
	}
	other := s.linkFor(str(want["network"]))
	if verb == "addPeering" {
		switch {
		case other == "":
			return fail(badRequest("Required field 'networkPeering.network' not specified"))
		case strings.EqualFold(other, link):
			return fail(badRequest("Invalid value for field 'networkPeering.network': a network does not peer with itself."))
		case s.peersOn(link, other):
			return fail(badRequest("There is already a peering of this network with '%s'.", relativeName(other)))
		}
		if a, b, clash := s.rangesClash(link, other); clash && s.peersOn(other, link) {
			return fail(badRequest("An IP range in the peer network (%s) overlaps with an IP range in the local network (%s).", b, a))
		}
		want["network"] = other
		want["autoCreateRoutes"], want["exchangeSubnetRoutes"] = true, true // "will be deprecated soon", and always so
		want["stackType"] = orDefault(want["stackType"], "IPV4_ONLY")
		for _, k := range []string{"exportCustomRoutes", "importCustomRoutes", "importSubnetRoutesWithPublicIp"} {
			want[k] = orDefault(want[k], false)
		}
		want["exportSubnetRoutesWithPublicIp"] = orDefault(want["exportSubnetRoutesWithPublicIp"], true)
	}
	var aerr *apiError
	err := s.store.Update(link, func(doc map[string]any) error {
		have := asList(doc["peerings"])
		at := slices.IndexFunc(have, func(p any) bool { return str(mapOf(p)["name"]) == str(called) })
		switch {
		case verb == "addPeering" && at >= 0:
			aerr = badRequest("There is already a peering named '%s' on this network.", str(called))
		case verb != "addPeering" && at < 0:
			aerr = badRequest("There is no peering named '%s' on this network.", str(called))
		case verb == "addPeering":
			have = append(have, want)
		case verb == "removePeering":
			have = slices.Delete(have, at, at+1)
		default:
			for k, v := range want {
				if k != "name" && k != "network" && k != "state" && k != "stateDetails" {
					mapOf(have[at])[k] = v
				}
			}
		}
		if have == nil {
			have = []any{}
		}
		doc["peerings"] = have
		return nil
	})
	if err != nil {
		aerr = internalError(err)
	}
	if aerr != nil {
		return fail(aerr)
	}
	writeJSON(w, http.StatusOK, s.reroute("global", verb, link))
	return ""
}

func (s *Server) subnetworksOf(network string) []*core.Resource {
	return s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "gcp" && r.Type == TypeSubnetwork && slices.Contains(s.networkRefs(r), network)
	})
}

// rangesClash finds a subnetwork of each network with addresses of the other's.
func (s *Server) rangesClash(a, b string) (netip.Prefix, netip.Prefix, bool) {
	for _, x := range s.subnetworksOf(a) {
		for _, y := range s.subnetworksOf(b) {
			if p, q := s.rangeOf(x.ID), s.rangeOf(y.ID); p.IsValid() && q.IsValid() && p.Overlaps(q) {
				return p, q, true
			}
		}
	}
	return netip.Prefix{}, netip.Prefix{}, false
}
