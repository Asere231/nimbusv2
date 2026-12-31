package aws

import (
	"crypto/rand"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/vpn"
)

// Site-to-site VPN: a virtual private gateway on a VPC, a customer gateway that says
// where the other side is, and a connection of two tunnels between them (AWS's Site-to-
// Site VPN guide and the API reference, read 2026-12-29). What runs is in ec2_vpnends.go.
//
// The traffic follows AWS's rules. A subnet's route table has to send the range to the
// gateway, by a route of its own or by propagation, which has the connection's static
// routes, or what the device announced by BGP, while a tunnel is up. The other side then
// is a range in a security group like any other.
//
// Not here: transit gateways and what needs one (acceleration, private addresses), IPv6
// in the tunnel, certificates in place of a key, tunnel logs, a tunnel that AWS begins
// (its device has no address that leads anywhere here) or keeps when the device is
// silent, and changing a connection's tunnels. Each is refused by name.

const (
	typeVPNGateway      = "AWS::EC2::VPNGateway"
	typeCustomerGateway = "AWS::EC2::CustomerGateway"
	typeVPNConnection   = "AWS::EC2::VPNConnection"
	propagated          = "EnableVgwRoutePropagation" // a route's Origin
)

// --- virtual private gateways ----------------------------------------------

type vpnGateway struct {
	VpnGatewayID     string          `xml:"vpnGatewayId" json:"vpnGatewayId"`
	State            string          `xml:"state" json:"state"`
	Type             string          `xml:"type" json:"type"`
	AvailabilityZone string          `xml:"availabilityZone,omitempty" json:"availabilityZone,omitempty"`
	AmazonSideASN    int64           `xml:"amazonSideAsn" json:"amazonSideAsn"`
	Attachments      []igwAttachment `xml:"attachments>item" json:"attachments"`
	TagSet           []tag           `xml:"tagSet>item" json:"tagSet"`
}

func (g *vpnGateway) id() string      { return g.VpnGatewayID }
func (g *vpnGateway) tags() []tag     { return g.TagSet }
func (g *vpnGateway) setTags(t []tag) { g.TagSet = t }
func (g *vpnGateway) field(name string) ([]string, bool) {
	switch name {
	case "vpn-gateway-id":
		return []string{g.VpnGatewayID}, true
	case "state":
		return []string{g.State}, true
	case "type":
		return []string{g.Type}, true
	case "availability-zone":
		return []string{g.AvailabilityZone}, true
	case "amazon-side-asn":
		return []string{strconv.FormatInt(g.AmazonSideASN, 10)}, true
	case "attachment.vpc-id":
		return []string{g.vpc()}, true
	case "attachment.state":
		if g.vpc() == "" {
			return nil, true
		}
		return []string{g.Attachments[0].State}, true
	}
	return nil, false
}

// vpc is the VPC it is attached to, or "".
func (g *vpnGateway) vpc() string {
	if len(g.Attachments) == 0 {
		return ""
	}
	return g.Attachments[0].VpcID
}

func (s *Server) saveVPNGateway(g *vpnGateway) *apiError {
	parent := g.vpc()
	if parent == "" {
		parent = s.accountARN()
	}
	if err := s.save(g, typeVPNGateway, nameOf(g), parent); err != nil {
		return errorf(500, "InternalError", "storing the VPN gateway: %v", err)
	}
	return nil
}

// vpnGatewayOf is the gateway of a VPC, which has one at most.
func (s *Server) vpnGatewayOf(vpcID string) *vpnGateway {
	for _, g := range list[vpnGateway](s, typeVPNGateway) {
		if vpcID != "" && g.vpc() == vpcID {
			return &g
		}
	}
	return nil
}

func (s *Server) createVPNGateway(w http.ResponseWriter, p params) *apiError {
	if aerr := onlyIPsec(p); aerr != nil {
		return aerr
	}
	asn, aerr := readASN(p, "AmazonSideAsn", 64512)
	if aerr != nil {
		return aerr
	}
	g := &vpnGateway{VpnGatewayID: newID("vgw"), State: "available", Type: "ipsec.1", AvailabilityZone: p.str("AvailabilityZone"),
		AmazonSideASN: asn, Attachments: []igwAttachment{}, TagSet: readTagSpecifications(p, "vpn-gateway")}
	if aerr := s.saveVPNGateway(g); aerr != nil {
		return aerr
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name    `xml:"CreateVpnGatewayResponse"`
		Xmlns     string      `xml:"xmlns,attr"`
		RequestID string      `xml:"requestId"`
		Gateway   *vpnGateway `xml:"vpnGateway"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Gateway: g})
	return nil
}

func onlyIPsec(p params) *apiError {
	if kind := p.str("Type"); kind == "" {
		return missing("Type")
	} else if kind != "ipsec.1" {
		return errorf(400, "InvalidParameterValue", "Value (%s) for parameter type is invalid. The one there is is ipsec.1.", kind)
	}
	return nil
}

func readASN(p params, name string, otherwise int64) (int64, *apiError) {
	said := p.str(name)
	if said == "" {
		return otherwise, nil
	}
	n, err := strconv.ParseInt(said, 10, 64)
	if err != nil || n < 1 || n > 4294967294 {
		return 0, errorf(400, "InvalidParameterValue", "Value (%s) for parameter %s is invalid.", said, name)
	}
	return n, nil
}

func (s *Server) describeVPNGateways(w http.ResponseWriter, p params) *apiError {
	out, aerr := describeAll[vpnGateway](s, p, typeVPNGateway, "VpnGatewayId")
	if aerr != nil {
		return aerr
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name     `xml:"DescribeVpnGatewaysResponse"`
		Xmlns     string       `xml:"xmlns,attr"`
		RequestID string       `xml:"requestId"`
		Set       []vpnGateway `xml:"vpnGatewaySet>item"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Set: out})
	return nil
}

