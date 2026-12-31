package aws

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Asere231/nimbusv2/internal/core"
)

// AWS Organizations: the accounts, the units they are sorted into, and the
// service control policies that hold them back.
//
// The first account is the management account, and the only one that may have
// an organization. An account made here is a real one: it gets a Server of its
// own (accounts.go) and the role that lets the management account in.
//
// A service control policy (SCP) grants nothing. AWS, "SCP evaluation" (read
// 2026-12-27): "there must be an explicit Allow statement at every level from
// the root through each OU in the direct path to the account (including the
// target account itself)", and "any SCP from the root through each OU ... can
// deny". So each level is one more layer a request has to pass, for everybody
// in a member account, its root user too, and for nobody in the management
// account. It is why FullAWSAccess is attached everywhere the moment SCPs are
// switched on.
//
// Of the policy types only SCPs are here. Creating another is refused, since a
// resource control policy that is kept and not evaluated would read as a guard.

const (
	typeAccount     = "AWS::Account"
	typeOrg         = "AWS::Organizations::Organization"
	typeOrgRoot     = "AWS::Organizations::Root"
	typeOrgUnit     = "AWS::Organizations::OrganizationalUnit"
	typeOrgAccount  = "AWS::Organizations::Account"
	typeOrgPolicy   = "AWS::Organizations::Policy"
	scpType         = "SERVICE_CONTROL_POLICY"
	fullAccessID    = "p-FullAWSAccess"
	maxUnitDepth    = 5
	maxSCPText      = 10240
	maxSCPsAttached = 10
	accountStatusOK = "ACTIVE"
)

type organization struct {
	Arn, ID, FeatureSet                                   string
	MasterAccountArn, MasterAccountEmail, MasterAccountID string
	Services                                              map[string]float64
	Requests                                              []accountRequest
}

// orgNode is the root or a unit.
type orgNode struct {
	Arn    string `json:"Arn"`
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Parent string `json:"nimbusParent,omitempty"`
	// SCPs says, on the root, that service control policies are switched on.
	SCPs bool     `json:"nimbusSCPs,omitempty"`
	Tags []orgTag `json:"tags,omitempty"`
}

type orgAccount struct {
	Arn             string   `json:"Arn"`
	ID              string   `json:"Id"`
	Name            string   `json:"Name"`
	Email           string   `json:"Email"`
	Status          string   `json:"Status"`
	State           string   `json:"State"`
	JoinedMethod    string   `json:"JoinedMethod"`
	JoinedTimestamp float64  `json:"JoinedTimestamp"`
	Parent          string   `json:"nimbusParent,omitempty"`
	Tags            []orgTag `json:"tags,omitempty"`
}

type orgPolicy struct {
	Arn         string   `json:"Arn"`
	ID          string   `json:"Id"`
	Name        string   `json:"Name"`
	Description string   `json:"Description"`
	Type        string   `json:"Type"`
	AwsManaged  bool     `json:"AwsManaged"`
	Content     string   `json:"nimbusContent,omitempty"`
	Targets     []string `json:"nimbusTargets,omitempty"`
	Tags        []orgTag `json:"tags,omitempty"`
}

type orgTag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

type accountRequest struct {
	ID                 string  `json:"Id"`
	AccountName        string  `json:"AccountName"`
	State              string  `json:"State"`
	RequestedTimestamp float64 `json:"RequestedTimestamp"`
	CompletedTimestamp float64 `json:"CompletedTimestamp"`
	AccountID          string  `json:"AccountId,omitempty"`
	FailureReason      string  `json:"FailureReason,omitempty"`
}

func unixNow() float64 { return float64(time.Now().UnixMilli()) / 1000 }

// --- what is kept -----------------------------------------------------------

func (s *Server) organization() *organization {
	if found := list[organization](s, typeOrg); len(found) > 0 {
		return &found[0]
	}
	return nil
}

func (s *Server) saveOrg(typ, arn, name, parent string, v any) {
	body, _ := json.Marshal(v)
	s.store.Put(&core.Resource{Cloud: "aws", ID: arn, Type: typ, Name: name, ParentID: parent, Backing: "modelled", Body: body})
}

func (s *Server) saveOrgNode(n orgNode) {
	typ, parent := typeOrgUnit, s.orgTargetARN(n.Parent)
	if n.Parent == "" {
		typ, parent = typeOrgRoot, s.organization().Arn
	}
	s.saveOrg(typ, n.Arn, n.Name, parent, n)
}

func (s *Server) saveOrgAccount(a orgAccount) {
	s.saveOrg(typeOrgAccount, a.Arn, a.Name, s.orgTargetARN(a.Parent), a)
}

func (s *Server) saveOrgPolicy(p orgPolicy) {
	s.saveOrg(typeOrgPolicy, p.Arn, p.Name, s.organization().Arn, p)
}

func (s *Server) orgNode(id string) *orgNode {
	for _, typ := range []string{typeOrgRoot, typeOrgUnit} {
		for _, n := range list[orgNode](s, typ) {
			if n.ID == id {
				return &n
			}
		}
	}
	return nil
}

func (s *Server) orgRoot() *orgNode {
	if found := list[orgNode](s, typeOrgRoot); len(found) > 0 {
		return &found[0]
	}
	return nil
}

func (s *Server) orgAccount(id string) *orgAccount {
	for _, a := range list[orgAccount](s, typeOrgAccount) {
		if a.ID == id {
			return &a
		}
	}
	return nil
}

func (s *Server) orgPolicy(id string) *orgPolicy {
	for _, p := range list[orgPolicy](s, typeOrgPolicy) {
		if p.ID == id {
			return &p
		}
	}
	return nil
}

