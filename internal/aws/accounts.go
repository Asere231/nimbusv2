package aws

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/Asere231/nimbusv2/internal/authz"
	"github.com/Asere231/nimbusv2/internal/core"
)

// More than one account.
//
// AWS's unit of isolation is the account, and an organization is how a company
// has several (organizations.go). Here each account is a Server of its own over
// its own view of the store (core.Store.Of), so no handler has to know that
// there are others: a VPC of one account is simply not there for another. The
// first Server is the management account and the front door. It works out two
// things about each request:
//
//   - HOME, the account whose credentials these are;
//   - TARGET, the account that owns what the request names.
//
// They differ for four services only, the ones where a request can name another
// account's resource: an S3 bucket, whose name belongs to one account in the
// world; a queue, whose URL has the account in it; a function named by its ARN;
// and a role being assumed. Everything else goes home.
//
// The target serves the request. What the caller may do is then two questions,
// which is AWS's cross-account rule: the caller's own policies must allow it,
// and so must the resource's. See decideAcross.
//
// With no second account none of this runs, and the first behaves exactly as it
// did when it was the only one.
//
// # Whose credentials
//
// A key that is an account's 12-digit id is that account's root. A role's or a
// user's key is looked for in each account, the first account first, so the
// NAME of a role that two accounts both have means the first one's; the keys
// AssumeRole and CreateAccessKey hand out are never the same in two.

// accounts is what the first Server knows about the others.
type accounts struct {
	mu      sync.RWMutex
	members []*Server // in the order they were made
	stops   map[*Server]func()
	started bool
	made    int
}

// root is the first account's Server, which is s when there is one account.
func (s *Server) root() *Server {
	if s.cfg.parent != nil {
		return s.cfg.parent
	}
	return s
}

// every is each account's Server, the first account's first.
func (s *Server) every() []*Server {
	root := s.root()
	root.accounts.mu.RLock()
	defer root.accounts.mu.RUnlock()
	return append([]*Server{root}, root.accounts.members...)
}

// account is the Server of an account id, or nil.
func (s *Server) account(id string) *Server {
	for _, m := range s.every() {
		if m.cfg.AccountID == id {
			return m
		}
	}
	return nil
}

func (s *Server) alone() bool {
	root := s.root()
	root.accounts.mu.RLock()
	defer root.accounts.mu.RUnlock()
	return len(root.accounts.members) == 0
}

// addMember makes an account's Server. The account itself is in the store from
// then on, which is what brings it back after a restart.
func (s *Server) addMember(id, name string) *Server {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	s.accounts.made++
	cfg := s.cfg
	cfg.parent, cfg.AccountID, cfg.accountName, cfg.Principal, cfg.Leftovers = s, id, name, "", s.leftovers
	if cfg.DataDir != "" {
		cfg.DataDir = memberDir(cfg.DataDir, id)
	}
	// An engine cannot see the ports another has promised and not bound yet, so
	// each account looks for its own from somewhere else.
	cfg.ClusterPortBase += 200 + 20*s.accounts.made
	cfg.FunctionPortBase = orZero(cfg.FunctionPortBase, DefaultFunctionPortBase) + 20*(s.accounts.made%10)
	m := New(cfg, s.store.All(), s.bus)
	s.accounts.members = append(s.accounts.members, m)
	if s.accounts.started {
		s.accounts.stops[m] = m.Start()
	}
	return m
}

func memberDir(dataDir, id string) string { return filepath.Join(dataDir, "aws-accounts", id) }

// loadMembers brings back the accounts a --persist store has.
func (s *Server) loadMembers() {
	s.accounts.stops = map[*Server]func(){}
	for _, r := range s.store.All().List(func(r *core.Resource) bool { return r.Type == typeAccount && r.Account != "" }) {
		var body struct{ Name string }
		_ = json.Unmarshal(r.Body, &body)
		s.addMember(r.Account, body.Name)
	}
}

func (s *Server) startMembers() (stop func()) {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	s.accounts.started = true
	for _, m := range s.accounts.members {
		s.accounts.stops[m] = m.Start()
		if m.closed() {
			go m.stopForReset() // a stop may have cut it short
		}
	}
	return func() {
		s.accounts.mu.Lock()
		defer s.accounts.mu.Unlock()
		s.accounts.started = false
		for _, stop := range s.accounts.stops {
			stop()
		}
	}
}

// eachMember does one thing for every other account, all at once.
func (s *Server) eachMember(f func(m *Server)) {
	if s.cfg.parent != nil {
		return
	}
	var wg sync.WaitGroup
	for _, m := range s.every()[1:] {
		wg.Add(1)
		go func() { defer wg.Done(); f(m) }()
	}
	wg.Wait()
}