// describeAll is what a Describe answers: those asked for, or an error for one that is
// not there.
func describeAll[T any, P interface {
	*T
	entity
}](s *Server, p params, typ, idParam string) ([]T, *apiError) {
	fs, wanted := readFilters(p), p.list(idParam, "")
	out, have := []T{}, map[string]bool{}
	for _, x := range list[T](s, typ) {
		e := P(&x)
		have[e.id()] = true
		if (len(wanted) == 0 || contains(wanted, e.id())) && matches(e, fs) {
			out = append(out, x)
		}
	}
	for _, id := range wanted {
		if !have[id] {
			return nil, notFound(typ, id)
		}
	}
	return out, nil
}

func (s *Server) findVPNGateway(id string) (*vpnGateway, *apiError) {
	if id == "" {
		return nil, missing("VpnGatewayId")
	}
	g, err := load(s, id, &vpnGateway{})
	if err != nil || g.VpnGatewayID == "" {
		return nil, notFound(typeVPNGateway, id)
	}
	return g, nil
}

func (s *Server) attachVPNGateway(w http.ResponseWriter, p params) *apiError {
	g, aerr := s.findVPNGateway(p.str("VpnGatewayId"))
	if aerr != nil {
		return aerr
	}
	vpcID := p.str("VpcId")
	if v, err := load(s, vpcID, &vpc{}); err != nil || v.VpcID == "" {
		return notFound(typeVPC, vpcID)
	}
	if other := s.vpnGatewayOf(vpcID); g.vpc() != "" && g.vpc() != vpcID || other != nil && other.VpnGatewayID != g.VpnGatewayID {
		return errorf(400, "VpnGatewayAttachmentLimitExceeded", "A VPC has one VPN gateway, and a gateway one VPC: %s and %s are not both free.", g.VpnGatewayID, vpcID)
	}
	g.Attachments = []igwAttachment{{VpcID: vpcID, State: "attached"}}
	if aerr := s.saveVPNGateway(g); aerr != nil {
		return aerr
	}
	s.tidyNetwork()
	s.background(s.settleVPNs)
	writeXML(w, 200, struct {
		XMLName    xml.Name      `xml:"AttachVpnGatewayResponse"`
		Xmlns      string        `xml:"xmlns,attr"`
		RequestID  string        `xml:"requestId"`
		Attachment igwAttachment `xml:"attachment"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Attachment: g.Attachments[0]})
	return nil
}

func (s *Server) detachVPNGateway(w http.ResponseWriter, p params) *apiError {
	g, aerr := s.findVPNGateway(p.str("VpnGatewayId"))
	if aerr != nil {
		return aerr
	}
	if vpcID := p.str("VpcId"); g.vpc() == "" || g.vpc() != vpcID {
		return errorf(400, "InvalidVpnGatewayAttachment.NotFound", "The attachment with vpn gateway ID '%s' and vpc ID '%s' does not exist", g.VpnGatewayID, vpcID)
	}
	g.Attachments = []igwAttachment{}
	if aerr := s.saveVPNGateway(g); aerr != nil {
		return aerr
	}
	s.tidyNetwork()
	s.background(s.settleVPNs)
	writeEmpty(w, "DetachVpnGatewayResponse")
	return nil
}

func (s *Server) deleteVPNGateway(w http.ResponseWriter, p params) *apiError {
	g, aerr := s.findVPNGateway(p.str("VpnGatewayId"))
	if aerr != nil {
		return aerr
	}
	used := slices.ContainsFunc(list[vpnConnection](s, typeVPNConnection), func(c vpnConnection) bool { return c.VpnGatewayID == g.VpnGatewayID })
	if used || g.vpc() != "" {
		return errorf(400, "IncorrectState", "The vpnGateway '%s' is in use.", g.VpnGatewayID)
	}
	return s.deleteEntity(w, p, "VpnGatewayId", typeVPNGateway, "DeleteVpnGatewayResponse")
}

// propagateRoutes turns propagation from a gateway into a route table on or off.
func (s *Server) propagateRoutes(w http.ResponseWriter, p params, on bool) *apiError {
	id := p.str("RouteTableId")
	t := s.findRouteTable(id)
	if t == nil {
		return notFound(typeRouteTbl, id)
	}
	g, aerr := s.findVPNGateway(p.str("GatewayId"))
	if aerr != nil {
		return aerr
	}
	if on && g.vpc() != t.VpcID {
		return errorf(400, "Gateway.NotAttached", "resource %s is not attached to network %s", g.VpnGatewayID, t.VpcID)
	}
	// Off is for the gateway that is named, and that it is off already is no fault.
	t.PropagatingVgwSet = slices.DeleteFunc(t.PropagatingVgwSet, func(v propagating) bool { return on || v.GatewayID == g.VpnGatewayID })
	element := "DisableVgwRoutePropagationResponse"
	if on {
		t.PropagatingVgwSet, element = []propagating{{g.VpnGatewayID}}, "EnableVgwRoutePropagationResponse"
	}
	if aerr := s.saveRouteTable(t); aerr != nil {
		return aerr
	}
	writeEmpty(w, element)
	return nil
}

// covers says whether all of b is in a.
func covers(a, b netip.Prefix) bool { return a.Bits() <= b.Bits() && a.Contains(b.Addr()) }

type propagating struct {
	GatewayID string `xml:"gatewayId" json:"gatewayId"`
}

// withPropagated is a table with what is propagated into it now: "the static IP prefixes
// that you specify for your VPN configuration are propagated to the route table when the
// status of the VPN connection is UP", and what BGP announced likewise. A route of the
// table's own for the same range comes first, and nothing comes between the VPC's own addresses.
func (s *Server) withPropagated(t routeTable) routeTable {
	g := s.vpnGatewayOf(t.VpcID)
	if g == nil || !slices.Contains(t.PropagatingVgwSet, propagating{g.VpnGatewayID}) {
		return t
	}
	v, _ := load(s, t.VpcID, &vpc{})
	own, err := netip.ParsePrefix(v.CidrBlock)
	if err != nil {
		return t
	}
	t.RouteSet = slices.Clone(t.RouteSet)
	for _, c := range s.connectionsOf(g.VpnGatewayID) {
		if c.leads() == 0 {
			continue
		}
		for _, r := range c.ranges() {
			if covers(own, r) || slices.ContainsFunc(t.RouteSet, func(x route) bool { return x.DestinationCidrBlock == r.String() }) {
				continue
			}
			t.RouteSet = append(t.RouteSet, route{DestinationCidrBlock: r.String(), GatewayID: g.VpnGatewayID, State: "active", Origin: propagated})
		}
	}
	return t
}

// stored is a table without those, which are worked out whenever it is read.
func (t *routeTable) stored() *routeTable {
	c := *t
	c.RouteSet = slices.DeleteFunc(slices.Clone(t.RouteSet), func(r route) bool { return r.Origin == propagated })
	return &c
}

// --- customer gateways -------------------------------------------------------

type customerGateway struct {
	CustomerGatewayID string `xml:"customerGatewayId" json:"customerGatewayId"`
	State             string `xml:"state" json:"state"`
	Type              string `xml:"type" json:"type"`
	IPAddress         string `xml:"ipAddress" json:"ipAddress"`
	BgpASN            string `xml:"bgpAsn,omitempty" json:"bgpAsn,omitempty"`
	BgpASNExtended    string `xml:"bgpAsnExtended,omitempty" json:"bgpAsnExtended,omitempty"`
	DeviceName        string `xml:"deviceName,omitempty" json:"deviceName,omitempty"`
	TagSet            []tag  `xml:"tagSet>item" json:"tagSet"`
}

func (g *customerGateway) id() string      { return g.CustomerGatewayID }
func (g *customerGateway) tags() []tag     { return g.TagSet }
func (g *customerGateway) setTags(t []tag) { g.TagSet = t }
func (g *customerGateway) field(name string) ([]string, bool) {
	switch name {
	case "customer-gateway-id":
		return []string{g.CustomerGatewayID}, true
	case "state":
		return []string{g.State}, true
	case "type":
		return []string{g.Type}, true
	case "ip-address":
		return []string{g.IPAddress}, true
	case "bgp-asn":
		return []string{g.asn()}, true
	}
	return nil, false
}

func (g *customerGateway) asn() string { return g.BgpASN + g.BgpASNExtended }

func (s *Server) createCustomerGateway(w http.ResponseWriter, p params) *apiError {
	if aerr := onlyIPsec(p); aerr != nil {
		return aerr
	}
	if p.str("CertificateArn") != "" {
		return errorf(400, "UnsupportedOperation", "Nimbus does not support CertificateArn: a tunnel is authenticated by its pre-shared key.")
	}
	said := p.strOr("IpAddress", p.str("PublicIp"))
	if said == "" {
		return missing("IpAddress")
	}
	ip, err := netip.ParseAddr(said)
	if err != nil || !ip.Is4() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
		return errorf(400, "InvalidParameterValue", "Value (%s) for parameter ipAddress is invalid. Invalid IPv4 address.", said)
	}
	g := &customerGateway{CustomerGatewayID: newID("cgw"), State: "available", Type: "ipsec.1", IPAddress: ip.String(),
		DeviceName: p.str("DeviceName"), TagSet: readTagSpecifications(p, "customer-gateway")}
	plain, aerr := readASN(p, "BgpAsn", 0)
	if aerr != nil {
		return aerr
	}
	long, aerr := readASN(p, "BgpAsnExtended", 0)
	switch {
	case aerr != nil:
		return aerr
	case plain != 0 && long != 0:
		return errorf(400, "InvalidParameterCombination", "BgpAsn and BgpAsnExtended are for one number")
	case long != 0:
		g.BgpASNExtended = strconv.FormatInt(long, 10)
	case plain == 0:
		plain = 65000
		fallthrough
	default:
		g.BgpASN = strconv.FormatInt(plain, 10)
	}
	// "Identical requests return information about the existing customer gateway."
	for _, there := range list[customerGateway](s, typeCustomerGateway) {
		if there.IPAddress == g.IPAddress && there.asn() == g.asn() && there.DeviceName == g.DeviceName {
			return s.writeCustomerGateway(w, &there)
		}
	}
	if err := s.save(g, typeCustomerGateway, nameOf(g), s.accountARN()); err != nil {
		return errorf(500, "InternalError", "storing the customer gateway: %v", err)
	}
	return s.writeCustomerGateway(w, g)
}

func (s *Server) writeCustomerGateway(w http.ResponseWriter, g *customerGateway) *apiError {
	writeXML(w, 200, struct {
		XMLName   xml.Name         `xml:"CreateCustomerGatewayResponse"`
		Xmlns     string           `xml:"xmlns,attr"`
		RequestID string           `xml:"requestId"`
		Gateway   *customerGateway `xml:"customerGateway"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Gateway: g})
	return nil
}