// orgTargetARN is the ARN of a root, a unit, an account or a policy by its id,
// or "" when the organization has none such.
func (s *Server) orgTargetARN(id string) string {
	if n := s.orgNode(id); n != nil {
		return n.Arn
	}
	if a := s.orgAccount(id); a != nil {
		return a.Arn
	}
	if p := s.orgPolicy(id); p != nil {
		return p.Arn
	}
	return ""
}

// orgLevels are the ids from an account up to the root, or nil when it is in no
// organization.
func (s *Server) orgLevels(account string) []string {
	a := s.orgAccount(account)
	if a == nil {
		return nil
	}
	levels := []string{a.ID}
	for at := a.Parent; at != "" && len(levels) < maxUnitDepth+3; {
		levels = append(levels, at)
		n := s.orgNode(at)
		if n == nil {
			break
		}
		at = n.Parent
	}
	return levels
}

// orgPath is the organization an account is in, and its place there as
// aws:PrincipalOrgPaths writes it: "o-id/r-id/ou-id/".
func (s *Server) orgPath(account string) (org, path string) {
	o, levels := s.organization(), s.orgLevels(account)
	if o == nil || levels == nil {
		return "", ""
	}
	path = o.ID + "/"
	for i := len(levels) - 1; i > 0; i-- {
		path += levels[i] + "/"
	}
	return o.ID, path
}

// scpLimits are the layers over an account, from itself up.
func (s *Server) scpLimits(account string) []limit {
	root := s.orgRoot()
	if root == nil || !root.SCPs || account == s.cfg.AccountID {
		return nil
	}
	var out []limit
	policies := list[orgPolicy](s, typeOrgPolicy)
	for _, id := range s.orgLevels(account) {
		l, open := limit{name: "no service control policy on " + id, hard: true}, true
		for _, p := range policies {
			if slices.Contains(p.Targets, id) {
				open = open && p.ID == fullAccessID
				l.name = "the service control policies on " + id
				l.docs = append(l.docs, policyDocument{Source: "service control policy " + p.Name + " (" + p.ID + ") on " + id, Document: p.Content})
			}
		}
		if len(l.docs) > 0 && open {
			continue // everything is allowed here
		}
		out = append(out, l)
	}
	return out
}

// underOrganization adds what an account's organization holds back to one of
// its callers.
func (s *Server) underOrganization(c caller) caller {
	c.home = s
	if s.cfg.parent != nil {
		c.limits = append(c.limits[:len(c.limits):len(c.limits)], s.cfg.parent.scpLimits(s.cfg.AccountID)...)
	}
	return c
}

// closed says that an account has been closed, and can no longer be used.
func (s *Server) closed() bool {
	if s.cfg.parent == nil {
		return false
	}
	// On the account itself, because an organization can be deleted and that
	// opens nothing again.
	var body struct{ Closed bool }
	res, err := s.store.Get(s.accountARN())
	return err == nil && json.Unmarshal(res.Body, &body) == nil && body.Closed
}

// open are the accounts in a place that are not closed. AWS keeps a closed one
// there for 90 days, in which neither its unit nor the organization can be
// deleted. Not here, or terraform destroy could never finish.
func (s *Server) open(parent string) int {
	n := 0
	for _, a := range list[orgAccount](s, typeOrgAccount) {
		if (parent == "" || a.Parent == parent) && a.Status == accountStatusOK {
			n++
		}
	}
	return n
}

// --- the service ------------------------------------------------------------

const organizationsPrefix = "AWSOrganizationsV20161128."

func (s *Server) serveOrganizations(w http.ResponseWriter, r *http.Request) string {
	action, ok := strings.CutPrefix(r.Header.Get("X-Amz-Target"), organizationsPrefix)
	var req map[string]any
	if err := readJSON(r, &req); err != nil || !ok {
		writeLogsError(w, errorf(400, "SerializationException", "this is no request of AWS Organizations: %v", err))
		return "organizations: unreadable request"
	}
	root := s.root()
	root.orgMu.Lock()
	defer root.orgMu.Unlock()
	out, aerr := s.organizationsAction(action, req)
	if aerr != nil {
		writeLogsError(w, aerr)
		return "organizations " + action + ": " + aerr.Code
	}
	if out == nil {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(200)
		return ""
	}
	writeJSON(w, 200, out)
	return ""
}

