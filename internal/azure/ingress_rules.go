package azure

import (
	"net/http"
	"net/netip"
	"sort"
	"strings"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// Who may call a web app, a function app or a container app, by address.
//
// For a site (App Service's overview-access-restrictions page, read
// 2026-12-28): publicNetworkAccess is asked first, then the rules, lowest
// priority number first. With no rules everybody may come, with any there is an
// implicit deny at the end, and ipSecurityRestrictionsDefaultAction says
// otherwise. The deployment site has rules of its own, or the main site's.
//
// For a container app (its ip-restrictions page, the same day): the rules are
// all Allow or all Deny, and an address none names gets the opposite.
//
// The address is the connection's: 127.0.0.1 or ::1 from this computer and, on
// Docker Desktop, from a container that is no instance. An instance has its public
// address, and one of Azure's is known by its subnet too, by its door (firewall.go).
// A rule that names a SERVICE is met by nobody but the calls that Nimbus makes
// itself: AzureEventGrid's deliveries, and what an action group of Azure Monitor
// sends, ActionGroup.

// siteCaller is what a site's rules ask of who calls, beside their address.
type siteCaller struct {
	subnet  string // which has a service endpoint for Microsoft.Web
	private bool   // it comes by a private endpoint to the site
}

func (s *Server) siteCallerOf(site string, r *http.Request) (c siteCaller) {
	who, _ := cloudnet.CallerIn(r.Context())
	f := s.callerFrom(r.RemoteAddr, who)
	if f.subnet == "" {
		return c
	}
	if s.hasServiceEndpoint(f.subnet, "Microsoft.Web") {
		c.subnet = f.subnet
	}
	c.private = s.byPrivateEndpoint(site, "sites", f.subnet)
	return c
}

func siteRestricted(body map[string]any, scm bool, r *http.Request, who siteCaller) string {
	if who.private { // which is asked no rule
		return ""
	}
	props, _ := body["properties"].(map[string]any)
	cfg, _ := props["siteConfig"].(map[string]any)
	if eq(str(props["publicNetworkAccess"]), "Disabled") || eq(str(cfg["publicNetworkAccess"]), "Disabled") {
		return "publicNetworkAccess is Disabled, which leaves only private endpoints, and the caller has none to it."
	}
	field := "ipSecurityRestrictions"
	if scm && cfg["scmIpSecurityRestrictionsUseMain"] != true {
		field = "scmIpSecurityRestrictions"
	}
	from, ok := callerAddr(r.RemoteAddr)
	rules := []map[string]any{}
	for _, raw := range asSlice(cfg[field]) {
		if m, _ := raw.(map[string]any); m != nil {
			rules = append(rules, m)
		}
	}
	sort.SliceStable(rules, func(i, j int) bool { return priorityOf(rules[i]) < priorityOf(rules[j]) })
	for _, rule := range rules {
		if !ok || !siteRuleMatches(rule, from, r, who) {
			continue
		}
		if !eq(str(rule["action"]), "Deny") {
			return ""
		}
		return "the rule " + str(rule["name"]) + " of its " + field + " denies " + from.String() + "."
	}
	last := str(cfg[field+"DefaultAction"])
	if eq(last, "Allow") || last == "" && len(rules) == 0 {
		return ""
	}
	return "the request came from " + from.String() + ", which no rule of its " + field + " allows."
}

// serviceKey is where a request that Nimbus makes as an Azure service says which:
// the service's tag.
type serviceKey struct{}

func callerAddr(remote string) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(remote)
	return ap.Addr().Unmap(), err == nil
}

func priorityOf(rule map[string]any) float64 {
	if n, ok := rule["priority"].(float64); ok {
		return n
	}
	return 65000 // what App Service gives a rule without one
}

// siteRuleMatches: the address, and every header the rule names.
func siteRuleMatches(rule map[string]any, from netip.Addr, r *http.Request, who siteCaller) bool {
	h := r.Header
	tag, _ := r.Context().Value(serviceKey{}).(string)
	named := tag != "" && eq(str(rule["tag"]), "ServiceTag") && eq(str(rule["ipAddress"]), tag) ||
		who.subnet != "" && refKey(str(rule["vnetSubnetResourceId"])) == who.subnet
	for _, one := range ranges(rule) {
		if eq(one, "Any") {
			named = true
			continue
		}
		p, ok := ipRange(one)
		named = named || ok && p.Contains(from)
	}
	if !named {
		return false
	}
	headers, _ := rule["headers"].(map[string]any)
	for name, values := range headers {
		want := asSlice(values)
		if len(want) > 0 && !headerIsOneOf(name, h.Get(name), want) {
			return false
		}
	}
	return true
}

func headerIsOneOf(name, got string, want []any) bool {
	for _, w := range want {
		if !eq(name, "x-forwarded-for") {
			if eq(got, str(w)) {
				return true
			}
			continue
		}
		p, ok := ipRange(str(w))
		for _, hop := range strings.Split(got, ",") {
			a, e := netip.ParseAddr(strings.TrimSpace(hop))
			if ok && e == nil && p.Contains(a.Unmap()) {
				return true
			}
		}
	}
	return false
}

// ranges is what a site's rule names: up to eight, with commas between. A
// service tag or a subnet is not an address.
func ranges(rule map[string]any) []string {
	raw := str(rule["ipAddress"])
	if raw == "" || eq(str(rule["tag"]), "ServiceTag") {
		return nil
	}
	list := strings.Split(raw, ",")
	for i := range list {
		list[i] = strings.TrimSpace(list[i])
	}
	return list
}

