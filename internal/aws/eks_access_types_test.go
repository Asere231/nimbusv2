package aws

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func entryPath(principal string) string {
	return "/clusters/c/access-entries/" + url.PathEscape(principal)
}

func (s *Server) apiMode() {
	s.setEKSClusterFields(s.eksClusterARN("c"), map[string]any{"accessConfig": map[string]any{"authenticationMode": "API"}})
}

func TestWhatAnEntryOfANodesTypeIs(t *testing.T) {
	s, _, _ := runningCluster(t)
	s.apiMode()
	for typ, name := range nodeEntryNames {
		role := roleARN("r-" + strings.ToLower(strings.ReplaceAll(typ, "_", "-")))
		e := makeEntry(t, s, "c", role, `,"type":"`+typ+`"`)
		if groups, _ := e["kubernetesGroups"].([]any); e["type"] != typ || e["username"] != name || len(groups) != 1 || groups[0] != "system:nodes" {
			t.Errorf("%s: %v", typ, e)
		}
		policy := `{"policyArn":"` + eksPolicyPrefix + `AmazonEKSViewPolicy","accessScope":{"type":"cluster"}}`
		if typ == "EC2" {
			eksOK(t, s, "POST", entryPath(role)+"/access-policies", policy)
		} else {
			eksRefused(t, s, "POST", entryPath(role)+"/access-policies", policy, "InvalidParameterException", typ)
		}
		eksRefused(t, s, "POST", entryPath(role), `{"kubernetesGroups":["a"]}`, "InvalidParameterException", "cannot be changed")
		eksRefused(t, s, "POST", entryPath(role), `{"username":"a"}`, "InvalidParameterException", "cannot be changed")
	}
	for body, says := range map[string]string{
		`"principalArn":"` + roleARN("x") + `","type":"EC2_LINUX","kubernetesGroups":["system:masters"]`:    "kubernetesGroups cannot be given",
		`"principalArn":"` + roleARN("x") + `","type":"EC2_LINUX","username":"me"`:                          "username cannot be given",
		`"principalArn":"arn:aws:iam::000000000000:user/x","type":"EC2_LINUX"`:                              "is for an IAM role",
		`"principalArn":"arn:aws:iam::111122223333:role/x","type":"EC2_LINUX"`:                              "own account",
		`"principalArn":"` + roleARN("x") + `","type":"NOPE"`:                                               "is not one of",
		`"principalArn":"arn:aws:iam::000000000000:role/aws-service-role/eks.amazonaws.com/x"`:              "service-linked",
		`"principalArn":"arn:aws:iam::000000000000:role/aws-service-role/eks.amazonaws.com/x","type":"EC2"`: "service-linked",
	} {
		eksRefused(t, s, "POST", "/clusters/c/access-entries", "{"+body+"}", "InvalidParameterException", says)
	}
}

// A token signed on an instance with the instance's own credentials is that
// Node's, and the same role from anywhere else is nobody's.
func TestANodesRoleIsTheNodeItRunsOn(t *testing.T) {
	s, _, nodes := nodeCluster(t)
	s.apiMode()
	makeGroup(t, s, "ng", 2)
	makeRole(t, s, "r", `{"Version":"2012-10-17","Statement":[]}`)
	role := roleARN("r")
	var node *instance
	for _, i := range nodes() {
		if !i.Node.Server {
			node = i
		}
	}
	ends := time.Now().Add(time.Hour)
	signed := func(session string) string {
		raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(eksToken(sessionKeyFor(role), time.Now()), "k8s-aws-v1."))
		u, _ := url.Parse(string(raw))
		q := u.Query()
		if session != "" {
			q.Set("X-Amz-Security-Token", s.sessionTokenFor(role, session, ends))
		}
		u.RawQuery = q.Encode()
		return "k8s-aws-v1." + base64.RawURLEncoding.EncodeToString([]byte(u.String()))
	}
	got := reviewToken(t, s, "c", signed(s.instanceSession(role, node.InstanceID)))
	if !got.Authenticated || got.User.Username != "system:node:"+node.PrivateDNS || !slices.Equal(got.User.Groups, []string{"system:nodes"}) {
		t.Errorf("on the node: %+v", got)
	}
	mine := s.instanceSession(role, node.InstanceID)
	refused := func(why, says string) {
		t.Helper()
		if got := reviewToken(t, s, "c", signed(mine)); got.Authenticated || !strings.Contains(got.Error, says) {
			t.Errorf("%s: %+v", why, got)
		}
	}
	ends = time.Now().Add(-time.Minute)
	refused("a session that has ended", "expired")
	ends = time.Now().Add(time.Hour)
	change := func(f func(*instance)) { _ = updateTyped(s, node.InstanceID, f) }
	change(func(i *instance) { i.Node.Cluster = "other" })
	refused("another cluster's node", "only from an EC2 instance")
	change(func(i *instance) { i.Node.Cluster = "c"; i.State.Name = stateShuttingDown })
	refused("an instance on its way out", "only from an EC2 instance")
	change(func(i *instance) { i.Node, i.State.Name = nil, stateRunning })
	twin := *node
	twin.InstanceID = "i-twin"
	_ = s.save(&twin, typeInstance, "twin", "")
	refused("the name of one of the cluster's nodes", "only from an EC2 instance")
	_, _ = s.store.Delete("i-twin")
	own := func(name string) {
		s.setEKSClusterFields(s.eksClusterARN("c"), map[string]any{"nimbusServerNode": nodeIdentity{InstanceID: "i-server", PrivateDNS: name}})
	}
	own(node.PrivateDNS)
	refused("the name of the cluster's own node", "only from an EC2 instance")
	own("ip-9")
	change(func(i *instance) { i.Node = node.Node })
	if ok, why := authorizeAs(t, s, "c", got.User, access{verb: "list", resource: "secrets"}); ok {
		t.Errorf("a node may read every secret: %s", why)
	}
	for _, session := range []string{"", "me", node.InstanceID} {
		if got := reviewToken(t, s, "c", signed(session)); got.Authenticated || !strings.Contains(got.Error, "only from an EC2 instance") {
			t.Errorf("session %q: %+v", session, got)
		}
	}
}