func (s *Server) organizationsAction(action string, req map[string]any) (any, *apiError) {
	m, org := s, (*organization)(nil)
	if parent := s.cfg.parent; parent != nil {
		// A member may ask which organization it is in, and nothing else.
		if action == "DescribeOrganization" && parent.orgAccount(s.cfg.AccountID) != nil {
			return map[string]any{"Organization": parent.organization().view()}, nil
		}
		return nil, errorf(400, "AccessDeniedException", "You don't have permissions to access this resource: only the organization's management account, %s, may call %s.", parent.cfg.AccountID, action)
	}
	if org = m.organization(); org == nil && action != "CreateOrganization" {
		return nil, errorf(400, "AWSOrganizationsNotInUseException", "Your account is not a member of an organization.")
	}
	id := func(name string) string { return str(req[name]) }
	switch action {
	case "CreateOrganization":
		return m.createOrganization(req)
	case "DescribeOrganization":
		return map[string]any{"Organization": org.view()}, nil
	case "DeleteOrganization":
		return m.deleteOrganization(org)
	case "ListRoots":
		return map[string]any{"Roots": []any{m.rootView()}}, nil
	case "EnablePolicyType", "DisablePolicyType":
		return m.switchPolicyType(id("RootId"), id("PolicyType"), action == "EnablePolicyType")

	case "CreateAccount":
		return m.createAccount(org, req)
	case "DescribeCreateAccountStatus":
		for _, c := range org.Requests {
			if c.ID == id("CreateAccountRequestId") {
				return map[string]any{"CreateAccountStatus": c}, nil
			}
		}
		return nil, errorf(400, "CreateAccountStatusNotFoundException", "We can't find a create account request with the id %q.", id("CreateAccountRequestId"))
	case "ListCreateAccountStatus":
		states, out := strList(req["States"]), []accountRequest{}
		for _, c := range org.Requests {
			if len(states) == 0 || slices.Contains(states, c.State) {
				out = append(out, c)
			}
		}
		return map[string]any{"CreateAccountStatuses": out}, nil
	case "DescribeAccount", "CloseAccount", "RemoveAccountFromOrganization", "MoveAccount":
		a := m.orgAccount(id("AccountId"))
		if a == nil {
			return nil, errorf(400, "AccountNotFoundException", "You specified an account that doesn't exist.")
		}
		switch action {
		case "DescribeAccount":
			return map[string]any{"Account": m.accountView(*a)}, nil
		case "MoveAccount":
			return m.moveAccount(*a, id("SourceParentId"), id("DestinationParentId"))
		}
		return m.endAccount(*a, action == "CloseAccount")
	case "ListAccounts":
		return page(req, "Accounts", m.accountsIn(""))
	case "ListAccountsForParent":
		if m.orgNode(id("ParentId")) == nil {
			return nil, noParent()
		}
		return page(req, "Accounts", m.accountsIn(id("ParentId")))

	case "CreateOrganizationalUnit":
		return m.createUnit(req)
	case "DescribeOrganizationalUnit", "UpdateOrganizationalUnit", "DeleteOrganizationalUnit":
		n := m.orgNode(id("OrganizationalUnitId"))
		if n == nil || n.Parent == "" {
			return nil, errorf(400, "OrganizationalUnitNotFoundException", "You specified an organizational unit that doesn't exist.")
		}
		switch action {
		case "UpdateOrganizationalUnit":
			if name := id("Name"); name != "" && name != n.Name {
				if aerr := m.checkUnitName(name, n.Parent); aerr != nil {
					return nil, aerr
				}
				n.Name = name
				m.saveOrgNode(*n)
			}
		case "DeleteOrganizationalUnit":
			if len(m.childrenOf(n.ID, "ORGANIZATIONAL_UNIT"))+m.open(n.ID) > 0 {
				return nil, errorf(400, "OrganizationalUnitNotEmptyException", "The specified OU is not empty. Move all accounts to another root or to other OUs, remove all child OUs, and try the operation again.")
			}
			for _, c := range m.childrenOf(n.ID, "ACCOUNT") {
				a := m.orgAccount(c)
				a.Parent = m.orgRoot().ID
				m.saveOrgAccount(*a)
			}
			m.detachAll(n.ID)
			_, _ = m.store.Delete(n.Arn)
			return nil, nil
		}
		return map[string]any{"OrganizationalUnit": m.unitView(*n)}, nil
	case "ListOrganizationalUnitsForParent":
		if m.orgNode(id("ParentId")) == nil {
			return nil, noParent()
		}
		out := []any{}
		for _, c := range m.childrenOf(id("ParentId"), "ORGANIZATIONAL_UNIT") {
			out = append(out, m.unitView(*m.orgNode(c)))
		}
		return page(req, "OrganizationalUnits", out)
	case "ListParents":
		return m.listParents(id("ChildId"))
	case "ListChildren":
		if m.orgNode(id("ParentId")) == nil {
			return nil, noParent()
		}
		out := []any{}
		for _, c := range m.childrenOf(id("ParentId"), id("ChildType")) {
			out = append(out, map[string]any{"Id": c, "Type": id("ChildType")})
		}
		return page(req, "Children", out)

	case "CreatePolicy":
		return m.createSCP(org, req)
	case "ListPolicies", "ListPoliciesForTarget":
		if aerr := onlySCPs(id("Filter")); aerr != nil {
			return nil, aerr
		}
		if action == "ListPoliciesForTarget" && m.orgTargetARN(id("TargetId")) == "" {
			return nil, noTarget()
		}
		out := []any{}
		for _, p := range list[orgPolicy](m, typeOrgPolicy) {
			if action == "ListPolicies" || slices.Contains(p.Targets, id("TargetId")) {
				out = append(out, p.summary())
			}
		}
		return page(req, "Policies", out)
	case "DescribePolicy", "UpdatePolicy", "DeletePolicy", "AttachPolicy", "DetachPolicy", "ListTargetsForPolicy":
		p := m.orgPolicy(id("PolicyId"))
		if p == nil {
			return nil, errorf(400, "PolicyNotFoundException", "You specified a policy that doesn't exist.")
		}
		return m.onPolicy(action, *p, req)

	case "TagResource", "UntagResource", "ListTagsForResource":
		return m.orgTags(action, id("ResourceId"), req)

	case "EnableAWSServiceAccess", "DisableAWSServiceAccess":
		service := id("ServicePrincipal")
		if service == "" {
			return nil, invalidInput("ServicePrincipal is required.")
		}
		if org.Services == nil {
			org.Services = map[string]float64{}
		}
		if delete(org.Services, service); action == "EnableAWSServiceAccess" {
			org.Services[service] = unixNow()
		}
		m.saveOrg(typeOrg, org.Arn, org.ID, m.accountARN(), org)
		return nil, nil
	case "ListAWSServiceAccessForOrganization":
		out := []any{}
		names := make([]string, 0, len(org.Services))
		for name := range org.Services {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			out = append(out, map[string]any{"ServicePrincipal": name, "DateEnabled": org.Services[name]})
		}
		return page(req, "EnabledServicePrincipals", out)
	case "ListDelegatedAdministrators":
		return map[string]any{"DelegatedAdministrators": []any{}}, nil
	}
	return nil, errorf(400, "InvalidAction", "Nimbus does not implement the Organizations action %q.", action)
}