// dropMembers forgets, after a reset, the accounts that are no longer in the
// store, and what they kept beside it.
func (s *Server) dropMembers() {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	var kept []*Server
	for _, m := range s.accounts.members {
		if m.store.Exists(m.accountARN()) {
			kept = append(kept, m) // made while the reset ran
			continue
		}
		if stop := s.accounts.stops[m]; stop != nil {
			stop()
			delete(s.accounts.stops, m)
		}
		m.emptyForReset()
		core.RemoveScratch(m.scratch)
		if m.cfg.DataDir != "" {
			_ = os.RemoveAll(m.cfg.DataDir)
		}
	}
	s.accounts.members = kept
}

// --- the front door ---------------------------------------------------------

// accountPrefix comes before Nimbus's own paths (a cluster's webhooks, its OIDC
// issuer, a function's URL) in an account that is not the first. Those are
// called with nothing that says whose they are.
const accountPrefix = "/_nimbus/account/"

// ownURL is a base address with that prefix, when this account needs it.
func (s *Server) ownURL(base string) string {
	if s.cfg.parent == nil || base == "" {
		return base
	}
	return base + accountPrefix + s.cfg.AccountID
}

func (s *Server) publicURL() string { return s.ownURL(s.cfg.PublicURL) }
func (s *Server) tlsURL() string    { return s.ownURL(s.cfg.TLSURL) }

// servesIssuer is whether a token's issuer is a cluster of any account here: a
// role may trust another account's cluster, once its own account has an
// identity provider for it.
func (s *Server) servesIssuer(issuer string) bool {
	base := s.cfg.TLSURL
	return base != "" && (strings.HasPrefix(issuer, base+oidcPrefix) || strings.HasPrefix(issuer, base+accountPrefix))
}

type homeKey struct{}

// homeOf is the account a request's credentials belong to.
func (s *Server) homeOf(r *http.Request) *Server {
	if home, ok := r.Context().Value(homeKey{}).(*Server); ok {
		return home
	}
	return s
}

// front finds the account that is to serve a request.
func (s *Server) front(r *http.Request) (*Server, *http.Request) {
	if s.cfg.parent != nil || s.alone() {
		return s, r
	}
	home := s.homeFor(accessKeyOf(r), sessionTokenOf(r))
	target := home
	if rest, ok := strings.CutPrefix(r.URL.Path, accountPrefix); ok {
		id, path, _ := strings.Cut(rest, "/")
		m := s.account(id)
		if path = "/" + path; m == nil || !nimbusOwnPath(path) {
			return home, r // which has nothing there
		}
		target, r = m, r.Clone(r.Context())
		escaped := strings.TrimPrefix(r.URL.EscapedPath(), accountPrefix+id)
		r.URL = &url.URL{Path: path, RawPath: escaped, RawQuery: r.URL.RawQuery}
	} else if owner := s.targetOf(r); owner != nil {
		target = owner
	}
	if target != home {
		r = r.WithContext(context.WithValue(r.Context(), homeKey{}, home))
	}
	return target, r
}

