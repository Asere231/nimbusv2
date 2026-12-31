package aws

import (
	"context"
	"log"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/vpn"
)

// What runs behind a VPN connection: an end for each of its tunnels, while its gateway is
// attached to a VPC (internal/engines/vpn), and somebody who asks them how it goes.

const (
	tunnelDown = "IPSEC IS DOWN"
	// vpnNotHere is where a tunnel's state is when there is nothing to run.
	vpnNotHere = "Nimbus has no strongSwan yet: run `nimbus vpn get`"
	vpnTimeout = 2 * time.Minute
)

// vpnEvery is how often the tunnels are asked. A variable for the tests.
var vpnEvery = 3 * time.Second

// tunnelOf is one tunnel for the engine. ok is false for a gateway without a VPC.
func (s *Server) tunnelOf(c *vpnConnection, n int) (t vpn.Tunnel, ok bool) {
	g, _ := load(s, c.VpnGatewayID, &vpnGateway{})
	v, _ := load(s, g.vpc(), &vpc{})
	cgw, _ := load(s, c.CustomerGatewayID, &customerGateway{})
	res, err := s.store.Get(c.VpnConnectionID)
	of, rerr := netip.ParsePrefix(v.CidrBlock)
	if err != nil || rerr != nil || n > len(c.Options.Tunnels) {
		return t, false
	}
	o := &c.Options.Tunnels[n-1]
	inside, _ := netip.ParsePrefix(o.TunnelInsideCidr)
	asn, _ := strconv.ParseUint(cgw.asn(), 10, 32)
	t = vpn.Tunnel{Key: res.Secrets[keyNamed(n)], Range: of, Inside: inside.Addr().Next(), Dynamic: !c.Options.StaticRoutesOnly,
		ASN: uint32(g.AmazonSideASN), DeviceASN: uint32(asn), Versions: values(o.IkeVersions), IKE: o.phase1(), ESP: o.phase2(),
		DPDTimeout: o.DpdTimeoutSeconds, IKELifetime: o.Phase1LifetimeSeconds, ESPLifetime: o.Phase2LifetimeSeconds,
		Margin: o.RekeyMarginTimeSeconds, Fuzz: o.RekeyFuzzPercentage, ReplayWindow: o.ReplayWindowSize}
	t.DeviceInside = t.Inside.Next()
	t.Outside, _ = netip.ParseAddr(o.OutsideIPAddress)
	t.Device, _ = netip.ParseAddr(cgw.IPAddress)
	// AWS says local for the customer's side.
	t.Local, _ = netip.ParsePrefix(c.Options.RemoteIPv4NetworkCidr)
	t.Remote, _ = netip.ParsePrefix(c.Options.LocalIPv4NetworkCidr)
	return t, true
}

// settleVPNs starts the ends that are to run and removes those that are not to.
func (s *Server) settleVPNs() {
	ctx, cancel := context.WithTimeout(s.life, vpnTimeout)
	defer cancel()
	s.vpnMu.Lock()
	defer s.vpnMu.Unlock()
	all := list[vpnConnection](s, typeVPNConnection)
	if len(all) == 0 || s.life.Err() != nil {
		return
	}
	s.vpnWatch.Do(func() { go s.watchVPNs() })
	here, err := s.vpns.Here(ctx)
	for _, c := range all {
		if !s.store.Wanted(c.VpnConnectionID) {
			continue
		}
		for i := range c.Options.Tunnels {
			n := strconv.Itoa(i + 1)
			t, ok := s.tunnelOf(&c, i+1)
			switch {
			case err != nil:
				s.sayTunnel(c.VpnConnectionID, i, vpn.State{}, "Docker does not answer")
			case !ok:
				_ = s.vpns.Down(ctx, c.VpnConnectionID, n)
				s.sayTunnel(c.VpnConnectionID, i, vpn.State{}, tunnelDown)
			case !here:
				s.sayTunnel(c.VpnConnectionID, i, vpn.State{}, vpnNotHere)
			default:
				if err := s.vpns.Up(ctx, c.VpnConnectionID, n, c.VpnConnectionID+"/"+n, t); err != nil {
					log.Printf("nimbus: tunnel %s of %s: %v", n, c.VpnConnectionID, err)
				}
			}
		}
	}
	s.settleRoutes()
}

// sayTunnel stores what is known of a tunnel, and says whether that is news.
func (s *Server) sayTunnel(id string, i int, now vpn.State, message string) (news bool) {
	c, err := load(s, id, &vpnConnection{})
	if err != nil || i >= len(c.Telemetry) {
		return false
	}
	var announced []string
	for _, r := range now.Routes {
		announced = append(announced, r.String())
	}
	was, status := c.Telemetry[i], "DOWN"
	if now.Up {
		status, message = "UP", ""
		if !c.Options.StaticRoutesOnly {
			message = strconv.Itoa(len(announced)) + " BGP ROUTES"
		}
	}
	// What is announced is one list, of the tunnel that leads.
	leads := now.Up && (c.leads() == 0 || c.leads() >= i+1)
	if was.Status == status && was.StatusMessage == message && (!leads || slices.Equal(announced, c.Announced)) {
		return false
	}
	return s.changeVPN(id, func(c *vpnConnection) {
		t := &c.Telemetry[i]
		if t.Status != status {
			t.LastStatusChange = nowRFC3339()
		}
		t.Status, t.StatusMessage, t.AcceptedRouteCount = status, message, len(announced)
		if leads || c.leads() == 0 {
			c.Announced = announced
		}
	}) == nil
}