func invalidInput(format string, args ...any) *apiError {
	return errorf(400, "InvalidInputException", format, args...)
}
func noParent() *apiError {
	return errorf(400, "ParentNotFoundException", "You specified parent that doesn't exist.")
}
func noTarget() *apiError {
	return errorf(400, "TargetNotFoundException", "You specified a target that doesn't exist.")
}

// page is one page of a list. A token is the number it goes on from.
func page(req map[string]any, field string, all []any) (any, *apiError) {
	from, size := 0, 20
	if n, ok := req["MaxResults"].(float64); ok && n >= 1 && n <= 20 {
		size = int(n)
	}
	if token := str(req["NextToken"]); token != "" {
		if _, err := fmt.Sscanf(token, "%d", &from); err != nil || from < 0 || from > len(all) {
			return nil, invalidInput("The NextToken is not one that was handed out.")
		}
	}
	end := min(from+size, len(all))
	out := map[string]any{field: all[from:end]}
	if end < len(all) {
		out["NextToken"] = fmt.Sprint(end)
	}
	return out, nil
}

// --- the organization -------------------------------------------------------

// view is the organization as a client reads it. AvailablePolicyTypes is, in
// AWS's words, not to be used: what is switched on is on the root.
func (o *organization) view() map[string]any {
	out := map[string]any{"Arn": o.Arn, "Id": o.ID, "FeatureSet": o.FeatureSet, "MasterAccountArn": o.MasterAccountArn,
		"MasterAccountEmail": o.MasterAccountEmail, "MasterAccountId": o.MasterAccountID, "AvailablePolicyTypes": []any{}}
	if o.FeatureSet == "ALL" {
		out["AvailablePolicyTypes"] = []any{map[string]any{"Type": scpType, "Status": "ENABLED"}}
	}
	return out
}

func (s *Server) rootView() map[string]any {
	n, types := s.orgRoot(), []any{}
	if n.SCPs {
		types = append(types, map[string]any{"Type": scpType, "Status": "ENABLED"})
	}
	return map[string]any{"Arn": n.Arn, "Id": n.ID, "Name": n.Name, "PolicyTypes": types}
}

// randomID is n letters and digits, as the ids of an organization's parts are.
func randomID(alphabet string, n int) string {
	out := make([]byte, n)
	for i := range out {
		k, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		out[i] = alphabet[k.Int64()]
	}
	return string(out)
}

const idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

func (s *Server) orgARN(kind, id string) string {
	return "arn:aws:organizations::" + s.cfg.AccountID + ":" + kind + "/" + id
}

func (s *Server) createOrganization(req map[string]any) (any, *apiError) {
	if s.organization() != nil {
		return nil, errorf(400, "AlreadyInOrganizationException", "The AWS account is already a member of an organization.")
	}
	set := orDefault(str(req["FeatureSet"]), "ALL")
	if set != "ALL" && set != "CONSOLIDATED_BILLING" {
		return nil, invalidInput("FeatureSet is ALL or CONSOLIDATED_BILLING, not %q.", set)
	}
	org := organization{ID: "o-" + randomID(idAlphabet, 10), FeatureSet: set, MasterAccountID: s.cfg.AccountID, MasterAccountEmail: "management@nimbus.localhost"}
	org.Arn = s.orgARN("organization", org.ID)
	org.MasterAccountArn = s.orgARN("account", org.ID+"/"+s.cfg.AccountID)
	s.saveOrg(typeOrg, org.Arn, org.ID, s.accountARN(), org)
	root := orgNode{ID: "r-" + randomID(idAlphabet, 4), Name: "Root"}
	root.Arn = s.orgARN("root", org.ID+"/"+root.ID)
	s.saveOrgNode(root)
	s.saveOrgAccount(orgAccount{Arn: org.MasterAccountArn, ID: s.cfg.AccountID, Name: "Nimbus Local", Email: org.MasterAccountEmail,
		Status: accountStatusOK, State: accountStatusOK, JoinedMethod: "INVITED", JoinedTimestamp: unixNow(), Parent: root.ID})
	if set == "ALL" {
		s.saveOrgPolicy(orgPolicy{Arn: "arn:aws:organizations::aws:policy/service_control_policy/" + fullAccessID, ID: fullAccessID, Name: "FullAWSAccess",
			Description: "Allows access to every operation", Type: scpType, AwsManaged: true,
			Content: `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"*","Resource":"*"}]}`})
	}
	return map[string]any{"Organization": org.view()}, nil
}

func (s *Server) deleteOrganization(org *organization) (any, *apiError) {
	if s.open("") > 1 || len(list[orgNode](s, typeOrgUnit)) > 0 || len(list[orgPolicy](s, typeOrgPolicy)) > 1 {
		return nil, errorf(400, "OrganizationNotEmptyException", "The organization isn't empty. To delete an organization, you must first remove all accounts except the management account, delete all OUs, and delete all policies.")
	}
	_, _ = s.store.Delete(org.Arn) // and everything drawn inside it
	return nil, nil
}

func onlySCPs(typ string) *apiError {
	if typ == scpType {
		return nil
	}
	return errorf(400, "PolicyTypeNotAvailableForOrganizationException",
		"Nimbus evaluates service control policies and no other type, so %q is not available: one that is kept and does nothing would read as a guard.", typ)
}

