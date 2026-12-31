package aws

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// A function in a VPC. By AWS's pages (lambda/latest/dg/configuration-vpc.html
// and configuration-vpc-internet.html, read 2026-12-28): it reaches what its
// security groups let it, from an address in its subnets; it reaches the internet
// through a NAT gateway and never through an internet gateway, as it has no public
// address; and nobody connects to it, so what its groups say of what comes in
// counts for nothing.
//
// Not followed: on AWS one interface serves every function with the same subnet
// and groups, and a function in a private subnet does not reach AWS's own APIs
// without an endpoint. Here each container has an address, in the first of its
// subnets, and Nimbus stays reachable. A function whose subnets differ in having a
// way out sometimes fails there; here it has none.

// ricPort is where the runtime emulator in the container listens.
const ricPort = 8080

func (s *Server) networkOfFunction(arn string) cloudnet.Want {
	res, err := s.store.Get(arn)
	var fn lambdaFunction
	if err != nil || json.Unmarshal(res.Body, &fn) != nil || fn.VpcConfig == nil || len(fn.VpcConfig.SubnetIds) == 0 {
		return cloudnet.Want{Open: true}
	}
	v := fn.VpcConfig
	w := cloudnet.Want{Published: []int{ricPort}, Open: !slices.ContainsFunc(v.SubnetIds, func(id string) bool {
		return !s.throughNAT(s.wayOutOf(id, v.VpcId))
	})}
	w.LeavesAs = s.natAddress(s.wayOutOf(v.SubnetIds[0], v.VpcId), 0)
	s.inVPC(&w, v.VpcId, v.SubnetIds[0], s.lambdaIP(&fn), v.SecurityGroupIds)
	w.In = nil
	return w
}

// vpcFunctions are the functions, and versions of functions, in a VPC.
func (s *Server) vpcFunctions() []lambdaFunction {
	var out []lambdaFunction
	for _, res := range s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "aws" && (r.Type == typeLambdaFunction || r.Type == typeLambdaVersion)
	}) {
		var fn lambdaFunction
		if json.Unmarshal(res.Body, &fn) == nil && fn.VpcConfig != nil && len(fn.VpcConfig.SubnetIds) > 0 {
			out = append(out, fn)
		}
	}
	return out
}

// lambdaIP is a function's address in its VPC. Nothing that AWS answers has it,
// so it is not kept: another process may choose another. An instance's is, so one
// that is launched with a function's address has it and the function another.
func (s *Server) lambdaIP(fn *lambdaFunction) string {
	sn, err := load(s, fn.VpcConfig.SubnetIds[0], &subnet{})
	if err != nil {
		return ""
	}
	taken := map[string]bool{}
	s.instanceIPs(sn.SubnetID, taken)
	within, _ := subnetRange(sn.CidrBlock)
	s.lambdaIPMu.Lock()
	defer s.lambdaIPMu.Unlock()
	if ip := s.lambdaIPs[fn.FunctionArn]; ip != "" && !taken[ip] && within.Contains(netip.MustParseAddr(ip)) {
		return ip
	}
	for arn, ip := range s.lambdaIPs {
		if arn != fn.FunctionArn {
			taken[ip] = true
		}
	}
	ip := freePrivateIP(sn.CidrBlock, fn.FunctionArn, taken)
	if ip != "" {
		s.lambdaIPs[fn.FunctionArn] = ip
	}
	return ip
}

// throughNAT says whether a route goes to a public NAT gateway whose own subnet
// reaches the internet, or to an instance that is one.
func (s *Server) throughNAT(r *route) bool {
	return r != nil && !strings.HasPrefix(r.GatewayID, "igw-") && s.routeReaches(r, 0)
}