func (s *Server) describeCustomerGateways(w http.ResponseWriter, p params) *apiError {
	out, aerr := describeAll[customerGateway](s, p, typeCustomerGateway, "CustomerGatewayId")
	if aerr != nil {
		return aerr
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name          `xml:"DescribeCustomerGatewaysResponse"`
		Xmlns     string            `xml:"xmlns,attr"`
		RequestID string            `xml:"requestId"`
		Set       []customerGateway `xml:"customerGatewaySet>item"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Set: out})
	return nil
}

func (s *Server) deleteCustomerGateway(w http.ResponseWriter, p params) *apiError {
	id := p.str("CustomerGatewayId")
	if slices.ContainsFunc(list[vpnConnection](s, typeVPNConnection), func(c vpnConnection) bool { return c.CustomerGatewayID == id }) {
		return errorf(400, "IncorrectState", "The customer gateway '%s' is in use.", id)
	}
	return s.deleteEntity(w, p, "CustomerGatewayId", typeCustomerGateway, "DeleteCustomerGatewayResponse")
}

// --- connections ---------------------------------------------------------------

type vpnConnection struct {
	VpnConnectionID   string `xml:"vpnConnectionId" json:"vpnConnectionId"`
	State             string `xml:"state" json:"state"`
	Type              string `xml:"type" json:"type"`
	Category          string `xml:"category" json:"category"`
	CustomerGatewayID string `xml:"customerGatewayId" json:"customerGatewayId"`
	VpnGatewayID      string `xml:"vpnGatewayId" json:"vpnGatewayId"`
	// Configuration has the keys, so it is made when it is asked for.
	Configuration string `xml:"customerGatewayConfiguration,omitempty" json:"-"`
	Options       struct {
		EnableAcceleration    bool        `xml:"enableAcceleration" json:"enableAcceleration"`
		StaticRoutesOnly      bool        `xml:"staticRoutesOnly" json:"staticRoutesOnly"`
		LocalIPv4NetworkCidr  string      `xml:"localIpv4NetworkCidr" json:"localIpv4NetworkCidr"`
		RemoteIPv4NetworkCidr string      `xml:"remoteIpv4NetworkCidr" json:"remoteIpv4NetworkCidr"`
		OutsideIPAddressType  string      `xml:"outsideIpAddressType" json:"outsideIpAddressType"`
		TunnelInsideIPVersion string      `xml:"tunnelInsideIpVersion" json:"tunnelInsideIpVersion"`
		Tunnels               []vpnTunnel `xml:"tunnelOptionSet>item" json:"tunnelOptionSet"`
	} `xml:"options" json:"options"`
	Routes    []vpnRoute     `xml:"routes>item" json:"routes"`
	Telemetry []vpnTelemetry `xml:"vgwTelemetry>item" json:"vgwTelemetry"`
	TagSet    []tag          `xml:"tagSet>item" json:"tagSet"`
	// Announced is what the device said by BGP is behind it.
	Announced []string `xml:"-" json:"nimbusAnnounced,omitempty"`
}

type valued struct {
	Value string `xml:"value" json:"value"`
}

// vpnTunnel has only what was asked for besides its addresses, as AWS answers.
type vpnTunnel struct {
	OutsideIPAddress       string   `xml:"outsideIpAddress" json:"outsideIpAddress"`
	TunnelInsideCidr       string   `xml:"tunnelInsideCidr" json:"tunnelInsideCidr"`
	PreSharedKey           string   `xml:"preSharedKey" json:"-"` // in the resource's Secrets
	Phase1LifetimeSeconds  int      `xml:"phase1LifetimeSeconds,omitempty" json:"phase1LifetimeSeconds,omitempty"`
	Phase2LifetimeSeconds  int      `xml:"phase2LifetimeSeconds,omitempty" json:"phase2LifetimeSeconds,omitempty"`
	RekeyMarginTimeSeconds int      `xml:"rekeyMarginTimeSeconds,omitempty" json:"rekeyMarginTimeSeconds,omitempty"`
	RekeyFuzzPercentage    *int     `xml:"rekeyFuzzPercentage,omitempty" json:"rekeyFuzzPercentage,omitempty"`
	ReplayWindowSize       int      `xml:"replayWindowSize,omitempty" json:"replayWindowSize,omitempty"`
	DpdTimeoutSeconds      int      `xml:"dpdTimeoutSeconds,omitempty" json:"dpdTimeoutSeconds,omitempty"`
	DpdTimeoutAction       string   `xml:"dpdTimeoutAction,omitempty" json:"dpdTimeoutAction,omitempty"`
	Phase1Encryption       []valued `xml:"phase1EncryptionAlgorithmSet>item" json:"phase1EncryptionAlgorithmSet,omitempty"`
	Phase2Encryption       []valued `xml:"phase2EncryptionAlgorithmSet>item" json:"phase2EncryptionAlgorithmSet,omitempty"`
	Phase1Integrity        []valued `xml:"phase1IntegrityAlgorithmSet>item" json:"phase1IntegrityAlgorithmSet,omitempty"`
	Phase2Integrity        []valued `xml:"phase2IntegrityAlgorithmSet>item" json:"phase2IntegrityAlgorithmSet,omitempty"`
	Phase1DHGroups         []valued `xml:"phase1DHGroupNumberSet>item" json:"phase1DHGroupNumberSet,omitempty"`
	Phase2DHGroups         []valued `xml:"phase2DHGroupNumberSet>item" json:"phase2DHGroupNumberSet,omitempty"`
	IkeVersions            []valued `xml:"ikeVersionSet>item" json:"ikeVersionSet,omitempty"`
	StartupAction          string   `xml:"startupAction,omitempty" json:"startupAction,omitempty"`
}

type vpnRoute struct {
	DestinationCidrBlock string `xml:"destinationCidrBlock" json:"destinationCidrBlock"`
	Source               string `xml:"source" json:"source"`
	State                string `xml:"state" json:"state"`
}

type vpnTelemetry struct {
	AcceptedRouteCount int    `xml:"acceptedRouteCount" json:"acceptedRouteCount"`
	LastStatusChange   string `xml:"lastStatusChange" json:"lastStatusChange"`
	OutsideIPAddress   string `xml:"outsideIpAddress" json:"outsideIpAddress"`
	Status             string `xml:"status" json:"status"`
	StatusMessage      string `xml:"statusMessage" json:"statusMessage"`
}

func (c *vpnConnection) id() string      { return c.VpnConnectionID }
func (c *vpnConnection) tags() []tag     { return c.TagSet }
func (c *vpnConnection) setTags(t []tag) { c.TagSet = t }
func (c *vpnConnection) field(name string) ([]string, bool) {
	switch name {
	case "vpn-connection-id":
		return []string{c.VpnConnectionID}, true
	case "customer-gateway-id":
		return []string{c.CustomerGatewayID}, true
	case "vpn-gateway-id":
		return []string{c.VpnGatewayID}, true
	case "state":
		return []string{c.State}, true
	case "type":
		return []string{c.Type}, true
	case "option.static-routes-only":
		return []string{strconv.FormatBool(c.Options.StaticRoutesOnly)}, true
	case "route.destination-cidr-block":
		var all []string
		for _, r := range c.Routes {
			all = append(all, r.DestinationCidrBlock)
		}
		return all, true
	}
	return nil, false
}

// leads is the number of the tunnel that traffic goes through, 1 or 2, or 0 while
// none is up: "traffic from AWS to the on-premises network prefers one of the tunnels,
// but can automatically fail over to the other".
func (c *vpnConnection) leads() int {
	return 1 + slices.IndexFunc(c.Telemetry, func(t vpnTelemetry) bool { return t.Status == "UP" })
}

// ranges are what is on the other side.
func (c *vpnConnection) ranges() []netip.Prefix {
	all := c.Announced
	if c.Options.StaticRoutesOnly {
		all = nil
		for _, r := range c.Routes {
			all = append(all, r.DestinationCidrBlock)
		}
	}
	var out []netip.Prefix
	for _, r := range all {
		if p, err := netip.ParsePrefix(r); err == nil && p.Addr().Is4() {
			out = append(out, p.Masked())
		}
	}
	return out
}

func (s *Server) connectionsOf(gatewayID string) []vpnConnection {
	return slices.DeleteFunc(list[vpnConnection](s, typeVPNConnection), func(c vpnConnection) bool { return c.VpnGatewayID != gatewayID })
}

// saveVPN stores a connection. Its keys are where nothing shows them but the read that
// has them on AWS.
func (s *Server) saveVPN(c *vpnConnection, keys map[string]string) *apiError {
	body, err := json.Marshal(c)
	if err != nil {
		return errorf(500, "InternalError", "storing the VPN connection: %v", err)
	}
	s.store.Put(&core.Resource{Cloud: "aws", ID: c.VpnConnectionID, Type: typeVPNConnection, Name: nameOf(c), ParentID: c.VpnGatewayID,
		Location: s.cfg.Region, Backing: "real", Body: body, Secrets: keys})
	return nil
}

func keyNamed(n int) string { return "tunnel" + strconv.Itoa(n) }

// withKeys fills in the keys, and the configuration that has them.
func (s *Server) withKeys(c *vpnConnection) {
	res, err := s.store.Get(c.VpnConnectionID)
	if err != nil {
		return
	}
	for i := range c.Options.Tunnels {
		c.Options.Tunnels[i].PreSharedKey = res.Secrets[keyNamed(i+1)]
	}
	c.Configuration = s.deviceConfiguration(c)
}

func (s *Server) writeVPN(w http.ResponseWriter, element string, c *vpnConnection) {
	s.withKeys(c)
	writeXML(w, 200, struct {
		XMLName    xml.Name
		Xmlns      string         `xml:"xmlns,attr"`
		RequestID  string         `xml:"requestId"`
		Connection *vpnConnection `xml:"vpnConnection"`
	}{XMLName: xml.Name{Local: element}, Xmlns: namespaceFor("ec2"), RequestID: requestID(), Connection: c})
}

func (s *Server) createVPN(w http.ResponseWriter, p params) *apiError {
	if aerr := onlyIPsec(p); aerr != nil {
		return aerr
	}
	const needsTransit = "it needs a transit gateway or Cloud WAN, and Nimbus has neither"
	why := map[string]string{"TransitGatewayId": "Nimbus has no transit gateways", "VpnConcentratorId": "Nimbus has none",
		"Options.TransportTransitGatewayAttachmentId": needsTransit, "Options.LocalIpv6NetworkCidr": "a tunnel carries IPv4",
		"Options.RemoteIpv6NetworkCidr": "a tunnel carries IPv4"}
	if aerr := refuseParams(p, why); aerr != nil {
		return aerr
	}
	for name, only := range map[string]string{"Options.EnableAcceleration": "false", "Options.TunnelInsideIpVersion": "ipv4",
		"Options.OutsideIpAddressType": "PublicIpv4", "Options.TunnelBandwidth": "standard", "PreSharedKeyStorage": "Standard"} {
		if said := p.str(name); said != "" && !strings.EqualFold(said, only) {
			return errorf(400, "UnsupportedOperation", "Nimbus does not support %s %s, only %s.", name, said, only)
		}
	}
	cgw, err := load(s, p.str("CustomerGatewayId"), &customerGateway{})
	if err != nil || cgw.CustomerGatewayID == "" {
		return notFound(typeCustomerGateway, p.str("CustomerGatewayId"))
	}
	g, aerr := s.findVPNGateway(p.str("VpnGatewayId"))
	if aerr != nil {
		return aerr
	}
	c := &vpnConnection{VpnConnectionID: newID("vpn"), State: "available", Type: "ipsec.1", Category: "VPN",
		CustomerGatewayID: cgw.CustomerGatewayID, VpnGatewayID: g.VpnGatewayID, Routes: []vpnRoute{}, TagSet: readTagSpecifications(p, "vpn-connection")}
	o := &c.Options
	o.StaticRoutesOnly = p.boolOr("Options.StaticRoutesOnly", false)
	o.OutsideIPAddressType, o.TunnelInsideIPVersion = "PublicIpv4", "ipv4"
	for name, into := range map[string]*string{"Options.LocalIpv4NetworkCidr": &o.LocalIPv4NetworkCidr, "Options.RemoteIpv4NetworkCidr": &o.RemoteIPv4NetworkCidr} {
		*into = p.strOr(name, "0.0.0.0/0")
		if x, err := netip.ParsePrefix(*into); err != nil || !x.Addr().Is4() {
			return errorf(400, "InvalidParameterValue", "Value (%s) for parameter %s is invalid. This is not a valid CIDR block.", *into, name)
		}
	}
	taken := map[string]bool{}
	for _, other := range s.connectionsOf(g.VpnGatewayID) {
		for _, t := range other.Options.Tunnels {
			taken[t.TunnelInsideCidr] = true
		}
	}
	outside := []string{autoPublicIP(c.VpnConnectionID + "/1"), autoPublicIP(c.VpnConnectionID + "/2")}
	if outside[0] == outside[1] {
		outside[1] = autoPublicIP(c.VpnConnectionID + "/3")
	}
	slices.Sort(outside) // tunnel 1 is the first of the two addresses to Terraform
	keys := map[string]string{}
	// First those that were asked for, so that no other gets one of them.
	tunnels := make([]vpnTunnel, 2)
	for i := range tunnels {
		if aerr := readTunnel(p, fmt.Sprintf("Options.TunnelOptions.%d.", i+1), &tunnels[i], taken); aerr != nil {
			return aerr
		}
	}
	for i := range tunnels {
		t := &tunnels[i]
		t.OutsideIPAddress = outside[i]
		if t.PreSharedKey == "" {
			t.PreSharedKey = newSharedKey()
		}
		keys[keyNamed(i+1)] = t.PreSharedKey
		for n := 0; t.TunnelInsideCidr == ""; n++ {
			if r := insideRange(stableID(fmt.Sprint(c.VpnConnectionID, i, n), 8)); !taken[r] && insideProblem(r) == "" {
				t.TunnelInsideCidr, taken[r] = r, true
			}
		}
		c.Telemetry = append(c.Telemetry, vpnTelemetry{OutsideIPAddress: t.OutsideIPAddress, Status: "DOWN", StatusMessage: tunnelDown, LastStatusChange: nowRFC3339()})
	}
	o.Tunnels = tunnels
	if aerr := s.saveVPN(c, keys); aerr != nil {
		return aerr
	}
	s.background(s.settleVPNs)
	s.writeVPN(w, "CreateVpnConnectionResponse", c)
	return nil
}

func readTunnel(p params, at string, t *vpnTunnel, taken map[string]bool) *apiError {
	bad := func(name, value, why string) *apiError {
		return errorf(400, "InvalidParameterValue", "Value (%s) for parameter %s is invalid. %s", value, name, why)
	}
	if aerr := refuseParams(p, map[string]string{at + "TunnelInsideIpv6Cidr": "a tunnel carries IPv4"}); aerr != nil {
		return aerr
	}
	for _, name := range []string{"LogOptions.CloudWatchLogOptions.LogEnabled", "LogOptions.CloudWatchLogOptions.BgpLogEnabled", "EnableTunnelLifecycleControl"} {
		if p.boolOr(at+name, false) {
			return errorf(400, "UnsupportedOperation", "Nimbus does not support %s for a tunnel.", name)
		}
	}
	t.PreSharedKey = p.str(at + "PreSharedKey")
	if k := t.PreSharedKey; k != "" && (len(k) < 8 || len(k) > 64 || k[0] == '0' || !vpn.GoodKey(k)) {
		return bad("PreSharedKey", "****", "It has 8 to 64 letters, digits, periods and underscores, and does not begin with 0.")
	}
	if r := p.str(at + "TunnelInsideCidr"); r != "" {
		if why := insideProblem(r); why != "" {
			return bad("TunnelInsideCidr", r, why)
		}
		if taken[r] {
			return bad("TunnelInsideCidr", r, "Another tunnel of this gateway has it.")
		}
		t.TunnelInsideCidr, taken[r] = r, true
	}
	fuzz := 0
	for _, x := range []struct {
		name     string
		into     *int
		min, max int
	}{{"Phase1LifetimeSeconds", &t.Phase1LifetimeSeconds, 900, 28800}, {"Phase2LifetimeSeconds", &t.Phase2LifetimeSeconds, 900, 3600},
		{"RekeyMarginTimeSeconds", &t.RekeyMarginTimeSeconds, 60, 14400}, {"RekeyFuzzPercentage", &fuzz, 0, 100},
		{"ReplayWindowSize", &t.ReplayWindowSize, 64, 2048}, {"DPDTimeoutSeconds", &t.DpdTimeoutSeconds, 30, 1 << 30}} {
		said := p.str(at + x.name)
		if said == "" {
			continue
		}
		n, err := strconv.Atoi(said)
		if err != nil || n < x.min || n > x.max {
			return bad(x.name, said, fmt.Sprintf("It is from %d to %d.", x.min, x.max))
		}
		*x.into = n
	}
	if p.str(at+"RekeyFuzzPercentage") != "" {
		t.RekeyFuzzPercentage = &fuzz
	}
	life := t.Phase2LifetimeSeconds
	if life == 0 {
		life = 3600
	}
	if t.RekeyMarginTimeSeconds > life/2 {
		return bad("RekeyMarginTimeSeconds", strconv.Itoa(t.RekeyMarginTimeSeconds), "It is at most half of the phase 2 lifetime.")
	}
	switch t.DpdTimeoutAction = p.str(at + "DPDTimeoutAction"); t.DpdTimeoutAction {
	case "", "clear":
	case "none", "restart":
		return errorf(400, "UnsupportedOperation", "Nimbus does not support DPDTimeoutAction %s, only clear: a tunnel whose device is silent ends, and its device begins it again.", t.DpdTimeoutAction)
	default:
		return bad("DPDTimeoutAction", t.DpdTimeoutAction, "It is clear, none or restart.")
	}
	switch t.StartupAction = p.str(at + "StartupAction"); t.StartupAction {
	case "", "add":
	case "start":
		return errorf(400, "UnsupportedOperation", "Nimbus does not support StartupAction start: the customer gateway's address leads nowhere here, so its device begins.")
	default:
		return bad("StartupAction", t.StartupAction, "It is add or start.")
	}
	for name, into := range map[string]*[]valued{"Phase1EncryptionAlgorithm": &t.Phase1Encryption, "Phase2EncryptionAlgorithm": &t.Phase2Encryption,
		"Phase1IntegrityAlgorithm": &t.Phase1Integrity, "Phase2IntegrityAlgorithm": &t.Phase2Integrity, "Phase1DHGroupNumber": &t.Phase1DHGroups,
		"Phase2DHGroupNumber": &t.Phase2DHGroups, "IKEVersion": &t.IkeVersions} {
		for _, v := range p.list(at+name, "Value") {
			*into = append(*into, valued{v})
		}
	}
	for _, v := range t.IkeVersions {
		if v.Value != "ikev1" && v.Value != "ikev2" {
			return bad("IKEVersions", v.Value, "It is ikev1 or ikev2.")
		}
	}
	for phase, c := range map[string]vpn.Ciphers{"Phase1": t.phase1(), "Phase2": t.phase2()} {
		if err := c.Check(); err != nil {
			return errorf(400, "InvalidParameterValue", "%s: %v", phase, err)
		}
	}
	if slices.Contains(t.Phase1DHGroups, valued{"5"}) {
		return bad("Phase1DHGroupNumbers", "5", "It is for phase 2 only.")
	}
	return nil
}

func values(v []valued) []string {
	var out []string
	for _, x := range v {
		out = append(out, x.Value)
	}
	return out
}

func (t *vpnTunnel) phase1() vpn.Ciphers {
	return vpn.Ciphers{Encryption: values(t.Phase1Encryption), Integrity: values(t.Phase1Integrity), Groups: values(t.Phase1DHGroups)}
}

func (t *vpnTunnel) phase2() vpn.Ciphers {
	return vpn.Ciphers{Encryption: values(t.Phase2Encryption), Integrity: values(t.Phase2Integrity), Groups: values(t.Phase2DHGroups)}
}

// insideRange is a /30 of 169.254.0.0/16, from some hexadecimal digits.
func insideRange(hex string) string {
	n, _ := strconv.ParseUint(hex, 16, 64)
	return fmt.Sprintf("169.254.%d.%d/30", n>>8&255, n&252)
}

// insideProblem is what is wrong with a tunnel's inside range. AWS keeps some for
// itself, among them where the metadata service is.
func insideProblem(r string) string {
	p, err := netip.ParsePrefix(r)
	if err != nil || p != p.Masked() || p.Bits() != 30 || !netip.MustParsePrefix("169.254.0.0/16").Contains(p.Addr()) {
		return "It is a /30 block of 169.254.0.0/16."
	}
	if b := p.Addr().As4(); b[2] <= 5 && b[3] == 0 || b[2] == 169 && b[3] == 252 {
		return "AWS reserves it."
	}
	return ""
}

func newSharedKey() string {
	const of = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._"
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = of[b[i]&63]
	}
	if b[0] == '0' {
		b[0] = 'n'
	}
	return string(b)
}

func (s *Server) findVPN(p params) (*vpnConnection, *apiError) {
	id := p.str("VpnConnectionId")
	if id == "" {
		return nil, missing("VpnConnectionId")
	}
	c, err := load(s, id, &vpnConnection{})
	if err != nil || c.VpnConnectionID == "" {
		return nil, notFound(typeVPNConnection, id)
	}
	return c, nil
}

func (s *Server) describeVPNs(w http.ResponseWriter, p params) *apiError {
	out, aerr := describeAll[vpnConnection](s, p, typeVPNConnection, "VpnConnectionId")
	if aerr != nil {
		return aerr
	}
	for i := range out {
		s.withKeys(&out[i])
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name        `xml:"DescribeVpnConnectionsResponse"`
		Xmlns     string          `xml:"xmlns,attr"`
		RequestID string          `xml:"requestId"`
		Set       []vpnConnection `xml:"vpnConnectionSet>item"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Set: out})
	return nil
}

