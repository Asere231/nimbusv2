package azure

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Asere231/nimbusv2/internal/csi"
	"github.com/Asere231/nimbusv2/internal/engines/k3s"
)

// Azure Files in AKS. A cluster has the driver file.csi.azure.com, and pods use
// it in three ways: a claim of a class that makes a share for it, a volume
// somebody wrote for a share that is there, and a volume written in the pod.
//
// Real AKS runs the driver in the cluster. Here Nimbus is the driver. The half
// that a node has is internal/csi, over the bridge in k3s/plugin.go; the half
// that makes shares reads the claims through the cluster's own API.

const (
	filesDriver      = "file.csi.azure.com"
	provisionedBy    = "pv.kubernetes.io/provisioned-by"
	storageProvision = "volume.kubernetes.io/storage-provisioner"
	selectedNode     = "volume.kubernetes.io/selected-node"
	filesPoll        = 2 * time.Second
)

// aksFiles is what this process has done for the clusters.
type aksFiles struct {
	mu    sync.Mutex
	ready map[string]bool               // clusters that have the classes, by API port as well
	nodes map[string]context.CancelFunc // the nodes that have the driver, by container
	said  map[string]string             // what a claim was last told
}

// keepFileDriver has every cluster's nodes and claims served.
func (s *Server) keepFileDriver(ctx context.Context) {
	tick := time.NewTicker(filesPoll)
	defer tick.Stop()
	for {
		s.fileDriverPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) fileDriverPass(ctx context.Context) {
	have := map[string]bool{}
	for _, cl := range s.k3s.All() {
		var body map[string]any
		if len(cl.Kubeconfig) == 0 || !s.read(cl.ResourceID, &body) || s.isDeleting(cl.ResourceID) {
			continue
		}
		nodes := s.k3s.NodeContainers(cl.ResourceID)
		if len(nodes) == 0 { // it changes: what its nodes have stays
			for _, n := range append([]string{cl.Container}, cl.Agents...) {
				have[n] = true
			}
			continue
		}
		if objAt(body, "properties", "storageProfile", "fileCSIDriver")["enabled"] == false {
			for _, n := range nodes {
				if s.dropFileNode(n) {
					_ = s.k3s.StopPlugin(ctx, n, filesDriver)
				}
			}
			continue
		}
		if err := s.fileClasses(ctx, cl); err != nil {
			continue // its API does not answer; the next pass asks again
		}
		for _, n := range nodes {
			have[n] = true
			s.fileNode(ctx, cl, n)
		}
		s.fileClaims(ctx, cl, str(objAt(body, "properties")["nodeResourceGroup"]), str(body["location"]))
	}
	s.aksFiles.mu.Lock()
	defer s.aksFiles.mu.Unlock()
	for n, stop := range s.aksFiles.nodes {
		if !have[n] {
			stop()
			delete(s.aksFiles.nodes, n)
		}
	}
}

func (s *Server) dropFileNode(container string) bool {
	s.aksFiles.mu.Lock()
	defer s.aksFiles.mu.Unlock()
	stop := s.aksFiles.nodes[container]
	if stop != nil {
		stop()
		delete(s.aksFiles.nodes, container)
	}
	return stop != nil
}

// fileClasses puts into a cluster what AKS has in each: the driver's record and
// the classes for shares.
func (s *Server) fileClasses(ctx context.Context, cl *k3s.Cluster) error {
	k := cl.ResourceID + "|" + strconv.Itoa(cl.Port)
	s.aksFiles.mu.Lock()
	done := s.aksFiles.ready[k]
	s.aksFiles.mu.Unlock()
	if done {
		return nil
	}
	objects := []struct {
		path string
		body map[string]any
	}{{"/apis/storage.k8s.io/v1/csidrivers", map[string]any{
		"apiVersion": "storage.k8s.io/v1", "kind": "CSIDriver", "metadata": map[string]any{"name": filesDriver},
		"spec": map[string]any{"attachRequired": false, "podInfoOnMount": true, "fsGroupPolicy": "ReadWriteOnceWithFSType",
			"volumeLifecycleModes": []string{"Persistent", "Ephemeral"}},
	}}}
	for name, sku := range map[string]string{"azurefile": "Standard_LRS", "azurefile-csi": "Standard_LRS",
		"azurefile-premium": "Premium_LRS", "azurefile-csi-premium": "Premium_LRS"} {
		objects = append(objects, struct {
			path string
			body map[string]any
		}{"/apis/storage.k8s.io/v1/storageclasses", map[string]any{
			"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
			"metadata":    map[string]any{"name": name, "labels": map[string]any{"kubernetes.io/cluster-service": "true"}},
			"provisioner": filesDriver, "parameters": map[string]any{"skuName": sku},
			"mountOptions":  []string{"mfsymlinks", "actimeo=30", "nosharesock"},
			"reclaimPolicy": "Delete", "volumeBindingMode": "Immediate", "allowVolumeExpansion": true,
		}})
	}
	for _, o := range objects {
		if err := s.k3s.Call(ctx, cl, http.MethodPost, o.path, o.body, nil); err != nil && !kubeSaid(err, http.StatusConflict) {
			return err
		}
	}
	s.aksFiles.mu.Lock()
	defer s.aksFiles.mu.Unlock()
	if s.aksFiles.ready == nil {
		s.aksFiles.ready = map[string]bool{}
	}
	s.aksFiles.ready[k] = true
	return nil
}

func kubeSaid(err error, status int) bool {
	var said *k3s.APIError
	return errors.As(err, &said) && said.Status == status
}

// fileNode gives a node the driver, and gives it back when the node was started
// again.
func (s *Server) fileNode(ctx context.Context, cl *k3s.Cluster, container string) {
	s.aksFiles.mu.Lock()
	defer s.aksFiles.mu.Unlock()
	if s.aksFiles.nodes[container] != nil {
		return
	}
	if s.aksFiles.nodes == nil {
		s.aksFiles.nodes = map[string]context.CancelFunc{}
	}
	ctx, cancel := context.WithCancel(ctx)
	s.aksFiles.nodes[container] = cancel
	go func() {
		defer func() {
			// The next pass may try again, unless somebody took it away.
			s.aksFiles.mu.Lock()
			defer s.aksFiles.mu.Unlock()
			if ctx.Err() == nil {
				delete(s.aksFiles.nodes, container)
			}
			cancel()
		}()
		c, err := s.docker.Inspect(ctx, container)
		if err != nil {
			return
		}
		node := s.fileDriverOn(cl.ResourceID, container, c.Hostname)
		if err := s.k3s.ServePlugin(ctx, container, filesDriver, func(ctx context.Context, conn net.Conn) { node.Serve(ctx, conn) }); err != nil && ctx.Err() == nil {
			log.Printf("azure: %s: %v", container, err)
		}
	}()
}

func (s *Server) fileDriverOn(cluster, container, name string) csi.Node {
	run := func(ctx context.Context, script, stdin string, args ...string) error {
		var errs strings.Builder
		code, err := s.docker.ExecStream(ctx, container, strings.NewReader(stdin), &errs, &errs, append([]string{"sh", "-c", script, "sh"}, args...)...)
		if err == nil && code != 0 {
			err = errors.New(strings.TrimSpace(errs.String()))
		}
		return err
	}
	mount := func(ctx context.Context, v csi.Volume, at string) error {
		m, err := s.shareOfVolume(ctx, cluster, v)
		if err != nil {
			return err
		}
		return run(ctx, mountInNode, m.what+"\n"+m.options+"\n", at, m.kind, m.mode)
	}
	return csi.Node{
		Driver: filesDriver, Version: "v1.34.0", ID: name, Endpoint: k3s.PluginEndpoint(filesDriver),
		Stage: func(ctx context.Context, v csi.Volume) error { return mount(ctx, v, v.Staging) },
		Publish: func(ctx context.Context, v csi.Volume) error {
			if v.Staging != "" {
				return run(ctx, bindInNode, "", v.Staging, v.Target, strconv.FormatBool(v.ReadOnly))
			}
			if v.ReadOnly {
				v.Flags = append(v.Flags, "ro")
			}
			return mount(ctx, v, v.Target)
		},
		Unstage:   func(ctx context.Context, p string) error { return run(ctx, unmountInNode, "", p) },
		Unpublish: func(ctx context.Context, p string) error { return run(ctx, unmountInNode, "", p) },
	}
}

// The commands of a node. What is mounted and how comes on the standard input,
// as the account's key is in it. They may be asked twice for one thing.
const (
	mountInNode = `IFS= read -r what; IFS= read -r how
ip=$(awk '$2=="host.docker.internal" && $1 !~ /:/ {print $1; exit}' /etc/hosts)
[ -n "$ip" ] || { echo "this node does not know where Nimbus is"; exit 1; }
mountpoint -q "$1" && exit 0
mkdir -p "$1" || exit 1
case $2 in cifs) from="//$ip/$what";; *) from="$ip:/$what";; esac
mount -t "$2" -o "$how,addr=$ip" "$from" "$1" 2>&1 | sed 's/password=[^,]*/password=***/g' >&2
mountpoint -q "$1" || exit 1
[ -z "$3" ] || chmod "$3" "$1"; exit 0`
	bindInNode = `mountpoint -q "$2" && exit 0
mkdir -p "$2" && mount --bind "$1" "$2" || exit 1
[ "$3" = false ] || mount -o remount,bind,ro "$2" || { umount "$2"; exit 1; }`
	unmountInNode = `if mountpoint -q "$1"; then umount "$1" || umount -l "$1" || exit 1; fi
[ ! -d "$1" ] || rmdir "$1"`
)

// nodeMount is a share as a node mounts it.
type nodeMount struct{ kind, what, options, mode string }

// shareOfVolume finds the share a volume names. Where it is said depends on who
// wrote the volume: its attributes, its secret, or its id, which has the group,
// the account and the share with a # between.
func (s *Server) shareOfVolume(ctx context.Context, cluster string, v csi.Volume) (nodeMount, error) {
	// What the kubelet says of the pod is under names of its own, in this one
	// spelling. The rest is the volume's, whose names have no case.
	const said = "csi.storage.k8s.io/"
	at, inPod, podSpace := map[string]string{}, v.Context[said+"ephemeral"] == "true", v.Context[said+"pod.namespace"]
	for k, val := range v.Context {
		low := strings.ToLower(k)
		if strings.HasPrefix(low, said) {
			continue
		}
		if _, twice := at[low]; twice {
			return nodeMount{}, &csi.Error{Code: 3, Text: "the volume says " + low + " twice"}
		}
		at[low] = val
	}
	id := strings.Split(v.ID, "#")
	part := func(i int) string {
		if len(id) >= 3 {
			return id[i]
		}
		return ""
	}
	first := func(of ...string) string {
		for _, o := range of {
			if o != "" {
				return o
			}
		}
		return ""
	}
	overNFS := eq(at["protocol"], "nfs") || v.FSType == "nfs"
	if inPod {
		id = nil                                // which the kubelet made up
		if at["secretname"] == "" && !overNFS { // whoever may write a pod is not whoever may use the cluster's identity
			return nodeMount{}, &csi.Error{Code: 3, Text: "a volume in a pod needs secretName, a secret of the pod's namespace"}
		}
	}
	share := first(at["sharename"], part(2))
	account := first(at["storageaccount"], v.Secrets["azurestorageaccountname"], part(1))
	key := v.Secrets["azurestorageaccountkey"]
	if name := at["secretname"]; key == "" && name != "" && !overNFS {
		ns := first(at["secretnamespace"], podSpace, "default")
		if inPod {
			ns = podSpace // or a pod could have another's
		}
		had, err := s.kubeSecret(ctx, cluster, ns, name)
		if err != nil {
			return nodeMount{}, fmt.Errorf("the secret %s of the namespace %s: %w", name, ns, err)
		}
		key = had["azurestorageaccountkey"]
		account = first(at["storageaccount"], had["azurestorageaccountname"], account)
		if inPod && key == "" {
			return nodeMount{}, &csi.Error{Code: 3, Text: "the secret " + name + " has no azurestorageaccountkey"}
		}
	}
	if share == "" || account == "" {
		return nodeMount{}, &csi.Error{Code: 3, Text: "the volume does not say which share of which storage account it is: shareName, and storageAccount or a secret with azurestorageaccountname"}
	}
	if strings.ContainsAny(account+share, "/\\,\n ") {
		return nodeMount{}, &csi.Error{Code: 3, Text: "the name of the share or its account is not one"}
	}
	if overNFS {
		return s.exportOfVolume(account, share, at, v)
	}
	if key == "" {
		var err error
		if key, err = s.clusterReadsKey(cluster, account); err != nil {
			return nodeMount{}, err
		}
	}
	flags := strings.Join(append([]string{at["mountoptions"]}, v.Flags...), ",") // where one in a pod has them
	if bad := badMountOption(strings.Join(slices.DeleteFunc(strings.Split(flags, ","), func(o string) bool { return o == "ro" }), ",")); bad != "" {
		return nodeMount{}, &csi.Error{Code: 3, Text: fmt.Sprintf("the mount option '%s' is not one Nimbus passes on. It knows: %s", bad, strings.Join(shareOptions, ", "))}
	}
	o, err := s.smbOptions(account, key, share, flags)
	if err != nil {
		return nodeMount{}, err
	}
	what := share
	if f := first(at["foldername"]); f != "" {
		if !goodSubPath(f) {
			return nodeMount{}, &csi.Error{Code: 3, Text: "folderName is not a path in the share"}
		}
		what += path.Clean("/" + f)
	}
	return nodeMount{kind: "cifs", what: what, options: o}, nil
}

// exportOfVolume is shareOfVolume for a share that has NFS. There is no key: who
// reaches the server may mount it, as on Azure.
func (s *Server) exportOfVolume(account, share string, at map[string]string, v csi.Volume) (nodeMount, error) {
	flags := strings.Join(append([]string{at["mountoptions"]}, v.Flags...), ",")
	if bad := badOption(flags, nfsOptions); bad != "" {
		return nodeMount{}, &csi.Error{Code: 3, Text: fmt.Sprintf("the mount option '%s' is not one Nimbus passes on. It knows: %s", bad, strings.Join(nfsOptions, ", "))}
	}
	o, err := s.nfsMountOptions(account, share, flags)
	if err != nil {
		return nodeMount{}, err
	}
	m := nodeMount{kind: "nfs4", what: account + "/" + share, options: o, mode: "0777"}
	if f := at["foldername"]; f != "" {
		if !goodSubPath(f) {
			return nodeMount{}, &csi.Error{Code: 3, Text: "folderName is not a path in the share"}
		}
		m.what += path.Clean("/" + f)
	}
	if p, said := at["mountpermissions"]; said {
		if n, err := strconv.ParseUint(p, 8, 16); err != nil || n > 0o7777 {
			return nodeMount{}, &csi.Error{Code: 3, Text: "mountPermissions is a mode in octal digits, such as 0777"}
		} else if m.mode = p; n == 0 {
			m.mode = "" // as it is
		}
	}
	return m, nil
}

func (s *Server) kubeSecret(ctx context.Context, cluster, ns, name string) (map[string]string, error) {
	cl := s.k3s.Get(cluster)
	if cl == nil {
		return nil, errors.New("the cluster is not running")
	}
	var secret struct {
		Data map[string][]byte `json:"data"`
	}
	if err := s.k3s.Call(ctx, cl, http.MethodGet, "/api/v1/namespaces/"+url.PathEscape(ns)+"/secrets/"+url.PathEscape(name), nil, &secret); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for k, v := range secret.Data {
		out[k] = strings.TrimSpace(string(v))
	}
	return out, nil
}

// clusterReadsKey is the key of an account for a volume without a secret, which
// the driver asks ARM for as the cluster.
func (s *Server) clusterReadsKey(cluster, account string) (string, error) {
	id := s.storageAccountID(account)
	if id == "" {
		return "", fmt.Errorf("there is no storage account '%s' here", account)
	}
	if err := s.clusterMay(cluster, id, "Microsoft.Storage/storageAccounts/listKeys/action"); err != nil {
		return "", err
	}
	keys := s.storage.SMB().Secrets(account)
	if len(keys) == 0 {
		return "", fmt.Errorf("the storage account '%s' does not take its keys", account)
	}
	return keys[0], nil
}

// clusterMay asks whether a cluster's identities may do something to what is
// not in its own node resource group, where they may do all.
func (s *Server) clusterMay(cluster, resource, action string) error {
	var body map[string]any
	if !s.read(cluster, &body) {
		return errors.New("the cluster is gone")
	}
	if t, ok := parseTarget(resource); !s.cfg.EnforceIAM || ok && t.ResourceGroup != "" &&
		s.isNodeGroupOf("/subscriptions/"+t.Subscription+"/resourceGroups/"+t.ResourceGroup, cluster) {
		return nil
	}
	why := ""
	for _, principal := range []string{str(objAt(body, "identity")["principalId"]), str(objAt(body, "properties", "identityProfile", "kubeletidentity")["objectId"])} {
		if principal == "" {
			continue
		}
		c := s.ExplainOne(principal, action, resource)
		if c.Allowed {
			return nil
		}
		why = c.Reason
	}
	return fmt.Errorf("the cluster's identity may not perform %s on %s: %s", action, resource, why)
}

// --- the claims -------------------------------------------------------------

type kubeMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	UID               string            `json:"uid"`
	ResourceVersion   string            `json:"resourceVersion"`
	Annotations       map[string]string `json:"annotations"`
	DeletionTimestamp string            `json:"deletionTimestamp"`
}