func TestEKSMakesTheEntryOfAManagedNodesRole(t *testing.T) {
	s, _, nodes := nodeCluster(t)
	role := roleARN("r")
	makeGroup(t, s, "before", 1) // in CONFIG_MAP mode there are no entries
	s.apiMode()
	if rec, _ := restJSON(t, s, http.MethodGet, entryPath(role), ""); rec.Code != 404 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	makeGroup(t, s, "ng", 1)
	e, _ := eksOK(t, s, "GET", entryPath(role), "")["accessEntry"].(map[string]any)
	if e["type"] != entryEC2Linux {
		t.Fatalf("%v", e)
	}
	eksOK(t, s, "POST", "/clusters/c/fargate-profiles", `{"fargateProfileName":"f","podExecutionRoleArn":"`+roleARN("pods")+`","selectors":[{"namespace":"x"}]}`)
	if e := eksOK(t, s, "GET", entryPath(roleARN("pods")), "")["accessEntry"]; at(e, "type") != entryFargate {
		t.Errorf("%v", e)
	}
	s.waitForStarts()

	// "Don't delete the access entry for a node IAM role that nodes still use."
	had := len(nodes())
	eksOK(t, s, "DELETE", entryPath(role), "")
	group := func(name string) (status, code any) {
		ng := eksOK(t, s, "GET", "/clusters/c/node-groups/"+name, "")["nodegroup"]
		if at(ng, "nimbusByEntry") != nil {
			t.Errorf("a client sees Nimbus's own field")
		}
		issues, _ := at(ng, "health", "issues").([]any)
		if len(issues) > 0 {
			code = at(issues[0], "code")
		}
		return at(ng, "status"), code
	}
	if st, code := group("ng"); st != "DEGRADED" || code != "AccessDenied" {
		t.Errorf("%v %v", st, code)
	}
	if st, _ := group("before"); st != "ACTIVE" {
		t.Errorf("a group that never had an entry is %v", st)
	}
	eksOK(t, s, "POST", "/clusters/c/node-groups/ng/update-config", `{"scalingConfig":{"desiredSize":3}}`)
	s.waitForStarts()
	if n := len(nodes()); n != had {
		t.Errorf("%d nodes became %d with no entry", had, n)
	}
	// Nor is one that is ended replaced.
	for _, i := range nodes() {
		if i.Node.Nodegroup == "ng" {
			s.changeNode(i.InstanceID, "TerminateInstances")
			break
		}
	}
	if st, code := group("ng"); st != "DEGRADED" || code != "AccessDenied" || len(nodes()) != had-1 {
		t.Errorf("a node ended with no entry: %v %v, %d nodes", st, code, len(nodes()))
	}
	makeEntry(t, s, "c", role, `,"type":"EC2_LINUX"`)
	s.waitForStarts()
	if st, _ := group("ng"); st != "ACTIVE" || len(nodes()) != had+2 {
		t.Errorf("with the entry back: %v, %d nodes", st, len(nodes()))
	}
	// A person's kind of entry does not let a node in.
	eksOK(t, s, "DELETE", entryPath(role), "")
	makeEntry(t, s, "c", role, "")
	if st, code := group("ng"); st != "DEGRADED" || code != "AccessDenied" {
		t.Errorf("%v %v", st, code)
	}
}