func (s *Server) deleteVPN(w http.ResponseWriter, p params) *apiError {
	c, aerr := s.findVPN(p)
	if aerr != nil {
		return aerr
	}
	s.dropVPN(c.VpnConnectionID)
	s.tidyNetwork()
	writeEmpty(w, "DeleteVpnConnectionResponse")
	return nil
}

func (s *Server) changeVPNRoute(w http.ResponseWriter, p params, add bool) *apiError {
	c, aerr := s.findVPN(p)
	if aerr != nil {
		return aerr
	}
	said := p.str("DestinationCidrBlock")
	r, err := netip.ParsePrefix(said)
	if err != nil || !r.Addr().Is4() {
		return errorf(400, "InvalidParameterValue", "Value (%s) for parameter destinationCidrBlock is invalid. This is not a valid CIDR block.", said)
	}
	if add && !c.Options.StaticRoutesOnly {
		return errorf(400, "InvalidParameterValue", "The VPN connection %s has its routes by BGP: static routes are for one with StaticRoutesOnly.", c.VpnConnectionID)
	}
	to := r.Masked().String()
	at := slices.IndexFunc(c.Routes, func(x vpnRoute) bool { return x.DestinationCidrBlock == to })
	element := "CreateVpnConnectionRouteResponse"
	switch {
	case add && at < 0:
		c.Routes = append(c.Routes, vpnRoute{DestinationCidrBlock: to, Source: "Static", State: "available"})
	case !add && at < 0:
		return errorf(400, "InvalidRoute.NotFound", "The VPN connection %s has no route for %s", c.VpnConnectionID, to)
	case !add:
		c.Routes = slices.Delete(c.Routes, at, at+1)
	}
	if !add {
		element = "DeleteVpnConnectionRouteResponse"
	}
	// The tunnels' state is written meanwhile by whoever asks them.
	if err := s.changeVPN(c.VpnConnectionID, func(now *vpnConnection) { now.Routes = c.Routes }); err != nil {
		return notFound(typeVPNConnection, c.VpnConnectionID)
	}
	writeEmpty(w, element)
	return nil
}