type kubeClaim struct {
	Metadata kubeMeta `json:"metadata"`
	Spec     struct {
		Class     *string  `json:"storageClassName"`
		Volume    string   `json:"volumeName"`
		Modes     []string `json:"accessModes"`
		Mode      string   `json:"volumeMode"`
		Resources struct {
			Requests map[string]string `json:"requests"`
		} `json:"resources"`
	} `json:"spec"`
	Status struct {
		Phase    string            `json:"phase"`
		Capacity map[string]string `json:"capacity"`
	} `json:"status"`
}

type kubeVolume struct {
	Metadata kubeMeta `json:"metadata"`
	Spec     struct {
		Reclaim string `json:"persistentVolumeReclaimPolicy"`
		CSI     *struct {
			Driver string `json:"driver"`
			Handle string `json:"volumeHandle"`
		} `json:"csi"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type kubeClass struct {
	Metadata    kubeMeta          `json:"metadata"`
	Provisioner string            `json:"provisioner"`
	Parameters  map[string]string `json:"parameters"`
	Reclaim     string            `json:"reclaimPolicy"`
	Options     []string          `json:"mountOptions"`
	Binding     string            `json:"volumeBindingMode"`
	Expand      bool              `json:"allowVolumeExpansion"`
}

func (s *Server) fileClaims(ctx context.Context, cl *k3s.Cluster, group, location string) {
	var claims struct{ Items []kubeClaim }
	var volumes struct{ Items []kubeVolume }
	if s.k3s.Call(ctx, cl, http.MethodGet, "/api/v1/persistentvolumeclaims", nil, &claims) != nil ||
		s.k3s.Call(ctx, cl, http.MethodGet, "/api/v1/persistentvolumes", nil, &volumes) != nil {
		return
	}
	for _, v := range volumes.Items {
		if v.Spec.CSI != nil && v.Spec.CSI.Driver == filesDriver && v.Metadata.Annotations[provisionedBy] == filesDriver &&
			v.Status.Phase == "Released" && v.Spec.Reclaim == "Delete" && v.Metadata.DeletionTimestamp == "" {
			if err := s.removeFileVolume(ctx, cl, v); err != nil {
				s.tellClaim(ctx, cl, "PersistentVolume", v.Metadata, "VolumeFailedDelete", err)
			}
		}
	}
	ours := slices.DeleteFunc(claims.Items, func(c kubeClaim) bool {
		return c.Metadata.Annotations[storageProvision] != filesDriver || c.Metadata.DeletionTimestamp != "" || c.Spec.Class == nil
	})
	if len(ours) == 0 {
		return
	}
	var classes struct{ Items []kubeClass }
	if s.k3s.Call(ctx, cl, http.MethodGet, "/apis/storage.k8s.io/v1/storageclasses", nil, &classes) != nil {
		return
	}
	for _, c := range ours {
		i := slices.IndexFunc(classes.Items, func(k kubeClass) bool {
			return k.Metadata.Name == *c.Spec.Class && k.Provisioner == filesDriver
		})
		if i < 0 {
			continue
		}
		class := classes.Items[i]
		switch {
		case c.Spec.Volume == "" && c.Status.Phase == "Pending" && (class.Binding != "WaitForFirstConsumer" || c.Metadata.Annotations[selectedNode] != ""):
			if err := s.makeFileVolume(ctx, cl, c, class, group, location); err != nil {
				s.tellClaim(ctx, cl, "PersistentVolumeClaim", c.Metadata, "ProvisioningFailed", err)
			}
		case c.Spec.Volume != "" && c.Status.Phase == "Bound" && class.Expand:
			if err := s.growFileVolume(ctx, cl, c, volumes.Items); err != nil {
				s.tellClaim(ctx, cl, "PersistentVolumeClaim", c.Metadata, "VolumeResizeFailed", err)
			}
		}
	}
}

// makeFileVolume makes the share of a claim, in an account of the node resource
// group unless the class names one, and the volume that is that share.
func (s *Server) makeFileVolume(ctx context.Context, cl *k3s.Cluster, c kubeClaim, class kubeClass, group, location string) error {
	p := map[string]string{}
	for k, v := range class.Parameters {
		k = strings.ToLower(k)
		if !slices.Contains([]string{"skuname", "storageaccounttype", "storageaccount", "resourcegroup", "location", "protocol", "sharename", "secretnamespace", "secretname", "rootsquashtype", "mountpermissions"}, k) {
			return fmt.Errorf("the class %s has the parameter %s, which Nimbus does not know", class.Metadata.Name, k)
		}
		p[k] = v
	}
	size, err := gibibytes(c.Spec.Resources.Requests["storage"])
	if err != nil {
		return err
	}
	if c.Spec.Mode == "Block" {
		return errors.New("a file share is not a block device")
	}
	overNFS := eq(p["protocol"], "nfs")
	if q := p["protocol"]; q != "" && !eq(q, "smb") && !overNFS {
		return fmt.Errorf("the protocol %s is not one a file share has", q)
	}
	sku := p["skuname"]
	if sku == "" {
		sku = p["storageaccounttype"]
	}
	if sku == "" {
		if sku = "Standard_LRS"; overNFS {
			sku = "Premium_LRS"
		}
	}
	sub, _, _ := strings.Cut(strings.TrimPrefix(cl.ResourceID, "/subscriptions/"), "/")
	if p["resourcegroup"] != "" {
		group = p["resourcegroup"]
	}
	if p["location"] != "" {
		location = p["location"]
	}
	premium := strings.HasPrefix(strings.ToLower(sku), "premium")
	if premium {
		size = max(size, 100) // the smallest a premium share is
	}
	account := p["storageaccount"]
	if account == "" {
		seed := cl.ResourceID + "|" + group + "|" + sku + "|" + location
		if overNFS {
			seed += "|nfs" // which an account that insists on HTTPS cannot have
		}
		sum := sha256.Sum256([]byte(strings.ToLower(seed)))
		account = "f" + hex.EncodeToString(sum[:])[:23]
	}
	id := "/subscriptions/" + sub + "/resourceGroups/" + group + "/providers/Microsoft.Storage/storageAccounts/" + account
	if err := s.clusterMay(cl.ResourceID, id, "Microsoft.Storage/storageAccounts/write"); err != nil {
		return err
	}
	t := target{ID: cl.ResourceID}
	if !s.store.Exists(id) {
		if p["storageaccount"] != "" {
			return fmt.Errorf("there is no storage account '%s' in the resource group %s", account, group)
		}
		kind := "StorageV2"
		if premium {
			kind = "FileStorage"
		}
		if err := s.putFor(t, id, map[string]any{"location": location, "kind": kind, "sku": map[string]any{"name": sku},
			"properties": map[string]any{"supportsHttpsTrafficOnly": !overNFS},
			"tags":       map[string]any{"k8s-azure-created-by": "azure"}}); err != nil {
			return err
		}
	}
	share := p["sharename"]
	if share == "" {
		share = "pvc-" + c.Metadata.UID
	}
	props := map[string]any{"shareQuota": size}
	if overNFS {
		props["enabledProtocols"] = "NFS"
		if p["rootsquashtype"] != "" {
			props["rootSquash"] = p["rootsquashtype"]
		}
	}
	if err := s.putFor(t, id+"/fileServices/default/shares/"+share, map[string]any{"properties": props}); err != nil {
		return err
	}
	key, err := s.clusterReadsKey(cl.ResourceID, account)
	if err != nil {
		return err
	}

	ns := c.Metadata.Namespace
	if p["secretnamespace"] != "" {
		ns = p["secretnamespace"]
	}
	secret := p["secretname"]
	if secret == "" {
		secret = "azure-storage-account-" + account + "-secret"
	}
	source := map[string]any{"driver": filesDriver}
	data := map[string]any{"azurestorageaccountname": base64.StdEncoding.EncodeToString([]byte(account)),
		"azurestorageaccountkey": base64.StdEncoding.EncodeToString([]byte(key))}
	if !overNFS {
		if err := s.k3s.Call(ctx, cl, http.MethodPost, "/api/v1/namespaces/"+ns+"/secrets", map[string]any{
			"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "metadata": map[string]any{"name": secret}, "data": data}, nil); err != nil && !kubeSaid(err, http.StatusConflict) {
			return err
		}
		source["nodeStageSecretRef"] = map[string]any{"name": secret, "namespace": ns}
	}
	name := "pvc-" + c.Metadata.UID
	attributes := maps.Clone(class.Parameters)
	if attributes == nil {
		attributes = map[string]string{}
	}
	attributes["csi.storage.k8s.io/pvc/name"], attributes["csi.storage.k8s.io/pvc/namespace"], attributes["csi.storage.k8s.io/pv/name"] = c.Metadata.Name, c.Metadata.Namespace, name
	attributes["secretnamespace"] = ns
	source["volumeHandle"], source["volumeAttributes"] = group+"#"+account+"#"+share+"#"+name+"#"+"#"+ns, attributes
	err = s.k3s.Call(ctx, cl, http.MethodPost, "/api/v1/persistentvolumes", map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolume",
		"metadata": map[string]any{"name": name, "annotations": map[string]any{provisionedBy: filesDriver}},
		"spec": map[string]any{
			"capacity": map[string]any{"storage": fmt.Sprintf("%dGi", size)}, "accessModes": c.Spec.Modes,
			"persistentVolumeReclaimPolicy": class.Reclaim, "storageClassName": class.Metadata.Name,
			"mountOptions": class.Options, "volumeMode": "Filesystem",
			"claimRef": map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "name": c.Metadata.Name,
				"namespace": c.Metadata.Namespace, "uid": c.Metadata.UID, "resourceVersion": c.Metadata.ResourceVersion},
			"csi": source,
		},
	}, nil)
	if kubeSaid(err, http.StatusConflict) {
		return nil
	}
	return err
}

// putFor writes a resource for a cluster and waits until it is made.
func (s *Server) putFor(t target, id string, body map[string]any) error {
	status, raw, err := s.putInternal(t, id, "", body)
	if err != nil {
		return err
	}
	if status >= 400 {
		return errors.New(armMessage(raw))
	}
	return nil
}

// removeFileVolume removes the share of a volume whose claim is gone, and then
// the volume.
func (s *Server) removeFileVolume(ctx context.Context, cl *k3s.Cluster, v kubeVolume) error {
	part := strings.Split(v.Spec.CSI.Handle, "#")
	if len(part) < 3 {
		return fmt.Errorf("the volume's id %s names no share", v.Spec.CSI.Handle)
	}
	if id := s.storageAccountID(part[1]); id != "" {
		share := id + "/fileServices/default/shares/" + part[2]
		if err := s.clusterMay(cl.ResourceID, id, "Microsoft.Storage/storageAccounts/fileServices/shares/delete"); err != nil {
			return err
		}
		if err := s.deleteAs(target{ID: cl.ResourceID}, share); err != nil {
			return err
		}
	}
	err := s.k3s.Call(ctx, cl, http.MethodDelete, "/api/v1/persistentvolumes/"+v.Metadata.Name, nil, nil)
	if kubeSaid(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// growFileVolume gives a share the size its claim asks for now.
func (s *Server) growFileVolume(ctx context.Context, cl *k3s.Cluster, c kubeClaim, volumes []kubeVolume) error {
	want, err := gibibytes(c.Spec.Resources.Requests["storage"])
	if err != nil {
		return err
	}
	has, err := gibibytes(c.Status.Capacity["storage"])
	if err != nil || want <= has {
		return err
	}
	i := slices.IndexFunc(volumes, func(v kubeVolume) bool { return v.Metadata.Name == c.Spec.Volume })
	if i < 0 || volumes[i].Spec.CSI == nil || volumes[i].Spec.CSI.Driver != filesDriver {
		return nil
	}
	part := strings.Split(volumes[i].Spec.CSI.Handle, "#")
	if len(part) < 3 {
		return nil
	}
	id := s.storageAccountID(part[1]) + "/fileServices/default/shares/" + part[2]
	body := s.storedBody(id)
	if body == nil {
		return fmt.Errorf("the share %s is gone", part[2])
	}
	if err := s.clusterMay(cl.ResourceID, id, "Microsoft.Storage/storageAccounts/fileServices/shares/write"); err != nil {
		return err
	}
	objAt(body, "properties")["shareQuota"] = want
	if err := s.putFor(target{ID: cl.ResourceID}, id, body); err != nil {
		return err
	}
	now := map[string]any{"storage": fmt.Sprintf("%dGi", want)}
	if err := s.k3s.Call(ctx, cl, http.MethodPatch, "/api/v1/persistentvolumes/"+c.Spec.Volume, map[string]any{"spec": map[string]any{"capacity": now}}, nil); err != nil {
		return err
	}
	return s.k3s.Call(ctx, cl, http.MethodPatch, "/api/v1/namespaces/"+c.Metadata.Namespace+"/persistentvolumeclaims/"+c.Metadata.Name+"/status",
		map[string]any{"status": map[string]any{"capacity": now}}, nil)
}

// tellClaim says what went wrong where kubectl describe shows it, once.
func (s *Server) tellClaim(ctx context.Context, cl *k3s.Cluster, kind string, about kubeMeta, reason string, err error) {
	if ctx.Err() != nil {
		return
	}
	s.aksFiles.mu.Lock()
	if s.aksFiles.said == nil {
		s.aksFiles.said = map[string]string{}
	}
	same := s.aksFiles.said[about.UID] == err.Error()
	s.aksFiles.said[about.UID] = err.Error()
	s.aksFiles.mu.Unlock()
	if same {
		return
	}
	ns := about.Namespace
	if ns == "" {
		ns = "default"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_ = s.k3s.Call(ctx, cl, http.MethodPost, "/api/v1/namespaces/"+ns+"/events", map[string]any{
		"apiVersion": "v1", "kind": "Event", "metadata": map[string]any{"generateName": about.Name + "-"},
		"involvedObject": map[string]any{"kind": kind, "apiVersion": "v1", "name": about.Name, "namespace": about.Namespace, "uid": about.UID},
		"reason":         reason, "message": err.Error(), "type": "Warning", "count": 1,
		"firstTimestamp": now, "lastTimestamp": now, "source": map[string]any{"component": filesDriver},
	}, nil)
}

// gibibytes reads a Kubernetes quantity, rounded up to what a share is counted
// in.
func gibibytes(q string) (int, error) {
	number := strings.TrimRight(q, "KMGTPEikmn")
	unit, ok := map[string]float64{"": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15,
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "m": 1e-3}[q[len(number):]]
	n, err := strconv.ParseFloat(number, 64)
	if err != nil || !ok || !(n > 0) || n*unit > 1<<50 {
		return 0, fmt.Errorf("the size '%s' is not one a share can have", q)
	}
	size := n * unit / (1 << 30)
	whole := int(size)
	if float64(whole) < size {
		whole++
	}
	return whole, nil
}
