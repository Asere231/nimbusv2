package aws

// The rules of the EKS access policies, and nothing else.
//
// They are Amazon's, copied row for row from "Review access policy permissions"
// in the EKS user guide, by Amazon Web Services:
// https://docs.aws.amazon.com/eks/latest/userguide/access-policy-permissions.html
// (read again 2026-12-26). Changed: only the policies that have a table there,
// written in Go, with comments.
//
// Amazon gives its documentation under CC BY-SA 4.0,
// https://creativecommons.org/licenses/by-sa/4.0/, and so this file is under
// CC BY-SA 4.0 too, and not under the license of Nimbus. That is why no code of
// Nimbus's belongs here: what reads the tables is in eks_access_policies.go.

var (
	writeVerbs = []string{"create", "delete", "deletecollection", "patch", "update"}
	readVerbs  = []string{"get", "list", "watch"}
)

// Rows shared by Admin, Edit and View, in the page's wording. Each table
// below is still written out in the order the page gives it; these only
// stop the identical rows from being typed three times.
var (
	appsRead = k8sRule{Groups: []string{"apps"}, Verbs: readVerbs, Resources: []string{
		"controllerrevisions", "daemonsets", "daemonsets/status", "deployments", "deployments/scale",
		"deployments/status", "replicasets", "replicasets/scale", "replicasets/status", "statefulsets",
		"statefulsets/scale", "statefulsets/status"}}
	appsWrite = k8sRule{Groups: []string{"apps"}, Verbs: writeVerbs, Resources: []string{
		"daemonsets", "deployments", "deployments/rollback", "deployments/scale", "replicasets",
		"replicasets/scale", "statefulsets", "statefulsets/scale"}}
	hpaRead   = k8sRule{Groups: []string{"autoscaling"}, Verbs: readVerbs, Resources: []string{"horizontalpodautoscalers", "horizontalpodautoscalers/status"}}
	hpaWrite  = k8sRule{Groups: []string{"autoscaling"}, Verbs: writeVerbs, Resources: []string{"horizontalpodautoscalers"}}
	batchRead = k8sRule{Groups: []string{"batch"}, Verbs: readVerbs, Resources: []string{
		"cronjobs", "cronjobs/status", "jobs", "jobs/status"}}
	batchWrite = k8sRule{Groups: []string{"batch"}, Verbs: writeVerbs, Resources: []string{"cronjobs", "jobs"}}
	slicesRead = k8sRule{Groups: []string{"discovery.k8s.io"}, Verbs: readVerbs, Resources: []string{"endpointslices"}}
	extRead    = k8sRule{Groups: []string{"extensions"}, Verbs: readVerbs, Resources: []string{
		"daemonsets", "daemonsets/status", "deployments", "deployments/scale", "deployments/status",
		"ingresses", "ingresses/status", "networkpolicies", "replicasets", "replicasets/scale",
		"replicasets/status", "replicationcontrollers/scale"}}
	extWrite = k8sRule{Groups: []string{"extensions"}, Verbs: writeVerbs, Resources: []string{
		"daemonsets", "deployments", "deployments/rollback", "deployments/scale", "ingresses",
		"networkpolicies", "replicasets", "replicasets/scale", "replicationcontrollers/scale"}}
	netRead  = k8sRule{Groups: []string{"networking.k8s.io"}, Verbs: readVerbs, Resources: []string{"ingresses", "ingresses/status", "networkpolicies"}}
	netWrite = k8sRule{Groups: []string{"networking.k8s.io"}, Verbs: writeVerbs, Resources: []string{"ingresses", "networkpolicies"}}
	pdbRead  = k8sRule{Groups: []string{"policy"}, Verbs: readVerbs, Resources: []string{"poddisruptionbudgets", "poddisruptionbudgets/status"}}
	pdbWrite = k8sRule{Groups: []string{"policy"}, Verbs: writeVerbs, Resources: []string{"poddisruptionbudgets"}}
	coreRead = k8sRule{Groups: []string{""}, Verbs: readVerbs, Resources: []string{
		"configmaps", "endpoints", "persistentvolumeclaims", "persistentvolumeclaims/status", "pods",
		"replicationcontrollers", "replicationcontrollers/scale", "serviceaccounts", "services",
		"services/status"}}
	coreSecretsRead = k8sRule{Groups: []string{""}, Verbs: readVerbs, Resources: []string{
		"pods/attach", "pods/exec", "pods/portforward", "pods/proxy", "secrets", "services/proxy"}}
	coreWrite = k8sRule{Groups: []string{""}, Verbs: writeVerbs, Resources: []string{
		"configmaps", "events", "persistentvolumeclaims", "replicationcontrollers",
		"replicationcontrollers/scale", "secrets", "serviceaccounts", "services", "services/proxy"}}
	podsWrite = k8sRule{Groups: []string{""}, Verbs: writeVerbs, Resources: []string{
		"pods", "pods/attach", "pods/exec", "pods/portforward", "pods/proxy"}}
	impersonateSA  = k8sRule{Groups: []string{""}, Verbs: []string{"impersonate"}, Resources: []string{"serviceaccounts"}}
	coreStatusRead = k8sRule{Groups: []string{""}, Verbs: readVerbs, Resources: []string{
		"bindings", "events", "limitranges", "namespaces/status", "pods/log", "pods/status",
		"replicationcontrollers/status", "resourcequotas", "resourcequotas/status"}}
	namespacesRead = k8sRule{Groups: []string{""}, Verbs: readVerbs, Resources: []string{"namespaces"}}
)