// changeVPN changes a stored connection in one step.
func (s *Server) changeVPN(id string, change func(*vpnConnection)) error {
	return s.store.Update(id, func(body map[string]any) error {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		var c vpnConnection
		if err := json.Unmarshal(raw, &c); err != nil {
			return err
		}
		change(&c)
		if raw, err = json.Marshal(c); err != nil {
			return err
		}
		clear(body)
		return json.Unmarshal(raw, &body)
	})
}

// --- the configuration for the customer's device -----------------------------------

type xmlSide struct {
	Outside string `xml:"tunnel_outside_address>ip_address"`
	Inside  string `xml:"tunnel_inside_address>ip_address"`
	Mask    string `xml:"tunnel_inside_address>network_mask"`
	Bits    int    `xml:"tunnel_inside_address>network_cidr"`
	BGP     *struct {
		ASN  string `xml:"asn"`
		Hold int    `xml:"hold_time"`
	} `xml:"bgp"`
}

type xmlTunnel struct {
	Customer xmlSide `xml:"customer_gateway"`
	Gateway  xmlSide `xml:"vpn_gateway"`
	IKE      struct {
		Authentication string `xml:"authentication_protocol"`
		Encryption     string `xml:"encryption_protocol"`
		Lifetime       int    `xml:"lifetime"`
		PFS            string `xml:"perfect_forward_secrecy"`
		Mode           string `xml:"mode"`
		Key            string `xml:"pre_shared_key"`
	} `xml:"ike"`
	IPsec struct {
		Protocol       string `xml:"protocol"`
		Authentication string `xml:"authentication_protocol"`
		Encryption     string `xml:"encryption_protocol"`
		Lifetime       int    `xml:"lifetime"`
		PFS            string `xml:"perfect_forward_secrecy"`
		Mode           string `xml:"mode"`
		ClearDF        bool   `xml:"clear_df_bit"`
		Before         bool   `xml:"fragmentation_before_encryption"`
		MSS            int    `xml:"tcp_mss_adjustment"`
		DPD            struct {
			Interval int `xml:"interval"`
			Retries  int `xml:"retries"`
		} `xml:"dead_peer_detection"`
	} `xml:"ipsec"`
}