func (s *Server) switchPolicyType(rootID, typ string, on bool) (any, *apiError) {
	root := s.orgRoot()
	if root.ID != rootID {
		return nil, errorf(400, "RootNotFoundException", "You specified a root that doesn't exist.")
	}
	if aerr := onlySCPs(typ); aerr != nil {
		return nil, aerr
	}
	full := s.orgPolicy(fullAccessID)
	switch {
	case full == nil:
		return nil, errorf(400, "PolicyTypeNotAvailableForOrganizationException", "Service control policies need an organization with all features, and this one has consolidated billing only.")
	case on && root.SCPs:
		return nil, errorf(400, "PolicyTypeAlreadyEnabledException", "The specified policy type is already enabled in the specified root.")
	case !on && !root.SCPs:
		return nil, errorf(400, "PolicyTypeNotEnabledException", "The specified policy type isn't currently enabled in this root.")
	}
	// Switching off detaches every one, and switching on begins with the one
	// that allows everything, on everything.
	for _, p := range list[orgPolicy](s, typeOrgPolicy) {
		p.Targets = nil
		if on && p.ID == fullAccessID {
			p.Targets = []string{root.ID}
			for _, n := range list[orgNode](s, typeOrgUnit) {
				p.Targets = append(p.Targets, n.ID)
			}
			for _, a := range list[orgAccount](s, typeOrgAccount) {
				p.Targets = append(p.Targets, a.ID)
			}
		}
		s.saveOrgPolicy(p)
	}
	root.SCPs = on
	s.saveOrgNode(*root)
	return map[string]any{"Root": s.rootView()}, nil
}

// attachFull gives something new in the organization the policy that lets it
// work at all, where policies are on.
func (s *Server) attachFull(id string) {
	if root := s.orgRoot(); root.SCPs {
		p := s.orgPolicy(fullAccessID)
		p.Targets = append(p.Targets, id)
		s.saveOrgPolicy(*p)
	}
}

func (s *Server) detachAll(id string) {
	for _, p := range list[orgPolicy](s, typeOrgPolicy) {
		if i := slices.Index(p.Targets, id); i >= 0 {
			p.Targets = slices.Delete(p.Targets, i, i+1)
			s.saveOrgPolicy(p)
		}
	}
}

// --- accounts ---------------------------------------------------------------

func (s *Server) accountView(a orgAccount) orgAccount {
	a.Parent, a.Tags = "", nil
	return a
}

func (s *Server) accountsIn(parent string) []any {
	out := []any{}
	for _, a := range list[orgAccount](s, typeOrgAccount) {
		if parent == "" || a.Parent == parent {
			out = append(out, s.accountView(a))
		}
	}
	return out
}

var (
	accountEmail    = regexp.MustCompile(`^[^\s"'()<>\[\]:;,\\|%&@.][^\s"'()<>\[\]:;,\\|%&@]*@[A-Za-z0-9]([A-Za-z0-9.-]*\.)?[A-Za-z0-9-]*[A-Za-z0-9]$`)
	accountNameForm = regexp.MustCompile(`^[\x20-\x7E]{1,50}$`)
	accountRoleForm = regexp.MustCompile(`^[\w+=,.@-]{1,64}$`)
)