// keepSiteRules carries the rules over a write of the site that does not name
// them: they were set at config/web, and a tag's change must not open a site.
func keepSiteRules(props, existing map[string]any) {
	was, _ := existing["properties"].(map[string]any)
	if v, ok := was["publicNetworkAccess"]; ok && props["publicNetworkAccess"] == nil {
		props["publicNetworkAccess"] = v
	}
	had, _ := was["siteConfig"].(map[string]any)
	for _, k := range []string{"ipSecurityRestrictions", "ipSecurityRestrictionsDefaultAction", "scmIpSecurityRestrictions",
		"scmIpSecurityRestrictionsDefaultAction", "scmIpSecurityRestrictionsUseMain", "publicNetworkAccess"} {
		cfg, _ := props["siteConfig"].(map[string]any)
		if v, ok := had[k]; ok && cfg[k] == nil {
			if cfg == nil {
				cfg = map[string]any{}
				props["siteConfig"] = cfg
			}
			cfg[k] = v
		}
	}
}

// ipRange reads a rule's address, with an IPv4 one written as IPv6 made IPv4,
// as the caller's is.
func ipRange(s string) (netip.Prefix, bool) {
	p, err := parseIPMask(s)
	if err != nil {
		return p, false
	}
	if a := p.Addr(); a.Is4In6() {
		if p.Bits() < 96 {
			return p, false
		}
		p = netip.PrefixFrom(a.Unmap(), p.Bits()-96)
	}
	return p, true
}

// checkSiteRules refuses rules that could never mean what they say, and what
// cannot be read: a condition that is not understood must not be left out.
func checkSiteRules(cfg map[string]any) *armError {
	for _, field := range []string{"ipSecurityRestrictions", "scmIpSecurityRestrictions"} {
		if v := str(cfg[field+"DefaultAction"]); v != "" && !eq(v, "Allow") && !eq(v, "Deny") {
			return badRequest("%sDefaultAction must be Allow or Deny; got %q.", field, v)
		}
		rules, isList := cfg[field].([]any)
		if cfg[field] != nil && !isList {
			return badRequest("%s must be a list of rules.", field)
		}
		if len(rules) > 512 {
			return badRequest("%s has %d rules, and 512 is the most.", field, len(rules))
		}
		for _, raw := range rules {
			rule, ok := raw.(map[string]any)
			if !ok {
				return badRequest("A rule of %s must be an object.", field)
			}
			if aerr := checkRuleHeaders(field, rule["headers"]); aerr != nil {
				return aerr
			}
			if a := str(rule["action"]); a != "" && !eq(a, "Allow") && !eq(a, "Deny") {
				return badRequest("The action of a rule of %s is Allow or Deny; got %q.", field, a)
			}
			list := ranges(rule)
			if len(list) > 8 {
				return badRequest("A rule of %s names at most eight addresses; %q names %d.", field, str(rule["name"]), len(list))
			}
			for _, one := range list {
				if _, ok := ipRange(one); !ok && !eq(one, "Any") {
					return badRequest("%q in the rule %q of %s is not an address range.", one, str(rule["name"]), field)
				}
			}
		}
	}
	return nil
}

func checkRuleHeaders(field string, raw any) *armError {
	headers, ok := raw.(map[string]any)
	if raw != nil && !ok {
		return badRequest("The headers of a rule of %s must be an object.", field)
	}
	for name, values := range headers {
		list, ok := values.([]any) // an empty one is what azurerm sends for a header it has no condition on
		if values != nil && !ok || len(list) > 8 {
			return badRequest("The header %s of a rule of %s must be a list of at most eight values.", name, field)
		}
		for _, v := range list {
			s := str(v)
			if _, addr := ipRange(s); s == "" || eq(name, "x-forwarded-for") && !addr {
				return badRequest("The header %s of a rule of %s cannot be %v.", name, field, v)
			}
		}
	}
	return nil
}

func checkAppRules(props map[string]any) *armError {
	first := ""
	for _, raw := range asSlice(appIngress(props)["ipSecurityRestrictions"]) {
		rule, _ := raw.(map[string]any)
		action := str(rule["action"])
		switch p, err := parseIPMask(str(rule["ipAddressRange"])); {
		case !eq(action, "Allow") && !eq(action, "Deny"):
			return badRequest("The action of an IP restriction is Allow or Deny; got %q.", action)
		case err != nil || !p.Addr().Is4():
			return badRequest("The ipAddressRange of an IP restriction is an IPv4 address or range; got %q.", str(rule["ipAddressRange"]))
		case first != "" && !eq(first, action):
			return badRequest("The IP restrictions of an app are all Allow or all Deny.")
		}
		first = action
	}
	return nil
}

func appRestricted(props map[string]any, remote string) string {
	rules := asSlice(appIngress(props)["ipSecurityRestrictions"])
	if len(rules) == 0 {
		return ""
	}
	from, ok := callerAddr(remote)
	named, allow := false, false
	for _, raw := range rules {
		rule, _ := raw.(map[string]any)
		p, err := parseIPMask(str(rule["ipAddressRange"]))
		named = named || ok && err == nil && p.Contains(from)
		allow = eq(str(rule["action"]), "Allow")
	}
	if named == allow {
		return ""
	}
	return "RBAC: access denied. The request came from " + from.String() + ", and the app's ipSecurityRestrictions keep it out."
}

func refuseCaller(w http.ResponseWriter, r *http.Request, what, name, why string) string {
	from, _ := callerAddr(r.RemoteAddr)
	w.Header().Set("x-ms-forbidden-ip", from.String())
	writeError(w, 403, "IpForbidden", "The %s %q may not be called from here: %s", what, name, why)
	return what + " " + name + ": refused: " + why
}