func nimbusOwnPath(path string) bool {
	for _, prefix := range []string{eksWebhookPrefix, podIdentityPrefix, fargatePrefix, oidcPrefix, lambdaURLPrefix} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// homeFor is the account a credential belongs to. One that belongs to nobody is
// the first account's, as when there was only that.
func (s *Server) homeFor(key, token string) *Server {
	root := s.root()
	if key == "" || root.alone() {
		return root
	}
	if m := s.account(key); m != nil {
		return m
	}
	for _, m := range s.every() {
		if c, ok := m.callerForCredential(key, token); ok && c.Principal.Kind != unmatchedSessionKind {
			return m
		}
	}
	return root
}

var functionInPath = regexp.MustCompile(`^/[0-9-]+/functions/(?:arn:aws:lambda:[a-z0-9-]+:)?(\d{12}):function:`)

// targetOf is the account that owns what a request names, or nil when it names
// nothing of anybody's.
func (s *Server) targetOf(r *http.Request) *Server {
	if name, ok := websiteBucket(r); ok {
		return s.bucketServer(name)
	}
	if nimbusOwnPath(r.URL.Path) {
		return s // the others' have a prefix
	}
	switch serviceOf(r) {
	case "s3":
		name, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if r.Method == http.MethodPut && key == "" && r.URL.RawQuery == "" {
			return nil // a new bucket is made at home
		}
		return s.bucketServer(name)
	case "lambda":
		if m := functionInPath.FindStringSubmatch(r.URL.Path); m != nil {
			return s.account(m[1])
		}
	case "sqs":
		var req struct{ QueueUrl, QueueOwnerAWSAccountId string }
		body := peekBody(r)
		if json.Unmarshal(body, &req) != nil {
			return nil
		}
		if f := strings.Split(req.QueueUrl, "/"); len(f) > 1 {
			return s.account(f[len(f)-2])
		}
		return s.account(req.QueueOwnerAWSAccountId)
	case "sts":
		body := peekBody(r)
		p, err := readParams(r)
		restoreBody(r, body)
		if err == nil && strings.HasPrefix(p.str("Action"), "AssumeRole") {
			return s.account(accountOfARN(p.str("RoleArn")))
		}
	}
	return nil
}

// peekBody reads a request's body and leaves it there.
func peekBody(r *http.Request) []byte {
	body, err := bufferBody(r)
	if err != nil {
		return nil
	}
	restoreBody(r, body)
	return bytes.Clone(body)
}

// bucketServer is the account that owns a bucket, or nil when nobody does.
func (s *Server) bucketServer(name string) *Server {
	if name == "" {
		return nil
	}
	for _, m := range s.every() {
		if m.store.Exists(bucketARN(name)) {
			return m
		}
	}
	return nil
}

// ownerOf is the account that a resource's ARN names. An S3 ARN names none,
// and the bucket is looked for.
func (s *Server) ownerOf(resource string) *Server {
	if s.alone() {
		return s
	}
	owner := s.account(accountOfARN(resource))
	if bucket := bucketOfARN(resource); bucket != "" {
		owner = s.bucketServer(bucket)
	}
	if owner == nil {
		return s
	}
	return owner
}

// --- the decision between two accounts --------------------------------------

// from is the account a caller is of; at is where it is asking.
func (c caller) from(at *Server) *Server {
	if c.home != nil {
		return c.home
	}
	return at
}

func (c caller) foreignTo(s *Server) bool { return c.home != nil && c.home != s }

// decideAcross is decide for a caller of another account. "The request is
// allowed only if both evaluations return a decision of Allow" ("Cross-account
// policy evaluation logic", read 2026-12-27): the caller's own policies with
// everything that limits them, and then the policy on the resource, to which
// even the other account's root is only somebody it may or may not let in.
func (s *Server) decideAcross(c caller, req authz.Request) authz.Decision {
	d := authz.Evaluate(req, s.policies.rules(c.docs))
	if !d.Allowed {
		return d
	}
	req.Principal.Unrestricted = false
	for _, l := range c.limits {
		if d := s.within(l, req); !d.Allowed {
			return d
		}
	}
	if req.Action == "sts:AssumeRole" || req.Action == "sts:TagSession" {
		return d // the role's trust policy is the other half, and assumeRole asks it
	}
	if b, aerr := s.loadBucket(bucketOfARN(req.Resource)); aerr == nil && b.PublicAccess != nil && b.PublicAccess.RestrictPublicBuckets {
		// It leaves a public bucket to "authorized users within the bucket
		// owner's account", whoever else the policy names.
		open := *b
		open.PublicAccess = nil
		if public, _ := s.isPublicBucket(&open); public {
			source := "the public access block on " + b.ARN
			return authz.Decision{Source: source, Reason: source + " keeps a public bucket to its own account"}
		}
	}
	req.Context[delegationKey] = "1"
	d = authz.Evaluate(req, s.policies.rules(s.resourcePolicies(req.Resource, req.Context[versionIDKey], c.Principal)))
	if !d.Allowed && d.Source == "" {
		d.Reason = "it belongs to account " + s.cfg.AccountID + ", and no policy on it lets account " + c.home.cfg.AccountID +
			" do " + req.Action + ", which a request from another account needs beside its own permissions"
	}
	return d
}

// within asks one layer that can only take away.
func (s *Server) within(l limit, req authz.Request) authz.Decision {
	req.Principal.Unrestricted = false
	d := authz.Evaluate(req, s.policies.rules(l.docs))
	if !d.Allowed && d.Source == "" {
		d.Reason = l.name + " does not allow " + req.Action + " on " + req.Resource + ", and it limits what the caller's other policies may grant"
	}
	return d
}

// withAccounts puts whose the caller and the resource are in a question's
// context. The paths have a value for each organization an account is in, which
// is one, and AWS makes a policy ask about them as about a set all the same.
func (s *Server) withAccounts(c caller, resource string, ctx map[string]string) {
	put := func(account, org, paths string, of *Server) {
		ctx[account] = of.cfg.AccountID
		if id, path := s.root().orgPath(of.cfg.AccountID); id != "" {
			ctx[org], ctx[paths] = id, path
		}
	}
	delete(ctx, "aws:PrincipalAccount")
	if c.home != nil {
		put("aws:PrincipalAccount", "aws:PrincipalOrgID", principalOrgPathsKey, c.home)
	}
	if resource != "" && resource != "*" {
		put("aws:ResourceAccount", "aws:ResourceOrgID", resourceOrgPathsKey, s)
	}
}

const (
	principalOrgPathsKey = "aws:principalorgpaths"
	resourceOrgPathsKey  = "aws:resourceorgpaths"
)