var eksAccessPolicies = map[string]eksAccessPolicy{
	eksPolicyPrefix + "AmazonEKSClusterAdminPolicy": {Name: "AmazonEKSClusterAdminPolicy", Rules: []k8sRule{
		{Groups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"*"}},
		{NonResource: []string{"*"}, Verbs: []string{"*"}},
	}},
	eksPolicyPrefix + "AmazonEKSAdminPolicy": {Name: "AmazonEKSAdminPolicy", Rules: []k8sRule{
		appsWrite, appsRead,
		{Groups: []string{"authorization.k8s.io"}, Verbs: []string{"create"}, Resources: []string{"localsubjectaccessreviews"}},
		hpaWrite, hpaRead, batchWrite, batchRead, slicesRead, extWrite, extRead, netRead, netWrite,
		pdbWrite, pdbRead,
		{Groups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"rolebindings", "roles"},
			Verbs: []string{"create", "delete", "deletecollection", "get", "list", "patch", "update", "watch"}},
		coreRead, coreSecretsRead, coreWrite, podsWrite, impersonateSA, coreStatusRead, namespacesRead,
	}},
	eksPolicyPrefix + "AmazonEKSEditPolicy": {Name: "AmazonEKSEditPolicy", Rules: []k8sRule{
		appsWrite, appsRead, hpaRead, hpaWrite, batchWrite, batchRead, slicesRead, extWrite, extRead,
		netWrite, netRead, pdbWrite, pdbRead, namespacesRead, coreSecretsRead, impersonateSA, podsWrite,
		coreWrite, coreRead, coreStatusRead,
	}},
	eksPolicyPrefix + "AmazonEKSViewPolicy": {Name: "AmazonEKSViewPolicy", Rules: []k8sRule{
		appsRead, hpaRead, batchRead, slicesRead, extRead, netRead, pdbRead, coreRead, coreStatusRead,
		namespacesRead,
	}},

	// Added 2026-12-08 from the same page. Both tables are ONE row, which
	// is what makes them cheap to transcribe and easy to get wrong by
	// assuming they must be longer.
	//
	// AdminView reads EVERYTHING, Kubernetes Secrets included -- the page
	// says so in those words, and that is the whole difference from View,
	// whose table carefully omits secrets. A wildcard here is the page's
	// own `*`, not a Nimbus approximation.
	eksPolicyPrefix + "AmazonEKSAdminViewPolicy": {Name: "AmazonEKSAdminViewPolicy", Rules: []k8sRule{
		{Groups: []string{"*"}, Resources: []string{"*"}, Verbs: readVerbs},
	}},
	// Hybrid is `list` on `nodes` and nothing else: narrower than anything
	// else in this table, and the narrowness is the point -- it exists so
	// EKS can see a hybrid cluster's nodes. The page notes it is
	// "designated for AWS service-linked roles only and cannot be used
	// with customer-managed roles"; Nimbus has no service-linked roles, so
	// that restriction is recorded here rather than enforced, and the
	// policy is listed and associable as the other four are.
	eksPolicyPrefix + "AmazonEKSHybridPolicy": {Name: "AmazonEKSHybridPolicy", Rules: []k8sRule{
		{Groups: []string{"*"}, Resources: []string{"nodes"}, Verbs: []string{"list"}},
	}},

	// Added 2026-12-26, when the page was read again. PodIdentity is another
	// that AWS keeps for service-linked roles.
	eksPolicyPrefix + "AmazonEKSPodIdentityPolicy": {Name: "AmazonEKSPodIdentityPolicy", Rules: []k8sRule{
		{Groups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"list"}},
	}},
	eksPolicyPrefix + "AmazonEKSSecretAdminPolicy": {Name: "AmazonEKSSecretAdminPolicy", Rules: []k8sRule{
		{Groups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"*"}},
	}},
	eksPolicyPrefix + "AmazonEKSSecretReaderPolicy": {Name: "AmazonEKSSecretReaderPolicy", Rules: []k8sRule{
		{Groups: []string{""}, Resources: []string{"secrets"}, Verbs: readVerbs},
	}},
	eksPolicyPrefix + "AWSBackupFullAccessPolicyForBackup": {Name: "AWSBackupFullAccessPolicyForBackup", Rules: []k8sRule{
		{Groups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"list", "get"}},
	}},
	eksPolicyPrefix + "AWSBackupFullAccessPolicyForRestore": {Name: "AWSBackupFullAccessPolicyForRestore", Rules: []k8sRule{
		{Groups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"list", "get", "create"}},
		{Groups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"roles", "clusterroles"}, Verbs: []string{"create", "update", "escalate", "bind"}},
	}},
	eksPolicyPrefix + "AmazonEKSArgoCDPolicy": {Name: "AmazonEKSArgoCDPolicy", Rules: []k8sRule{
		{Groups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"*"}},
		{Groups: []string{""}, Resources: []string{"configmaps"}, Verbs: readVerbs},
		{Groups: []string{"argoproj.io"}, Resources: []string{"appprojects", "appprojects/finalizers", "appprojects/status"}, Verbs: []string{"*"}},
	}},
	eksPolicyPrefix + "AmazonEKSArgoCDClusterPolicy": {Name: "AmazonEKSArgoCDClusterPolicy", Rules: []k8sRule{
		{Groups: []string{""}, Resources: []string{"namespaces"}, Verbs: []string{"create", "get", "update", "patch", "delete"}},
		{Groups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: []string{"create"}},
		// The page's text names the three kinds, and a definition is named
		// after its kind's plural and group.
		{Groups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: []string{"get", "update", "patch", "delete"},
			Only: "Argo CD CRDs", Names: []string{"applications.argoproj.io", "applicationsets.argoproj.io", "appprojects.argoproj.io"}},
		{Groups: []string{""}, Resources: []string{"events"}, Verbs: []string{"get", "list", "watch", "patch", "create"}},
		{Groups: []string{"argoproj.io"}, Verbs: []string{"*"}, Resources: []string{"applications", "applications/finalizers",
			"applications/status", "applicationsets", "applicationsets/finalizers", "applicationsets/status"}},
		{Groups: []string{""}, Resources: []string{"configmaps"}, Verbs: readVerbs,
			Only: "argocd-notifications-cm", Names: []string{"argocd-notifications-cm"}},
		{Groups: []string{""}, Resources: []string{"secrets"}, Verbs: readVerbs,
			Only: "argocd-notifications-secret", Names: []string{"argocd-notifications-secret"}},
		{NonResource: []string{"/api", "/api/*", "/apis", "/apis/*"}, Verbs: []string{"get"}},
	}},

	// The page has twelve more. Ten it only describes, AmazonEKSClusterInsightsPolicy
	// and those of Auto Mode, and two (ACK and KRO) have a row about leases
	// whose names it does not give. API groups and verbs made from a sentence
	// would be a guess, so they are refused by name. testdata/iam_checked.json
	// has each with its reason.
}