// watchVPNs asks for as long as this process lives.
func (s *Server) watchVPNs() {
	tick := time.NewTicker(vpnEvery)
	defer tick.Stop()
	for {
		select {
		case <-s.life.Done():
			return
		case <-tick.C:
			s.askVPNs()
		}
	}
}

// askVPNs asks every tunnel how it goes. What an instance reaches depends on that, and
// an end that does not run is started again.
func (s *Server) askVPNs() {
	ctx, cancel := context.WithTimeout(s.life, vpnTimeout)
	defer cancel()
	news, gone := false, false
	for _, c := range list[vpnConnection](s, typeVPNConnection) {
		for i := range c.Options.Tunnels {
			if _, ok := s.tunnelOf(&c, i+1); !ok {
				continue
			}
			state, err := s.vpns.Ask(ctx, c.VpnConnectionID, strconv.Itoa(i+1))
			if err != nil {
				gone = true
				message := c.Telemetry[i].StatusMessage
				if c.Telemetry[i].Status == "UP" {
					message = tunnelDown
				}
				news = s.sayTunnel(c.VpnConnectionID, i, vpn.State{}, message) || news
				continue
			}
			news = s.sayTunnel(c.VpnConnectionID, i, state, tunnelDown) || news
		}
	}
	if gone && s.life.Err() == nil && time.Since(s.vpnRetried) > 10*vpnEvery {
		s.vpnRetried = time.Now()
		s.background(s.settleVPNs)
	}
	if news {
		s.settleRoutes()
	}
}

// dropVPN removes a connection's ends and then its record, so that a restart in between
// finds what is left to do.
func (s *Server) dropVPN(id string) {
	s.store.MarkDeleting(id)
	s.stopVPN(id)
	_, _ = s.store.Delete(id)
}

func (s *Server) stopVPN(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), vpnTimeout)
	defer cancel()
	s.vpnMu.Lock()
	defer s.vpnMu.Unlock()
	for _, n := range []string{"1", "2"} {
		if err := s.vpns.Down(ctx, id, n); err != nil {
			log.Printf("nimbus: tunnel %s of %s: %v", n, id, err)
		}
	}
}

// finishVPNs is a restart's: deletes that were cut short, and the ends.
func (s *Server) finishVPNs() {
	for _, r := range s.vpnRecords() {
		if r.Deleting {
			s.dropVPN(r.ID)
		}
	}
	s.settleVPNs()
}

func (s *Server) vpnRecords() []*core.Resource {
	return s.store.List(func(r *core.Resource) bool { return r.Cloud == "aws" && r.Type == typeVPNConnection })
}

// waysOver are the ranges that a subnet's table sends to its VPC's gateway, with the
// tunnel that leads to each, as cloudnet's Want.Via has them.
func (s *Server) waysOver(vpcID, subnetID string) map[string]string {
	g := s.vpnGatewayOf(vpcID)
	if g == nil {
		return nil
	}
	t := s.routeTableOf(subnetID, vpcID)
	if t == nil {
		return nil
	}
	out := map[string]string{}
	// Another route of the table's is nearer to a range than the gateway's: the VPC's
	// own, or one to somewhere else.
	elsewhere := func(to, there netip.Prefix) bool {
		return slices.ContainsFunc(t.RouteSet, func(r route) bool {
			p, err := netip.ParsePrefix(r.DestinationCidrBlock)
			return err == nil && r.GatewayID != g.VpnGatewayID && p.Bits() > to.Bits() && covers(p, there)
		})
	}
	for _, r := range t.RouteSet {
		to, err := netip.ParsePrefix(r.DestinationCidrBlock)
		if err != nil || r.GatewayID != g.VpnGatewayID {
			continue
		}
		if out[to.String()] == "" {
			out[to.String()] = "" // unless a connection has it
		}
		for _, c := range s.connectionsOf(g.VpnGatewayID) {
			n := c.leads()
			for _, there := range c.ranges() {
				if n == 0 || !there.Overlaps(to) {
					continue
				}
				if there.Bits() < to.Bits() {
					there = to
				}
				if elsewhere(to, there) {
					continue
				}
				if out[there.String()] == "" {
					out[there.String()] = c.VpnConnectionID + "/" + strconv.Itoa(n)
				}
			}
		}
	}
	return out
}

// networkOfEnd is where a tunnel's end is: next to every instance that a route leads back
// from. The rest of its VPC it does not reach, as there would be no answer.
func (s *Server) networkOfEnd(member string) cloudnet.Want {
	id, n, _ := strings.Cut(member, "/")
	c, err := load(s, id, &vpnConnection{})
	i, _ := strconv.Atoi(n)
	if err != nil {
		return cloudnet.Want{Open: true}
	}
	t, ok := s.tunnelOf(c, i)
	if !ok {
		return cloudnet.Want{Open: true}
	}
	g, _ := load(s, c.VpnGatewayID, &vpnGateway{})
	w := cloudnet.Want{Open: true, IP: t.Outside.String(), Within: []string{t.Range.String()}, Peers: map[string]string{}}
	leads := map[string]bool{}
	for _, m := range s.membersOf(g.vpc()) {
		if _, known := leads[m.subnet]; !known {
			leads[m.subnet] = len(s.waysOver(g.vpc(), m.subnet)) > 0
		}
		if leads[m.subnet] {
			w.Peers[m.ip] = m.id
		}
	}
	return w
}
