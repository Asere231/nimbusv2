package gcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
)

// Which instances reach the internet.
//
// Google's rule (docs.cloud.google.com/nat/docs/overview and .../public-nat,
// read 2026-12-27): an instance with an external address uses that, and "an
// external IP address on an interface always takes precedence"; any other has
// to be on a subnet whose Cloud NAT, on a Cloud Router of the same network and
// region, translates its addresses. Only the first interface counts, because
// that is the one with the default route.
//
// The engine carries it out (internal/engines/cloudnet). Nimbus itself
// stays reachable either way, where Google asks for Private Google Access
// first: that is a divergence, and the alternative is an instance whose
// metadata and client libraries stop with nothing to say why.
//
// Not followed: routes (a network here has its default one whether or not a
// configuration deletes it), and a Private NAT, which goes to
// other networks and never to the internet.

func (s *Server) reachesInternet(link string) bool {
	res, err := s.store.Get(link)
	if err != nil {
		return false
	}
	if g := s.guestOf(res); g.public != "" {
		return true
	}
	_, ok := s.natOf(res)
	return ok
}

// natOf is the Cloud NAT that translates an instance's address, by a name of its
// own, and whether there is one.
func (s *Server) natOf(res *core.Resource) (found struct {
	nat
	key string
}, ok bool) {
	var inst struct {
		Zone string `json:"zone"`
		NICs []struct {
			Network    string `json:"network"`
			Subnetwork string `json:"subnetwork"`
		} `json:"networkInterfaces"`
	}
	if json.Unmarshal(res.Body, &inst) != nil || len(inst.NICs) == 0 {
		return found, false
	}
	return s.natFor(inst.NICs[0].Network, inst.NICs[0].Subnetwork, regionOfZone(inst.Zone))
}

// natServes says whether a Cloud NAT translates what has no external address on
// a subnetwork.
func (s *Server) natServes(network, subnetwork, region string) bool {
	_, ok := s.natFor(network, subnetwork, region)
	return ok
}

func (s *Server) natFor(network, subnetwork, region string) (found struct {
	nat
	key string
}, ok bool) {
	for _, r := range s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "gcp" && r.Type == TypeRouter && r.Location == region
	}) {
		var router struct {
			Network string `json:"network"`
			NATs    []nat  `json:"nats"`
		}
		if json.Unmarshal(r.Body, &router) != nil || !strings.EqualFold(s.linkFor(router.Network), s.linkFor(network)) {
			continue
		}
		if at := slices.IndexFunc(router.NATs, func(n nat) bool { return n.serves(s, subnetwork) }); at >= 0 {
			found.nat, found.key = router.NATs[at], fmt.Sprint(r.ID, "/nats/", at)
			return found, true
		}
	}
	return found, false
}

// natAddress is what an instance leaves as over its Cloud NAT: the first address
// that was reserved for that, or one that Google would have chosen.
func (s *Server) natAddress(link string) string {
	res, err := s.store.Get(link)
	if err != nil {
		return ""
	}
	n, ok := s.natOf(res)
	if !ok {
		return ""
	}
	if len(n.IPs) > 0 {
		var a addressed
		if res, err := s.store.Get(s.linkFor(n.IPs[0])); err == nil && json.Unmarshal(res.Body, &a) == nil {
			return a.Address
		}
	}
	return externalIPFor(n.key)
}

// checkNATs refuses a NAT that is to use an address nobody reserved: what is
// written in natIps is a link to one of the router's region.
func (s *Server) checkNATs(scope string, sent any) *apiError {
	raw, _ := json.Marshal(sent)
	var nats []nat
	_ = json.Unmarshal(raw, &nats)
	for _, n := range nats {
		for _, ip := range n.IPs {
			res, err := s.store.Get(s.linkFor(ip))
			var a addressed
			if err == nil {
				_ = json.Unmarshal(res.Body, &a)
			}
			if err != nil || res.Type != TypeAddress || a.AddressType != "EXTERNAL" || "regions/"+res.Location != scope {
				return badRequest("Invalid value for field 'nats[].natIps': '%s'. It is not an external address of the router's region.", ip)
			}
		}
	}
	return nil
}

const routeWait = 5 * time.Second

type nat struct {
	Type          string   `json:"type"`
	EndpointTypes []string `json:"endpointTypes"`
	Allocate      string   `json:"natIpAllocateOption"`
	IPs           []string `json:"natIps"`
	Ranges        string   `json:"sourceSubnetworkIpRangesToNat"`
	Subnetworks   []struct {
		Name   string   `json:"name"`
		Ranges []string `json:"sourceIpRangesToNat"`
	} `json:"subnetworks"`
}