// deviceConfiguration is customerGatewayConfiguration. Its elements are the ones the
// Terraform provider reads and AWS's examples show: the generic settings, whatever else
// a tunnel accepts.
func (s *Server) deviceConfiguration(c *vpnConnection) string {
	cgw, _ := load(s, c.CustomerGatewayID, &customerGateway{})
	g, _ := load(s, c.VpnGatewayID, &vpnGateway{})
	doc := struct {
		XMLName  xml.Name    `xml:"vpn_connection"`
		ID       string      `xml:"id,attr"`
		Customer string      `xml:"customer_gateway_id"`
		Gateway  string      `xml:"vpn_gateway_id"`
		Type     string      `xml:"vpn_connection_type"`
		Static   string      `xml:"vpn_connection_attributes,omitempty"`
		Tunnels  []xmlTunnel `xml:"ipsec_tunnel"`
	}{ID: c.VpnConnectionID, Customer: c.CustomerGatewayID, Gateway: c.VpnGatewayID, Type: c.Type}
	if c.Options.StaticRoutesOnly {
		doc.Static = "NoBGPVPNConnection"
	}
	for _, t := range c.Options.Tunnels {
		var x xmlTunnel
		inside, err := netip.ParsePrefix(t.TunnelInsideCidr)
		if err != nil {
			continue
		}
		ours := inside.Addr().Next()
		x.Gateway = xmlSide{Outside: t.OutsideIPAddress, Inside: ours.String(), Mask: "255.255.255.252", Bits: 30}
		x.Customer = xmlSide{Outside: cgw.IPAddress, Inside: ours.Next().String(), Mask: "255.255.255.252", Bits: 30}
		if !c.Options.StaticRoutesOnly {
			for side, asn := range map[*xmlSide]string{&x.Gateway: strconv.FormatInt(g.AmazonSideASN, 10), &x.Customer: cgw.asn()} {
				side.BGP = &struct {
					ASN  string `xml:"asn"`
					Hold int    `xml:"hold_time"`
				}{asn, 30}
			}
		}
		x.IKE.Authentication, x.IKE.Encryption, x.IKE.Lifetime, x.IKE.PFS, x.IKE.Mode, x.IKE.Key = "sha1", "aes-128-cbc", 28800, "group2", "main", t.PreSharedKey
		x.IPsec.Protocol, x.IPsec.Authentication, x.IPsec.Encryption, x.IPsec.Lifetime = "esp", "hmac-sha1-96", "aes-128-cbc", 3600
		x.IPsec.PFS, x.IPsec.Mode, x.IPsec.ClearDF, x.IPsec.Before, x.IPsec.MSS = "group2", "tunnel", true, true, 1379
		x.IPsec.DPD.Interval, x.IPsec.DPD.Retries = 10, 3
		doc.Tunnels = append(doc.Tunnels, x)
	}
	out, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return ""
	}
	return xml.Header + string(out)
}