// createAccount answers with a request that is already settled, which is one of
// the things a client polling for it may find.
func (s *Server) createAccount(org *organization, req map[string]any) (any, *apiError) {
	name, email, role := str(req["AccountName"]), str(req["Email"]), orDefault(str(req["RoleName"]), "OrganizationAccountAccessRole")
	_, domain, _ := strings.Cut(email, "@")
	switch {
	case !accountNameForm.MatchString(name):
		return nil, invalidInput("AccountName has 1 to 50 characters.")
	case len(email) < 6 || len(email) > 64 || !accountEmail.MatchString(email) || !strings.Contains(domain, "."):
		return nil, invalidInput("Email is not a valid address: %q.", email)
	case !accountRoleForm.MatchString(role):
		return nil, invalidInput("RoleName is not a valid name: %q.", role)
	}
	tags, aerr := orgTagsIn(req)
	if aerr != nil {
		return nil, aerr
	}
	status := accountRequest{ID: "car-" + randomID(idAlphabet, 32), AccountName: name, State: "SUCCEEDED", RequestedTimestamp: unixNow()}
	for _, a := range list[orgAccount](s, typeOrgAccount) {
		// AWS keeps the address of a closed account too. Not here, or a lab
		// could be destroyed and never applied again.
		if strings.EqualFold(a.Email, email) && a.Status == accountStatusOK {
			status.State, status.FailureReason = "FAILED", "EMAIL_ALREADY_EXISTS"
		}
	}
	if status.State != "FAILED" {
		// Zeros first, like the first account's: never a real one's.
		id := "0000" + randomID("0123456789", 8)
		for s.account(id) != nil {
			id = "0000" + randomID("0123456789", 8)
		}
		m := s.addMember(id, name)
		arn := m.iamARN("role", "/", role)
		_ = m.saveIAM(typeRole, "role", role, arn, iamRole{Path: "/", RoleName: role, Arn: arn, RoleID: uniqueID("AROA", arn), CreateDate: iamNow(), MaxSessionDuration: 3600,
			AssumeRolePolicyDocument: `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"` + s.accountARN() + `"},"Action":"sts:AssumeRole"}]}`,
			Inline:                   map[string]string{"AdministratorAccess": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"*","Resource":"*"}]}`}})
		s.saveOrgAccount(orgAccount{Arn: s.orgARN("account", org.ID+"/"+id), ID: id, Name: name, Email: email, Status: accountStatusOK, State: accountStatusOK,
			JoinedMethod: "CREATED", JoinedTimestamp: unixNow(), Parent: s.orgRoot().ID, Tags: tags})
		s.attachFull(id)
		status.AccountID = id
	}
	status.CompletedTimestamp = unixNow()
	org.Requests = append(org.Requests, status)
	if len(org.Requests) > 100 {
		org.Requests = org.Requests[1:]
	}
	s.saveOrg(typeOrg, org.Arn, org.ID, s.accountARN(), org)
	return map[string]any{"CreateAccountStatus": status}, nil
}

func (s *Server) moveAccount(a orgAccount, from, to string) (any, *apiError) {
	switch {
	case s.orgNode(from) == nil || a.Parent != from:
		return nil, errorf(400, "SourceParentNotFoundException", "We can't find a source root or OU with the ParentId that you specified.")
	case s.orgNode(to) == nil:
		return nil, errorf(400, "DestinationParentNotFoundException", "We can't find the destination container (a root or OU) with the ParentId that you specified.")
	case from == to:
		return nil, errorf(400, "DuplicateAccountException", "That account is already present in the specified destination.")
	}
	a.Parent = to
	s.saveOrgAccount(a)
	return nil, nil
}

// endAccount closes an account, which nobody can use from then on, or takes it
// out of the organization, which leaves it working on its own.
func (s *Server) endAccount(a orgAccount, shut bool) (any, *apiError) {
	switch {
	case a.ID == s.cfg.AccountID && shut:
		return nil, errorf(400, "ConstraintViolationException", "CANNOT_CLOSE_MANAGEMENT_ACCOUNT: You attempted to close the management account.")
	case a.ID == s.cfg.AccountID:
		return nil, errorf(400, "MasterCannotLeaveOrganizationException", "You can't remove a management account from an organization.")
	case shut && a.Status != accountStatusOK:
		return nil, errorf(400, "AccountAlreadyClosedException", "You attempted to close an account that is already closed.")
	case shut:
		a.Status, a.State = "SUSPENDED", "SUSPENDED"
		s.saveOrgAccount(a)
		if m := s.account(a.ID); m != nil {
			// What it runs would run on, with nobody left who may stop it.
			_ = m.store.Update(m.accountARN(), func(body map[string]any) error { body["closed"] = true; return nil })
			go m.stopForReset()
		}
	default:
		s.detachAll(a.ID)
		_, _ = s.store.Delete(a.Arn)
	}
	return nil, nil
}

// --- units ------------------------------------------------------------------

func (s *Server) unitView(n orgNode) map[string]any {
	return map[string]any{"Arn": n.Arn, "Id": n.ID, "Name": n.Name}
}

func (s *Server) childrenOf(parent, kind string) []string {
	var out []string
	if kind == "ORGANIZATIONAL_UNIT" {
		for _, n := range list[orgNode](s, typeOrgUnit) {
			if n.Parent == parent {
				out = append(out, n.ID)
			}
		}
	}
	if kind == "ACCOUNT" {
		for _, a := range list[orgAccount](s, typeOrgAccount) {
			if a.Parent == parent {
				out = append(out, a.ID)
			}
		}
	}
	return out
}

func (s *Server) checkUnitName(name, parent string) *apiError {
	if n := utf8.RuneCountInString(name); n < 1 || n > 128 {
		return invalidInput("Name has 1 to 128 characters.")
	}
	for _, id := range s.childrenOf(parent, "ORGANIZATIONAL_UNIT") {
		if s.orgNode(id).Name == name {
			return errorf(400, "DuplicateOrganizationalUnitException", "An OU with the same name already exists.")
		}
	}
	return nil
}

func (s *Server) createUnit(req map[string]any) (any, *apiError) {
	parent := s.orgNode(str(req["ParentId"]))
	if parent == nil {
		return nil, noParent()
	}
	depth := 1
	for n := parent; n != nil && n.Parent != ""; n = s.orgNode(n.Parent) {
		depth++
	}
	if depth > maxUnitDepth {
		return nil, errorf(400, "ConstraintViolationException", "OU_DEPTH_LIMIT_EXCEEDED: You attempted to create an OU tree that is too many levels deep.")
	}
	name := str(req["Name"])
	if aerr := s.checkUnitName(name, parent.ID); aerr != nil {
		return nil, aerr
	}
	tags, aerr := orgTagsIn(req)
	if aerr != nil {
		return nil, aerr
	}
	n := orgNode{ID: "ou-" + strings.TrimPrefix(s.orgRoot().ID, "r-") + "-" + randomID(idAlphabet, 8), Name: name, Parent: parent.ID, Tags: tags}
	n.Arn = s.orgARN("ou", s.organization().ID+"/"+n.ID)
	s.saveOrgNode(n)
	s.attachFull(n.ID)
	return map[string]any{"OrganizationalUnit": s.unitView(n)}, nil
}

func (s *Server) listParents(child string) (any, *apiError) {
	parent := ""
	if a := s.orgAccount(child); a != nil {
		parent = a.Parent
	} else if n := s.orgNode(child); n != nil {
		parent = n.Parent
	}
	if parent == "" {
		return nil, errorf(400, "ChildNotFoundException", "We can't find an organizational unit (OU) or AWS account with the ChildId that you specified.")
	}
	kind := "ORGANIZATIONAL_UNIT"
	if strings.HasPrefix(parent, "r-") {
		kind = "ROOT"
	}
	return map[string]any{"Parents": []any{map[string]any{"Id": parent, "Type": kind}}}, nil
}

// --- policies ---------------------------------------------------------------

func (p orgPolicy) summary() orgPolicy {
	p.Content, p.Targets, p.Tags = "", nil, nil
	return p
}

func (p orgPolicy) view() map[string]any {
	return map[string]any{"Policy": map[string]any{"PolicySummary": p.summary(), "Content": p.Content}}
}

// checkSCP checks what a policy is to be, against the others there are.
func (s *Server) checkSCP(p orgPolicy) *apiError {
	if n := utf8.RuneCountInString(p.Name); n < 1 || n > 128 {
		return invalidInput("Name has 1 to 128 characters.")
	}
	if utf8.RuneCountInString(p.Description) > 512 {
		return invalidInput("Description has at most 512 characters.")
	}
	if utf8.RuneCountInString(p.Content) > maxSCPText {
		return errorf(400, "ConstraintViolationException", "POLICY_CONTENT_LIMIT_EXCEEDED: a service control policy has at most %d characters.", maxSCPText)
	}
	if _, err := compileDocument("the policy", p.Content, identityPolicy, ""); err != nil {
		return errorf(400, "MalformedPolicyDocumentException", "The provided policy document doesn't meet the requirements of the specified policy type: %v", err)
	}
	for _, other := range list[orgPolicy](s, typeOrgPolicy) {
		if other.Name == p.Name && other.ID != p.ID {
			return errorf(400, "DuplicatePolicyException", "A policy with the same name already exists.")
		}
	}
	return nil
}

func (s *Server) createSCP(org *organization, req map[string]any) (any, *apiError) {
	if aerr := onlySCPs(str(req["Type"])); aerr != nil {
		return nil, aerr
	}
	if org.FeatureSet != "ALL" {
		return nil, errorf(400, "PolicyTypeNotAvailableForOrganizationException", "Service control policies need an organization with all features.")
	}
	p := orgPolicy{ID: "p-" + randomID(idAlphabet, 8), Name: str(req["Name"]), Description: str(req["Description"]), Type: scpType, Content: str(req["Content"])}
	aerr := s.checkSCP(p)
	if aerr == nil {
		p.Tags, aerr = orgTagsIn(req)
	}
	if aerr != nil {
		return nil, aerr
	}
	p.Arn = s.orgARN("policy", org.ID+"/service_control_policy/"+p.ID)
	s.saveOrgPolicy(p)
	return p.view(), nil
}

func (s *Server) onPolicy(action string, p orgPolicy, req map[string]any) (any, *apiError) {
	if p.AwsManaged && (action == "UpdatePolicy" || action == "DeletePolicy") {
		return nil, invalidInput("IMMUTABLE_POLICY: You specified a policy that is managed by AWS and can't be modified.")
	}
	target := str(req["TargetId"])
	switch action {
	case "UpdatePolicy":
		for field, into := range map[string]*string{"Name": &p.Name, "Description": &p.Description, "Content": &p.Content} {
			if v, given := req[field]; given && v != nil {
				*into = str(v)
			}
		}
		if aerr := s.checkSCP(p); aerr != nil {
			return nil, aerr
		}
		s.saveOrgPolicy(p)
	case "DeletePolicy":
		if len(p.Targets) > 0 {
			return nil, errorf(400, "PolicyInUseException", "The policy is attached to one or more entities. You must detach it from all roots, OUs, and accounts before performing this operation.")
		}
		_, _ = s.store.Delete(p.Arn)
		return nil, nil
	case "ListTargetsForPolicy":
		out := []any{}
		for _, id := range p.Targets {
			t := map[string]any{"TargetId": id, "Arn": s.orgTargetARN(id)}
			if a := s.orgAccount(id); a != nil {
				t["Name"], t["Type"] = a.Name, "ACCOUNT"
			} else if n := s.orgNode(id); n != nil {
				t["Name"], t["Type"] = n.Name, "ORGANIZATIONAL_UNIT"
				if n.Parent == "" {
					t["Type"] = "ROOT"
				}
			}
			out = append(out, t)
		}
		return page(req, "Targets", out)
	case "AttachPolicy", "DetachPolicy":
		if s.orgNode(target) == nil && s.orgAccount(target) == nil {
			return nil, noTarget()
		}
		if !s.orgRoot().SCPs {
			return nil, errorf(400, "PolicyTypeNotEnabledException", "The specified policy type isn't currently enabled in this root.")
		}
		attached := 0
		for _, other := range list[orgPolicy](s, typeOrgPolicy) {
			if slices.Contains(other.Targets, target) {
				attached++
			}
		}
		at := slices.Index(p.Targets, target)
		switch {
		case action == "AttachPolicy" && at >= 0:
			return nil, errorf(400, "DuplicatePolicyAttachmentException", "The selected policy is already attached to the specified target.")
		case action == "AttachPolicy" && attached >= maxSCPsAttached:
			return nil, errorf(400, "ConstraintViolationException", "MAX_POLICY_TYPE_ATTACHMENT_LIMIT_EXCEEDED: You attempted to exceed the number of policies of a certain type that can be attached to an entity at one time.")
		case action == "AttachPolicy":
			p.Targets = append(p.Targets, target)
		case at < 0:
			return nil, errorf(400, "PolicyNotAttachedException", "The policy isn't attached to the specified target in the specified root.")
		case attached == 1:
			return nil, errorf(400, "ConstraintViolationException", "MIN_POLICY_TYPE_ATTACHMENT_LIMIT_EXCEEDED: You attempted to detach a policy from an entity that would cause the entity to have fewer than the minimum number of policies of a certain type required.")
		default:
			p.Targets = slices.Delete(p.Targets, at, at+1)
		}
		s.saveOrgPolicy(p)
		return nil, nil
	}
	return p.view(), nil
}

// --- tags -------------------------------------------------------------------

func orgTagsIn(req map[string]any) ([]orgTag, *apiError) {
	var out []orgTag
	for _, t := range objList(req["Tags"]) {
		tag := orgTag{str(t["Key"]), str(t["Value"])}
		if n := utf8.RuneCountInString(tag.Key); n < 1 || n > maxTagKey || utf8.RuneCountInString(tag.Value) > maxTagValue || strings.HasPrefix(strings.ToLower(tag.Key), "aws:") {
			return nil, invalidInput("The tag key %q or its value is not valid.", truncate(tag.Key, 40))
		}
		if slices.ContainsFunc(out, func(o orgTag) bool { return o.Key == tag.Key }) {
			return nil, invalidInput("DUPLICATE_TAG_KEY: the tag key %q is given twice.", tag.Key)
		}
		out = append(out, tag)
	}
	if len(out) > 50 {
		return nil, errorf(400, "ConstraintViolationException", "MAX_TAG_LIMIT_EXCEEDED: at most 50 tags.")
	}
	return out, nil
}

func (s *Server) orgTags(action, id string, req map[string]any) (any, *apiError) {
	arn := s.orgTargetARN(id)
	if arn == "" || id == fullAccessID {
		return nil, noTarget()
	}
	given, aerr := orgTagsIn(req)
	if aerr != nil {
		return nil, aerr
	}
	var have struct{ Tags []orgTag }
	res, err := s.store.Get(arn)
	if err != nil || json.Unmarshal(res.Body, &have) != nil {
		return nil, noTarget()
	}
	gone := strList(req["TagKeys"])
	for _, t := range given {
		gone = append(gone, t.Key)
	}
	switch action {
	case "ListTagsForResource":
		all := []any{}
		for _, t := range have.Tags {
			all = append(all, t)
		}
		return page(req, "Tags", all)
	case "TagResource", "UntagResource":
		tags := slices.DeleteFunc(have.Tags, func(t orgTag) bool { return slices.Contains(gone, t.Key) })
		if tags = append(tags, given...); len(tags) > 50 {
			return nil, errorf(400, "ConstraintViolationException", "MAX_TAG_LIMIT_EXCEEDED: at most 50 tags.")
		}
		_ = s.store.Update(arn, func(body map[string]any) error { body["tags"] = tags; return nil })
	}
	return nil, nil
}

// --- authorization ----------------------------------------------------------

// organizationsTarget is what each action needs, from "Actions, resources, and
// condition keys for AWS Organizations" (read 2026-12-27). Where a request
// names several things, the permission is needed on each of them.
func (s *Server) organizationsTarget(r *http.Request) (target, bool) {
	action, body := jsonCall(r)
	if action == "" {
		return target{}, false
	}
	t := target{Action: "organizations:" + action, Resource: "*"}
	m := s.root()
	if s != m {
		return t, true // refused by the service itself
	}
	fields := map[string][]string{
		"AttachPolicy": {"PolicyId", "TargetId"}, "DetachPolicy": {"PolicyId", "TargetId"},
		"UpdatePolicy": {"PolicyId"}, "DeletePolicy": {"PolicyId"}, "DescribePolicy": {"PolicyId"}, "ListTargetsForPolicy": {"PolicyId"},
		"ListPoliciesForTarget": {"TargetId"}, "MoveAccount": {"AccountId", "SourceParentId", "DestinationParentId"},
		"DescribeAccount": {"AccountId"}, "CloseAccount": {"AccountId"}, "RemoveAccountFromOrganization": {"AccountId"},
		"ListAccountsForParent": {"ParentId"}, "ListOrganizationalUnitsForParent": {"ParentId"}, "ListChildren": {"ParentId"}, "CreateOrganizationalUnit": {"ParentId"},
		"ListParents": {"ChildId"}, "DescribeOrganizationalUnit": {"OrganizationalUnitId"}, "UpdateOrganizationalUnit": {"OrganizationalUnitId"},
		"DeleteOrganizationalUnit": {"OrganizationalUnitId"}, "EnablePolicyType": {"RootId"}, "DisablePolicyType": {"RootId"},
		"TagResource": {"ResourceId"}, "UntagResource": {"ResourceId"}, "ListTagsForResource": {"ResourceId"},
	}[action]
	for i, f := range fields {
		arn := orDefault(m.orgTargetARN(str(body[f])), "*")
		if i == 0 {
			t.Resource = arn
		} else {
			t.Others = append(t.Others, arn)
		}
	}
	if org := m.organization(); action == "CreatePolicy" && org != nil {
		t.Resource = m.orgARN("policy", org.ID+"/service_control_policy/*")
	}
	carried := tagging{Removes: strList(body["TagKeys"])}
	for _, tag := range objList(body["Tags"]) {
		carried.Tags = append(carried.Tags, iamTag{Key: str(tag["Key"]), Value: str(tag["Value"])})
	}
	t.Tagging = sameTags(carried)
	return t, true
}

// closedError is the refusal of anything done in, by or with a closed account.
func (s *Server) closedError() *apiError {
	return errorf(403, "AccessDenied", "the account %s is closed", s.cfg.AccountID)
}

// refuseClosed answers a request because account at is closed.
func (s *Server) refuseClosed(w http.ResponseWriter, service string, at *Server) string {
	e := at.closedError()
	w.Header().Set(deniedReasonHeader, e.Message)
	s.writeServiceError(w, service, e)
	return "refused: " + e.Message
}
