package aws

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Access entries that are not for people: the types for the roles of nodes.
//
// Such an entry takes no groups, no username and, but for EC2, no policy. EKS
// fills them in: the caller is the Node it runs on, in the group system:nodes,
// and Kubernetes' own Node authorizer then lets it touch what is on that Node
// and nothing else (docs.aws.amazon.com/eks, "Create access entries", read
// 2026-12-27).
//
// EKS makes the entry itself for a managed node group and a Fargate profile. If
// somebody deletes it on a cluster in API mode, no new node of that role joins,
// and that decides here too. What does not follow is that the nodes there are
// become NotReady: a k3s node has a certificate of the cluster's own.

const (
	entryStandard = "STANDARD"
	entryEC2Linux = "EC2_LINUX"
	entryFargate  = "FARGATE_LINUX"
)

// nodeEntryNames are the usernames EKS gives each type. HYPERPOD_LINUX is on no
// row of its table; the group is documented for it, and the name is taken from
// HYBRID_LINUX beside it.
var nodeEntryNames = map[string]string{
	entryEC2Linux:    "system:node:{{EC2PrivateDNSName}}",
	"EC2_WINDOWS":    "system:node:{{EC2PrivateDNSName}}",
	"EC2":            "system:node:{{SessionName}}",
	entryFargate:     "system:node:{{SessionName}}",
	"HYBRID_LINUX":   "system:node:{{SessionName}}",
	"HYPERPOD_LINUX": "system:node:{{SessionName}}",
}

var roleARNShape = regexp.MustCompile(`^arn:aws[a-z-]*:iam::(\d{12}):role/.+$`)

// nodeEntry checks a request for an entry of a node's type and says what name
// and groups it has.
func (s *Server) nodeEntry(typ, principal, username string, groups []string) (string, []string, *apiError) {
	name, known := nodeEntryNames[typ]
	m := roleARNShape.FindStringSubmatch(principal)
	switch {
	case !known:
		return "", nil, eksInvalid("type %s is not one of STANDARD, EC2, EC2_LINUX, EC2_WINDOWS, FARGATE_LINUX, HYBRID_LINUX and HYPERPOD_LINUX", typ)
	case m == nil:
		return "", nil, eksInvalid("an access entry of type %s is for an IAM role, and %s is none", typ, principal)
	case m[1] != s.cfg.AccountID:
		return "", nil, eksInvalid("an access entry of type %s must name a role of the cluster's own account", typ)
	case len(groups) > 0:
		return "", nil, eksInvalid("kubernetesGroups cannot be given for an access entry of type %s", typ)
	case username != "":
		return "", nil, eksInvalid("username cannot be given for an access entry of type %s", typ)
	}
	return name, []string{"system:nodes"}, nil
}

// nodeRoleARN is a node group's role as an ARN: some callers give its name.
func (s *Server) nodeRoleARN(role string) string {
	if strings.HasPrefix(role, "arn:") || role == "" {
		return role
	}
	return "arn:aws:iam::" + s.cfg.AccountID + ":role/" + role
}

// ensureNodeEntry gives a role the entry EKS makes for it, unless it has one,
// and says whether the cluster goes by entries at all.
func (s *Server) ensureNodeEntry(c *eksCluster, role, typ string) bool {
	role = s.nodeRoleARN(role)
	if c.mode() == authModeConfigMap || !roleARNShape.MatchString(role) {
		return false
	}
	if res, _ := s.findAccessEntry(c, role); res == nil {
		_, _ = s.putAccessEntry(c, role, "", typ, nil, nil)
	}
	return true
}

// mayJoin is why nodes of a group's role could not join, or nil. A group made
// before entries had types never had one made for it, and is let be.
func (s *Server) mayJoin(ng *eksNodegroup) error {
	c, aerr := s.loadEKSCluster(ng.ClusterName)
	if aerr != nil || !ng.ByEntry || c.mode() != authModeAPI {
		return nil
	}
	role := s.nodeRoleARN(ng.NodeRole)
	_, e := s.findAccessEntry(c, role)
	if e != nil && strings.HasPrefix(e.Type, "EC2") {
		return nil
	}
	return errNoNodeEntry{role: role, cluster: c.Name}
}

type errNoNodeEntry struct{ role, cluster string }

func (e errNoNodeEntry) Error() string {
	return "the node role " + e.role + " has no access entry of type EC2_LINUX or EC2_WINDOWS on " + e.cluster +
		", so its nodes cannot join; create one again"
}

// recheckNodeRole looks again at the groups of a role whose entry came or went.
// One that wanted nodes and could not have them gets them now.
func (s *Server) recheckNodeRole(c *eksCluster, principal string) {
	for _, res := range s.eksPoolResources(c.Arn) {
		if res.Type != typeEKSNodegroup {
			continue
		}
		ng, aerr := s.loadNodegroup(c.Name, res.Name)
		if aerr != nil || !ng.ByEntry || s.nodeRoleARN(ng.NodeRole) != principal ||
			!slices.Contains([]string{"ACTIVE", "DEGRADED", "CREATE_FAILED"}, ng.Status) {
			continue
		}
		if err := s.mayJoin(ng); err != nil {
			s.settleNodegroup(ng.NodegroupArn, err)
			continue
		}
		s.background(func() { s.provisionNodegroup(c.Name, ng.NodegroupName) })
	}
}

// nodeOfToken is the private DNS name of the instance whose own credentials
// signed a token, or "". The instance is in the credentials (callerresource.go).
// It must be running, no other cluster's node, and the only one of that name:
// two VPCs may well use the same addresses.
func (s *Server) nodeOfToken(cluster, key, session string) string {
	q := url.Values{"X-Amz-Security-Token": {session}, "X-Amz-Credential": {key + "/"}}
	id := s.callerResource(&http.Request{Header: http.Header{}, URL: &url.URL{RawQuery: q.Encode()}})
	i, err := load(s, id, &instance{})
	if err != nil || i.State.Name != stateRunning || i.Node != nil && i.Node.Cluster != cluster {
		return ""
	}
	// The cluster's own node is no instance until a node group is lent it.
	if c, aerr := s.loadEKSCluster(cluster); aerr != nil ||
		c.ServerNode != nil && c.ServerNode.PrivateDNS == i.PrivateDNS && c.ServerNode.InstanceID != i.InstanceID {
		return ""
	}
	for _, other := range list[instance](s, typeInstance) {
		if other.InstanceID != i.InstanceID && other.PrivateDNS == i.PrivateDNS && other.State.Name != stateTerminated &&
			other.Node != nil && other.Node.Cluster == cluster {
			return ""
		}
	}
	return i.PrivateDNS
}

// isServiceLinked is whether a role is one that belongs to an AWS service.
func isServiceLinked(principal string) bool {
	return strings.Contains(principal, ":role/aws-service-role/")
}
