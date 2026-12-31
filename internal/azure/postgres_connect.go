package azure

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/postgres"
)

// Who may connect to a flexible server.
//
// Every server is at one port, told apart by the hostname in the TLS handshake,
// and Nimbus looks at the firewall before a byte reaches it. Microsoft's
// networking page (read 2026-12-26): "By default, no IP addresses are allowed."
// A caller on this machine is 127.0.0.1, so that is what a rule has to cover.
//
// The rule 0.0.0.0 to 0.0.0.0 is "Allow public access from any Azure service
// within Azure". What runs in Nimbus, and any program on this machine, is that
// here, because Docker Desktop makes a container's connection come from
// 127.0.0.1 too. A server inside a virtual network has no firewall, and takes
// the same callers: Nimbus routes nothing, so nobody can be shown to be in a
// subnet.

const defaultPostgresPort = 5432

func (s *Server) postgresPort() int {
	if s.cfg.PostgresPort != 0 {
		return s.cfg.PostgresPort
	}
	return defaultPostgresPort
}

// openPostgres opens the port, or says why a server cannot be.
func (s *Server) openPostgres() *armError {
	if s.tlsCfg == nil {
		return nil
	}
	err := s.pgProxy.Open(s.postgresPort(), s.tlsCfg)
	if err == nil {
		return nil
	}
	return &armError{http.StatusConflict, "PortUnavailable", fmt.Sprintf(
		"PostgreSQL clients connect to port %d, and Nimbus cannot listen there: %v. Stop what holds the port, or start Nimbus with --azure-postgres-port and tell your clients that port.",
		s.postgresPort(), err)}
}

// keepPostgresPort is keepAMQPPort for the servers.
func (s *Server) keepPostgresPort(except string) {
	needed := func() bool {
		return len(s.store.List(func(r *core.Resource) bool {
			return eq(r.Type, typePostgresFlexibleServer) && !strings.EqualFold(r.ID, except)
		})) > 0
	}
	if !needed() {
		go s.pgProxy.Close(needed)
		return
	}
	if aerr := s.openPostgres(); aerr != nil {
		log.Printf("nimbus: %s", aerr.Message)
	}
}

// choosePostgres says where a client goes, or why it does not.
func (s *Server) choosePostgres(c postgres.Client) (string, error) {
	var res *core.Resource
	if name, found := strings.CutSuffix(strings.ToLower(c.Host), "."+PostgresSuffix); found {
		res = s.postgresNamed(name)
	} else if all := s.store.List(func(r *core.Resource) bool { return eq(r.Type, typePostgresFlexibleServer) }); len(all) == 1 {
		res = all[0] // there is no other it can mean
	}
	if res == nil {
		return "", &postgres.Refusal{Code: "08001", Message: fmt.Sprintf(
			"no server is called %q: Nimbus tells servers apart by the hostname a client sends with TLS (libpq from version 14 on)", c.Host)}
	}
	_, body := s.postgresBody(res.ID)
	props := objAt(body, "properties")
	if state := str(props["state"]); state != postgresReady {
		return "", &postgres.Refusal{Code: "57P03", Message: "the server is " + state}
	}
	encryption := "SSL on"
	if !c.TLS {
		encryption = "no encryption"
	}
	deny := func(why string) (string, error) {
		return "", &postgres.Refusal{Code: "28000", Message: fmt.Sprintf("no pg_hba.conf entry for host %q, user %q, database %q, %s (%s)",
			hostOnly(c.Address), c.User, c.Database, encryption, why)}
	}
	if !c.TLS && str(objAt(body, postgresParams)[paramSecure]) != "off" {
		return deny("the server requires TLS")
	}
	if why := s.postgresFirewall(res.ID, props, c.Address); why != "" {
		return deny(why)
	}
	if eq(str(objAt(props, "authConfig")["passwordAuth"]), "Disabled") {
		return "", &postgres.Refusal{Code: "28000", Message: "password authentication is disabled on this server, and Nimbus serves no Microsoft Entra sign-in to one"}
	}
	srv := s.postgres.Get(res.ID)
	if srv == nil {
		return "", &postgres.Refusal{Code: "57P03", Message: "the server is not running"}
	}
	return fmt.Sprintf("127.0.0.1:%d", srv.Port), nil
}

// postgresFirewall is why an address may not connect, or "".
func (s *Server) postgresFirewall(id string, props map[string]any, address string) string {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return "its address cannot be read"
	}
	ip := ap.Addr().Unmap().WithZone("")
	network := objAt(props, "network")
	if str(network["delegatedSubnetResourceId"]) != "" {
		if onThisMachine(ip) {
			return ""
		}
		return "the server is in a virtual network"
	}
	if eq(str(network["publicNetworkAccess"]), "Disabled") {
		return "public network access is disabled, and Nimbus has no private endpoints"
	}
	from := ip
	if ip.IsLoopback() {
		from = netip.AddrFrom4([4]byte{127, 0, 0, 1}) // rules are IPv4, and the name resolves to ::1 as well
	}
	for _, r := range s.store.List(func(r *core.Resource) bool {
		return eq(r.Type, typePostgresFirewall) && strings.EqualFold(r.ParentID, id)
	}) {
		rule := resourceProps(r)
		first, err1 := netip.ParseAddr(str(rule["startIpAddress"]))
		last, err2 := netip.ParseAddr(str(rule["endIpAddress"]))
		if err1 != nil || err2 != nil {
			continue
		}
		if first.IsUnspecified() && last.IsUnspecified() && onThisMachine(ip) || from.Is4() && !from.Less(first) && !last.Less(from) {
			return ""
		}
	}
	return "no firewall rule allows " + from.String()
}

// dockerBridge is how Docker names its own; br-lan is somebody's network.
var dockerBridge = regexp.MustCompile(`^(docker0|br-[0-9a-f]{12})$`)

// onThisMachine is a program of this computer, or one in a container on it.
func onThisMachine(ip netip.Addr) bool {
	if ip.IsLoopback() {
		return true
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		addrs, _ := i.Addrs()
		bridge := dockerBridge.MatchString(i.Name)
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err == nil && (p.Addr().WithZone("") == ip || bridge && p.Contains(ip)) {
				return true
			}
		}
	}
	return false
}

func (s *Server) postgresRefused(c postgres.Client, err error) {
	path := "/"
	if name, found := strings.CutSuffix(strings.ToLower(c.Host), "."+PostgresSuffix); found {
		if res := s.postgresNamed(name); res != nil {
			path = res.ID
		}
	}
	s.bus.Publish(core.Event{Kind: "request", Cloud: "azure", Method: "PGSQL", Path: path, Status: 403, Note: "denied: " + err.Error()})
}
