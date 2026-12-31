package aws

import (
	"path"
	"slices"
	"sort"
	"strings"
)

// What an EKS access policy lets a principal do inside the cluster.
//
// Real EKS evaluates access policies in an authorizer of its own, after
// Kubernetes RBAC; Nimbus does the same with an authorization webhook (see
// eks_auth.go), so these rules are evaluated HERE and never written into
// the cluster as Role or ClusterRole objects. A `kubectl get
// clusterrolebindings` on a real EKS cluster shows nothing for an access
// policy either.
//
// The tables are AWS's own, transcribed row for row from "Review access
// policy permissions" in the EKS user guide, in eks_access_tables.go, which
// has a license of its own. The page says they are "similar to" Kubernetes'
// user-facing cluster roles; they are not identical to them, which is why
// they are transcribed rather than delegated to `view`, `edit` and `admin`.
// Only the policies in those tables are evaluated; any other ARN is refused
// by name when it is associated, rather than stored and quietly granting
// nothing. A count in prose here would drift, so there is none -- the
// table is the list.

// k8sRule is one row of a policy table: a PolicyRule in Kubernetes terms.
// An empty string in Groups is the core API group, which the page shows as
// a blank cell.
type k8sRule struct {
	Groups      []string
	Resources   []string
	NonResource []string
	Verbs       []string
	// Names are the only objects the rule covers, and Only is what the page
	// calls them. A list of all of them names none, and is not covered.
	Names []string
	Only  string
}

// eksAccessPolicy is one of the policies Nimbus can evaluate.
type eksAccessPolicy struct {
	Name  string
	Rules []k8sRule
}

const eksPolicyPrefix = "arn:aws:eks::aws:cluster-access-policy/"

// eksPolicyARNs is the policies Nimbus evaluates, sorted, for listing and
// for naming in a refusal.
func eksPolicyARNs() []string {
	out := make([]string, 0, len(eksAccessPolicies))
	for arn := range eksAccessPolicies {
		out = append(out, arn)
	}
	sort.Strings(out)
	return out
}

// sarAttributes is what a SubjectAccessReview asks about.
type sarAttributes struct {
	Namespace   string `json:"namespace"`
	Verb        string `json:"verb"`
	Group       string `json:"group"`
	Resource    string `json:"resource"`
	Subresource string `json:"subresource"`
	Name        string `json:"name"`
}

type sarNonResource struct {
	Path string `json:"path"`
	Verb string `json:"verb"`
}

// grants reports whether a rule covers a request. Resource rules never
// match a non-resource request and the other way round, as in RBAC.
func (rule k8sRule) grants(res *sarAttributes, nonRes *sarNonResource) bool {
	if nonRes != nil {
		if len(rule.NonResource) == 0 || !matchesAny(rule.Verbs, nonRes.Verb) {
			return false
		}
		for _, p := range rule.NonResource {
			// RBAC's own rule: `*` alone, or a trailing `*` as a prefix.
			if p == "*" || p == nonRes.Path ||
				(strings.HasSuffix(p, "*") && strings.HasPrefix(nonRes.Path, strings.TrimSuffix(p, "*"))) {
				return true
			}
		}
		return false
	}
	if res == nil || len(rule.Resources) == 0 || !matchesAny(rule.Verbs, res.Verb) ||
		!matchesAny(rule.Groups, res.Group) || len(rule.Names) > 0 && !slices.Contains(rule.Names, res.Name) {
		return false
	}
	// A subresource is named `resource/subresource`, and a rule naming only
	// the resource does NOT cover it: `pods` is not `pods/exec`.
	want := res.Resource
	if res.Subresource != "" {
		want += "/" + res.Subresource
	}
	return matchesAny(rule.Resources, want)
}

func matchesAny(list []string, v string) bool {
	for _, x := range list {
		if x == "*" || x == v {
			return true
		}
	}
	return false
}

// inScope reports whether an association's scope covers a request. A
// namespace scope covers only requests INSIDE one of its namespaces, so a
// cluster-wide list (`kubectl get pods -A`) and every non-resource URL fall
// outside it. A pattern may carry `*`, which AWS documents ("dev-*").
func (a eksAssociation) inScope(res *sarAttributes) bool {
	if a.AccessScope.Type == "cluster" {
		return true
	}
	if res == nil || res.Namespace == "" {
		return false
	}
	for _, pattern := range a.AccessScope.Namespaces {
		// path.Match's `*` stops at `/`, which a namespace name cannot
		// contain, so it is exactly the glob wanted here.
		if ok, err := path.Match(pattern, res.Namespace); err == nil && ok {
			return true
		}
	}
	return false
}

// decide is the authorization: allowed if any association's policy has a
// rule covering the request within that association's scope. The reason
// names what decided, or what was looked at, because a 403 from kubectl
// says only "forbidden" and the activity feed is where the why can be read.
func (e *eksAccessEntry) decide(res *sarAttributes, nonRes *sarNonResource) (bool, string) {
	if len(e.Associations) == 0 {
		return false, "access entry " + e.PrincipalArn + " has no access policy associated"
	}
	var looked []string
	for _, a := range e.Associations {
		policy, ok := eksAccessPolicies[a.PolicyArn]
		if !ok {
			continue
		}
		looked = append(looked, policy.Name+" ("+a.scopeText()+")")
		if !a.inScope(res) {
			continue
		}
		for _, rule := range policy.Rules {
			if rule.grants(res, nonRes) {
				return true, policy.Name + " (" + a.scopeText() + ") allows it"
			}
		}
	}
	return false, "no access policy of " + e.PrincipalArn + " allows it: " + strings.Join(looked, ", ")
}

func (a eksAssociation) scopeText() string {
	if a.AccessScope.Type == "cluster" {
		return "cluster"
	}
	return "namespaces " + strings.Join(a.AccessScope.Namespaces, ",")
}