// serves says whether a NAT translates the primary address of an instance on
// this subnetwork. The defaults are those of the routers reference.
func (n nat) serves(s *Server, subnetwork string) bool {
	if n.Type != "" && n.Type != "PUBLIC" {
		return false
	}
	if len(n.EndpointTypes) > 0 && !slices.Contains(n.EndpointTypes, "ENDPOINT_TYPE_VM") {
		return false // one for load balancers or web proxies
	}
	if n.Allocate == "MANUAL_ONLY" && len(n.IPs) == 0 {
		return false // "the Nat service fails for new VMs"
	}
	switch n.Ranges {
	case "ALL_SUBNETWORKS_ALL_IP_RANGES", "ALL_SUBNETWORKS_ALL_PRIMARY_IP_RANGES":
		return true
	case "LIST_OF_SUBNETWORKS":
		for _, sub := range n.Subnetworks {
			if subnetwork == "" || !strings.EqualFold(s.linkFor(sub.Name), s.linkFor(subnetwork)) {
				continue
			}
			if len(sub.Ranges) == 0 || slices.Contains(sub.Ranges, "ALL_IP_RANGES") || slices.Contains(sub.Ranges, "PRIMARY_IP_RANGE") {
				return true
			}
		}
	}
	return false
}

// reroute is the operation of a change that may have opened or closed the way
// out of running instances. Where it has, it is DONE once they are as the
// configuration says: a client that waits for its NAT finds it working. The
// answer is held for that while, as it is mostly half a second and the
// provider asks again only after ten.
func (s *Server) reroute(scope, opType, link string) *operation {
	if s.net.Stale()+s.k3s.StaleWays() == 0 {
		return s.newOperation(scope, opType, link)
	}
	op := s.newPendingOperation(scope, opType, link)
	done := make(chan struct{})
	s.background(func() {
		s.settleRoutes()
		s.operations.finish(op.SelfLink, nil)
		close(done)
	})
	select {
	case <-done:
		return s.operations.get(op.SelfLink)
	case <-time.After(routeWait):
		return op
	}
}

// settleRoutes reads what is wanted once the instances are its own, so of two
// changes the later one stands whichever is carried out last.
func (s *Server) settleRoutes() {
	ctx, cancel := context.WithTimeout(context.Background(), backgroundTimeout)
	defer cancel()
	s.net.Settle(ctx)
	s.k3s.SettleWays(ctx)
}

// fillAccessConfig sets what the server owns of an external address. The
// address is from 198.18.0.0/15, which is nobody's (RFC 2544), and derived, as
// a client keeps it: nothing on the internet answers for an instance here.
func fillAccessConfig(cfg map[string]any, link, nic string) {
	cfg["kind"] = "compute#accessConfig"
	cfg["type"] = orDefault(cfg["type"], "ONE_TO_ONE_NAT")
	cfg["name"] = orDefault(cfg["name"], "External NAT")
	cfg["networkTier"] = orDefault(cfg["networkTier"], "PREMIUM")
	if str(cfg["natIP"]) == "" {
		cfg["natIP"] = externalIPFor(link + "/" + nic)
	}
}

// changeAccessConfig is addAccessConfig and deleteAccessConfig: an external
// address given to an instance, or taken away, while it runs.
func (s *Server) changeAccessConfig(w http.ResponseWriter, r *http.Request, scope, name, verb string) string {
	q := r.URL.Query()
	var sent map[string]any
	unlock := func() {}
	if verb == "addAccessConfig" {
		if err := readJSON(r, &sent); err != nil {
			writeError(w, badRequest("reading the %s request: %v", verb, err))
			return "bad " + verb
		}
		r.Body = http.NoBody // read, and what is checked is what is stored
		exactNames(sent)
		s.addrMu.Lock()
		unlock = sync.OnceFunc(s.addrMu.Unlock)
		defer unlock()
		region := regionOfZone(strings.TrimPrefix(scope, "zones/"))
		if aerr := s.externalIP(str(sent["natIP"]), region, s.instanceLink(scope, name)); aerr != nil {
			writeError(w, aerr)
			return verb + ": " + aerr.Message
		}
	}
	return s.instanceWrite(w, r, scope, name, verb, &sent, func(body map[string]any) *apiError {
		defer unlock() // the store has its own lock until this is written
		nics, _ := body["networkInterfaces"].([]any)
		for _, n := range nics {
			nic, _ := n.(map[string]any)
			if nic == nil || str(nic["name"]) != q.Get("networkInterface") {
				continue
			}
			has, _ := nic["accessConfigs"].([]any)
			if verb == "addAccessConfig" {
				if len(has) > 0 {
					return badRequest("Instance %s already has an access config on %s, and an interface has one at most.", name, q.Get("networkInterface"))
				}
				if sent == nil {
					sent = map[string]any{}
				}
				fillAccessConfig(sent, s.instanceLink(scope, name), str(nic["name"]))
				nic["accessConfigs"] = []any{sent}
				return nil
			}
			for i, c := range has {
				if cfg, _ := c.(map[string]any); str(cfg["name"]) == q.Get("accessConfig") {
					nic["accessConfigs"] = slices.Delete(has, i, i+1)
					return nil
				}
			}
			return badRequest("Instance %s has no access config %q on %s.", name, q.Get("accessConfig"), q.Get("networkInterface"))
		}
		return badRequest("Instance %s has no network interface %q.", name, q.Get("networkInterface"))
	})
}
