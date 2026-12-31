package aws

import (
	"encoding/binary"
	"net/netip"

	"github.com/Asere231/nimbusv2/internal/core"
)

// The private address of whatever has one in a subnet: an instance, a node, a
// NAT gateway or a function. "The first four IP addresses and the last IP
// address in each subnet CIDR block are not available for your use"
// (vpc/latest/userguide/subnet-sizing.html, read 2026-12-28).

func subnetRange(cidr string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil || !p.Addr().Is4() || p.Bits() > 29 {
		return netip.MustParsePrefix("10.0.0.0/24"), false
	}
	return p.Masked(), true
}

func nthAddress(p netip.Prefix, n uint32) netip.Addr {
	four := p.Addr().As4()
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], binary.BigEndian.Uint32(four[:])+n)
	return netip.AddrFrom4(out)
}

// privateIPFor derives an address inside the subnet from who is to have it.
func privateIPFor(cidr, id string) string {
	return freePrivateIP(cidr, id, nil)
}

// freePrivateIP is that one, or the next that nobody has, or "" in a subnet
// that is full.
func freePrivateIP(cidr, id string, taken map[string]bool) string {
	p, _ := subnetRange(cidr)
	usable := uint32(1)<<(32-p.Bits()) - 5
	start := uint32(stableByte(id)) % min(usable, 250)
	for n := uint32(0); n < usable; n++ {
		if ip := nthAddress(p, 4+(start+n)%usable).String(); !taken[ip] {
			return ip
		}
	}
	return ""
}

// takenIPs are the addresses that somebody has in a subnet. The caller holds
// nodeMu until it has stored the one it takes.
func (s *Server) takenIPs(subnetID string) map[string]bool {
	taken := map[string]bool{}
	s.instanceIPs(subnetID, taken)
	s.lambdaIPMu.Lock()
	for _, fn := range s.vpcFunctions() {
		if fn.VpcConfig.SubnetIds[0] == subnetID {
			taken[s.lambdaIPs[fn.FunctionArn]] = true
		}
	}
	s.lambdaIPMu.Unlock()
	for _, res := range s.store.List(func(r *core.Resource) bool { return r.Type == typeEKSCluster }) {
		if c, aerr := s.loadEKSCluster(res.Name); aerr == nil && c.ServerNode != nil && c.ServerNode.SubnetID == subnetID {
			taken[c.ServerNode.PrivateIP] = true
		}
	}
	for _, g := range list[natGateway](s, typeNAT) {
		if g.SubnetID == subnetID && len(g.NatGatewayAddresses) > 0 {
			taken[g.NatGatewayAddresses[0].PrivateIP] = true
		}
	}
	return taken
}

func (s *Server) instanceIPs(subnetID string, taken map[string]bool) {
	for _, i := range list[instance](s, typeInstance) {
		if i.SubnetID == subnetID && i.State.Name != stateTerminated {
			taken[i.PrivateIP] = true
		}
	}
}

// launchIP is the private address of a new instance: the one the launch asks
// for, or a free one.
func (s *Server) launchIP(p params, sn subnet, id string) (string, *apiError) {
	taken := s.takenIPs(sn.SubnetID)
	asked := p.strOr("PrivateIpAddress", p.str("NetworkInterface.1.PrivateIpAddress"))
	if asked == "" {
		ip := freePrivateIP(sn.CidrBlock, id, taken)
		if ip == "" {
			return "", errorf(400, "InsufficientFreeAddressesInSubnet", "There are not enough free addresses in subnet '%s' to satisfy the requested number of instances.", sn.SubnetID)
		}
		return ip, nil
	}
	within, _ := subnetRange(sn.CidrBlock)
	a, err := netip.ParseAddr(asked)
	switch {
	case err != nil || !within.Contains(a):
		return "", errorf(400, "InvalidParameterValue", "Address %s does not fall within the subnet's address range", asked)
	case a.Less(nthAddress(within, 4)) || !within.Contains(a.Next()):
		return "", errorf(400, "InvalidParameterValue", "Address %s is in subnet's reserved address range", asked)
	case taken[asked]:
		return "", errorf(400, "InvalidIPAddress.InUse", "Address %s is in use.", asked)
	case p.intOr("MaxCount", 1) > 1:
		return "", errorf(400, "InvalidParameterCombination", "Only one instance can be launched with one private address")
	}
	return asked, nil
}
