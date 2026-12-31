package azure

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/csi"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/k3s"
	"github.com/Asere231/nimbusv2/internal/engines/k3s/k3stest"
)

type filesLab struct {
	*testing.T
	s   *Server
	f   *docker.Fake
	api *k3stest.API
	cl  *k3s.Cluster
}

func newFilesLab(t *testing.T) filesLab {
	srv, s, f := newAKSTestServer(t)
	api := k3stest.New(t, f)
	rg := sub + "/resourceGroups/rg-files"
	for _, g := range []string{rg, sub + "/resourceGroups/MC_rg-files_k_eastus"} {
		do(t, srv, "PUT", g, map[string]any{"location": "eastus"})
	}
	id := rg + "/providers/Microsoft.ContainerService/managedClusters/k"
	s.store.Put(&core.Resource{Cloud: "azure", ID: id, Type: typeManagedCluster, Name: "k", ParentID: rg, Backing: "real",
		Body: []byte(`{"location":"eastus","identity":{"principalId":"me"},"properties":{"provisioningState":"Succeeded","nodeResourceGroup":"MC_rg-files_k_eastus"}}`)})
	cl := &k3s.Cluster{ResourceID: id, Name: "k", Container: "nimbus-aks-k", Port: api.Port, CA: api.CA, Cert: api.CA, Key: api.Key}
	if _, err := f.Run(context.Background(), docker.RunOptions{Name: cl.Container, Image: "k3s"}); err != nil {
		t.Fatal(err)
	}
	s.k3s.Put(cl)
	return filesLab{t, s, f, api, cl}
}

// claims has the cluster hold these and lets Nimbus see them. What it wrote is
// answered, by the path it was written to.
func (l filesLab) claims(class, claim, volume string) map[string]map[string]any {
	l.Helper()
	l.api.Objects.Store("/apis/storage.k8s.io/v1/storageclasses", `{"items":[`+class+`]}`)
	l.api.Objects.Store("/api/v1/persistentvolumeclaims", `{"items":[`+claim+`]}`)
	l.api.Objects.Store("/api/v1/persistentvolumes", `{"items":[`+volume+`]}`)
	before := len(l.api.Sent())
	l.s.fileClaims(context.Background(), l.cl, "MC_rg-files_k_eastus", "eastus")
	out := map[string]map[string]any{}
	for _, sent := range l.api.Sent()[before:] {
		var body map[string]any
		_ = json.Unmarshal([]byte(sent.Body), &body)
		out[sent.Method+" "+sent.Path] = body
	}
	return out
}

const (
	fileClass = `{"metadata":{"name":"azurefile-csi"},"provisioner":"file.csi.azure.com","parameters":{"skuName":"Standard_LRS"},"reclaimPolicy":"Delete","mountOptions":["mfsymlinks"],"volumeBindingMode":"Immediate","allowVolumeExpansion":true}`
	filePVs   = "POST /api/v1/persistentvolumes"
)

func fileClaim(annotations, spec, status string) string {
	return `{"metadata":{"name":"docs","namespace":"team","uid":"u1","annotations":{"volume.kubernetes.io/storage-provisioner":"file.csi.azure.com"` + annotations +
		`}},"spec":{"storageClassName":"azurefile-csi","accessModes":["ReadWriteMany"]` + spec + `},"status":{` + status + `}}`
}

func TestAClaimGetsAShareOfItsOwn(t *testing.T) {
	l := newFilesLab(t)
	pending := fileClaim("", `,"resources":{"requests":{"storage":"1500Mi"}}`, `"phase":"Pending"`)
	sent := l.claims(fileClass, pending, "")
	pv := sent[filePVs]
	if pv == nil {
		t.Fatal(sent)
	}
	source := objAt(pv, "spec", "csi")
	part := strings.Split(str(source["volumeHandle"]), "#")
	account := part[1]
	if part[0] != "MC_rg-files_k_eastus" || part[2] != "pvc-u1" || objAt(pv, "spec", "capacity")["storage"] != "2Gi" || objAt(pv, "spec", "claimRef")["uid"] != "u1" {
		t.Error(pv)
	}
	share := l.s.storageAccountID(account) + "/fileServices/default/shares/pvc-u1"
	if q := numberOf(objAt(l.s.storedBody(share), "properties")["shareQuota"]); q != 2 {
		t.Error("the share has", q, "GiB")
	}
	key := l.s.storage.SMB().Secrets(account)[0]
	secret := objAt(sent["POST /api/v1/namespaces/team/secrets"], "data")
	if got, _ := base64.StdEncoding.DecodeString(str(secret["azurestorageaccountkey"])); string(got) != key || objAt(source, "nodeStageSecretRef")["namespace"] != "team" {
		t.Error("the secret of the volume is not the account's key")
	}

	// It asks for more, and the share has it.
	bound := `{"metadata":{"name":"pvc-u1","annotations":{"pv.kubernetes.io/provisioned-by":"file.csi.azure.com"}},"spec":{"persistentVolumeReclaimPolicy":"%s","csi":{"driver":"file.csi.azure.com","volumeHandle":"` +
		str(source["volumeHandle"]) + `"}},"status":{"phase":"%s"}}`
	more := fileClaim("", `,"volumeName":"pvc-u1","resources":{"requests":{"storage":"7Gi"}}`, `"phase":"Bound","capacity":{"storage":"2Gi"}`)
	sent = l.claims(fileClass, more, fmt.Sprintf(bound, "Delete", "Bound"))
	if q := numberOf(objAt(l.s.storedBody(share), "properties")["shareQuota"]); q != 7 || objAt(sent["PATCH /api/v1/namespaces/team/persistentvolumeclaims/docs/status"], "status", "capacity")["storage"] != "7Gi" {
		t.Error(q, sent)
	}

	// A volume that is to be kept stays, one that is not goes with its share.
	if sent = l.claims(fileClass, "", fmt.Sprintf(bound, "Retain", "Released")); len(sent) != 0 || !l.s.store.Exists(share) {
		t.Error(sent)
	}
	if sent = l.claims(fileClass, "", fmt.Sprintf(bound, "Delete", "Released")); sent["DELETE /api/v1/persistentvolumes/pvc-u1"] == nil && len(sent) != 1 || l.s.store.Exists(share) {
		t.Error(sent)
	}
}

func TestAClaimThatCannotBeMet(t *testing.T) {
	l := newFilesLab(t)
	size := `,"resources":{"requests":{"storage":"1Gi"}}`
	wait := strings.Replace(fileClass, "Immediate", "WaitForFirstConsumer", 1)
	if sent := l.claims(wait, fileClaim("", size, `"phase":"Pending"`), ""); len(sent) != 0 {
		t.Error("nobody uses it yet:", sent)
	}
	if sent := l.claims(wait, fileClaim(`,"volume.kubernetes.io/selected-node":"n"`, size, `"phase":"Pending"`), ""); sent[filePVs] == nil {
		t.Error("a pod waits for it:", sent)
	}
	premium := strings.Replace(fileClass, "Standard_LRS", "Premium_LRS", 1)
	sent := l.claims(premium, strings.Replace(fileClaim("", size, `"phase":"Pending"`), "u1", "u2", 1), "")
	if objAt(sent[filePVs], "spec", "capacity")["storage"] != "100Gi" {
		t.Error("a premium share has at least 100 GiB:", sent)
	}
	for _, parameter := range []string{`"storageAccount":"nobodys"`, `"tags":"a=b"`, `"protocol":"ftp"`} {
		class := strings.Replace(fileClass, `"skuName"`, parameter+`,"skuName"`, 1)
		sent := l.claims(class, strings.Replace(fileClaim("", size, `"phase":"Pending"`), "u1", "u-"+parameter[1:4], 1), "")
		if said := sent["POST /api/v1/namespaces/team/events"]; sent[filePVs] != nil || said["reason"] != "ProvisioningFailed" {
			t.Error(parameter, sent)
		}
		if sent = l.claims(class, strings.Replace(fileClaim("", size, `"phase":"Pending"`), "u1", "u-"+parameter[1:4], 1), ""); len(sent) != 0 {
			t.Error("said again:", sent)
		}
	}
}

func TestAVolumeIsFoundHoweverItIsWritten(t *testing.T) {
	l := newFilesLab(t)
	account := sub + "/resourceGroups/rg-files/providers/Microsoft.Storage/storageAccounts/stteam"
	for _, p := range []struct{ id, body string }{{account, `{"location":"eastus","kind":"StorageV2","sku":{"name":"Standard_LRS"}}`}, {account + "/fileServices/default/shares/docs", `{"properties":{}}`}} {
		var body map[string]any
		_ = json.Unmarshal([]byte(p.body), &body)
		if err := l.s.putFor(target{}, p.id, body); err != nil {
			t.Fatal(err)
		}
	}
	key := l.s.storage.SMB().Secrets("stteam")[0]
	secret := func(ns string) string { return "/api/v1/namespaces/" + ns + "/secrets/sec" }
	l.api.Objects.Store(secret("team"), `{"data":{"azurestorageaccountname":"`+base64.StdEncoding.EncodeToString([]byte("stteam"))+`","azurestorageaccountkey":"`+base64.StdEncoding.EncodeToString([]byte(key+"\n"))+`"}}`)
	inPod := map[string]string{"csi.storage.k8s.io/ephemeral": "true", "csi.storage.k8s.io/pod.namespace": "team", "secretName": "sec", "shareName": "docs"}
	with := func(m map[string]string, k, v string) map[string]string {
		out := map[string]string{k: v}
		for a, b := range m {
			if a != k {
				out[a] = b
			}
		}
		return out
	}
	for name, c := range map[string]struct {
		v    csi.Volume
		what string // what is mounted, or what is wrong
	}{
		"made for a claim":  {csi.Volume{ID: "g#stteam#docs#pvc##team", Secrets: map[string]string{"azurestorageaccountname": "stteam", "azurestorageaccountkey": key}}, "docs"},
		"by hand":           {csi.Volume{ID: "x", Context: map[string]string{"shareName": "docs", "storageAccount": "stteam"}}, "docs"},
		"in a pod":          {csi.Volume{ID: "csi-1", Context: inPod}, "docs"},
		"a folder":          {csi.Volume{ID: "csi-1", Context: with(inPod, "folderName", "a/b")}, "docs/a/b"},
		"out of the share":  {csi.Volume{ID: "csi-1", Context: with(inPod, "folderName", "../b")}, "!folderName"},
		"another's secret":  {csi.Volume{ID: "csi-1", Context: with(with(inPod, "secretNamespace", "team"), "csi.storage.k8s.io/pod.namespace", "thief")}, "!namespace thief"},
		"spelled otherwise": {csi.Volume{ID: "csi-1", Context: with(with(with(inPod, "secretNamespace", "team"), "csi.storage.k8s.io/pod.namespace", "thief"), "csi.storage.k8s.io/Pod.namespace", "team")}, "!namespace thief"},
		"in no pod":         {csi.Volume{ID: "csi-1", Context: with(with(inPod, "secretName", ""), "csi.storage.k8s.io/Ephemeral", "false")}, "!needs secretName"},
		"twice":             {csi.Volume{ID: "x", Context: map[string]string{"shareName": "docs", "ShareName": "other", "storageAccount": "stteam"}}, "!twice"},
		"no such share":     {csi.Volume{ID: "x", Context: map[string]string{"shareName": "none", "storageAccount": "stteam"}}, "!no file share"},
		"an old key":        {csi.Volume{ID: "x#stteam#docs", Secrets: map[string]string{"azurestorageaccountkey": "old"}}, "!not one of"},
		"an option":         {csi.Volume{ID: "x#stteam#docs", Flags: []string{"uid=7", "ro"}}, "docs"},
		"another server":    {csi.Volume{ID: "x#stteam#docs", Flags: []string{"addr=1.2.3.4"}}, "!addr=1.2.3.4"},
		"nothing":           {csi.Volume{ID: "x"}, "!does not say"},
	} {
		m, err := l.s.shareOfVolume(context.Background(), l.cl.ResourceID, c.v)
		want, bad := strings.CutPrefix(c.what, "!")
		if bad != (err != nil) || bad && !strings.Contains(err.Error(), want) || !bad && m.what != want {
			t.Errorf("%s: %+v %v", name, m.what, err)
		}
		if err == nil && !strings.Contains(m.options, "password="+key) || err != nil && strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", name, err)
		}
		if name == "an option" && !strings.HasSuffix(m.options, ",uid=7,ro") {
			t.Error(m.options)
		}
	}

	// A cluster reads the key of an account of its own group, and of another
	// only if its identity may.
	l.s.cfg.EnforceIAM = true
	if _, err := l.s.shareOfVolume(context.Background(), l.cl.ResourceID, csi.Volume{ID: "x#stteam#docs"}); err == nil || !strings.Contains(err.Error(), "listKeys") {
		t.Error(err)
	}

	// What a node runs has the key on its standard input alone.
	var ran [][]string
	var in string
	l.f.ExecStreamFunc = func(name string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) int {
		raw, _ := io.ReadAll(stdin)
		ran, in = append(ran, cmd), string(raw)
		return 0
	}
	n := l.s.fileDriverOn(l.cl.ResourceID, l.cl.Container, "node")
	if err := n.Publish(context.Background(), csi.Volume{ID: "csi-1", Target: "/pod/vol", Context: inPod, ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(in, "docs\n") || !strings.HasSuffix(in, ",ro\n") || slices.ContainsFunc(ran[0], func(a string) bool { return strings.Contains(a, key) }) || !slices.Contains(ran[0], "/pod/vol") {
		t.Error(ran, in)
	}
}

func TestAClustersNodeGroupIsItsOwn(t *testing.T) {
	srv, s, _ := newAKSTestServer(t)
	for _, g := range []string{"rg-own", "rg-somebodys"} {
		do(t, srv, "PUT", sub+"/resourceGroups/"+g, map[string]any{"location": "eastus"})
	}
	id := sub + "/resourceGroups/rg-own/providers/Microsoft.ContainerService/managedClusters/k"
	put := func(group string) (int, map[string]any) {
		return do(t, srv, "PUT", id, map[string]any{"location": "eastus", "properties": map[string]any{"nodeResourceGroup": group,
			"agentPoolProfiles": []any{map[string]any{"name": "np", "count": 1}}}})
	}
	for _, name := range []string{"rg-own/providers/x", "", "rg-oſn", "rg.", "a#b"} {
		if code, body := put(name); name != "" && code != 400 {
			t.Error(name, code, body)
		}
		do(t, srv, "DELETE", id, nil)
	}
	// It has all rights there, and deletes it at the end.
	if code, body := put("RG-somebodys"); code != 400 {
		t.Error(code, body)
	}
	if code, body := put("rg-nodes"); code != 201 {
		t.Error(code, body)
	}
	if code, _ := put("rg-nodes"); code != 200 {
		t.Error("the same again", code)
	}
	if code, body := put("rg-somebodys"); code != 400 {
		t.Error("it does not move", code, body)
	}
	// The cluster's rights and its end are for the group that was made for it.
	account := func(group string) string {
		return sub + "/resourceGroups/" + group + "/providers/Microsoft.Storage/storageAccounts/a"
	}
	mine := map[string]any{"location": "eastus", "tags": map[string]any{"nimbus-managed-by": id}, "nimbusNodesOf": id}
	do(t, srv, "PUT", sub+"/resourceGroups/rg-somebodys", mine)
	do(t, srv, "PUT", sub+"/resourceGroups/rg-nodes", map[string]any{"location": "eastus", "tags": map[string]any{}})
	s.cfg.EnforceIAM = true
	if err := s.clusterMay(id, account("rg-nodes"), "Microsoft.Storage/storageAccounts/write"); err != nil {
		t.Error(err)
	}
	if err := s.clusterMay(id, account("rg-somebodys"), "Microsoft.Storage/storageAccounts/write"); err == nil {
		t.Error("a cluster has rights in a group that is not its own")
	}
	_ = s.store.Update(id, func(b map[string]any) error { objAt(b, "properties")["nodeResourceGroup"] = "rg-somebodys"; return nil })
	s.deleteNodeResourceGroup(target{ID: id, Subscription: strings.TrimPrefix(sub, "/subscriptions/")}, s.storedBody(id))
	if s.store.Exists(sub+"/resourceGroups/rg-nodes") || !s.store.Exists(sub+"/resourceGroups/rg-somebodys") {
		t.Error("the wrong group went")
	}
	s.adoptNodeGroups() // as a cluster of an older Nimbus would be taken over
	if s.isNodeGroupOf(sub+"/resourceGroups/rg-somebodys", id) {
		t.Error("a tag that somebody wrote made the group the cluster's")
	}
	s.store.Put(&core.Resource{Cloud: "azure", ID: sub + "/resourceGroups/rg-somebodys", Type: typeResourceGroup, Name: "rg-somebodys", Backing: "real",
		Body: []byte(`{"tags":{"nimbus-managed-by":"` + id + `"}}`)})
	if s.adoptNodeGroups(); !s.isNodeGroupOf(sub+"/resourceGroups/rg-somebodys", id) {
		t.Error("an older cluster lost its group")
	}
}

func TestAClaimOfAnNFSClass(t *testing.T) {
	l := newFilesLab(t)
	class := strings.Replace(fileClass, `"skuName":"Standard_LRS"`, `"protocol":"nfs","rootSquashType":"RootSquash","mountPermissions":"0750"`, 1)
	sent := l.claims(strings.Replace(class, `"mfsymlinks"`, `"nconnect=4","vers=4.0"`, 1), fileClaim("", `,"resources":{"requests":{"storage":"1Gi"}}`, `"phase":"Pending"`), "")
	pv := sent[filePVs]
	source := objAt(pv, "spec", "csi")
	if source["nodeStageSecretRef"] != nil || sent["POST /api/v1/namespaces/team/secrets"] != nil || str(source["volumeHandle"]) == "" {
		t.Fatal("an NFS share has no key to give:", sent)
	}
	attributes := map[string]string{}
	for k, v := range objAt(source, "volumeAttributes") {
		attributes[k] = str(v)
	}
	v := csi.Volume{ID: str(source["volumeHandle"]), Context: attributes, Flags: []string{"nconnect=4", "vers=4.0"}}
	account := strings.Split(v.ID, "#")[1]
	share := l.s.storageAccountID(account) + "/fileServices/default/shares/pvc-u1"
	if p := objAt(l.s.storedBody(share), "properties"); p["enabledProtocols"] != "NFS" || p["rootSquash"] != "RootSquash" {
		t.Error(p)
	}
	m, err := l.s.shareOfVolume(context.Background(), l.cl.ResourceID, v)
	if err != nil || m.kind != "nfs4" || m.what != account+"/pvc-u1" || m.mode != "0750" || !strings.Contains(m.options, "nconnect=4,vers=4.1,") {
		t.Errorf("%+v %v", m, err)
	}
	v.Flags = []string{"addr=1.2.3.4"}
	if _, err := l.s.shareOfVolume(context.Background(), l.cl.ResourceID, v); err == nil {
		t.Error("an option that names another server")
	}

	// What an NFS share needs, and what cannot be changed.
	id := l.s.storageAccountID(account)
	put := func(id string, body map[string]any) error { return l.s.putFor(target{}, id, body) }
	if err := put(share, map[string]any{"properties": map[string]any{"shareQuota": 200}}); err != nil || objAt(l.s.storedBody(share), "properties")["rootSquash"] != "RootSquash" {
		t.Error("another size, and root is root again:", err)
	}
	if err := put(share, map[string]any{"properties": map[string]any{"enabledProtocols": "SMB"}}); err == nil {
		t.Error("a share changed its protocol")
	}
	plain := sub + "/resourceGroups/rg-files/providers/Microsoft.Storage/storageAccounts/stplain"
	_ = put(plain, map[string]any{"location": "eastus", "kind": "StorageV2", "sku": map[string]any{"name": "Standard_LRS"}})
	if err := put(plain+"/fileServices/default/shares/nfs", map[string]any{"properties": map[string]any{"enabledProtocols": "NFS"}}); err == nil || !strings.Contains(err.Error(), "FileStorage") {
		t.Error(err)
	}
	_ = put(id, map[string]any{"location": "eastus", "kind": "FileStorage", "sku": map[string]any{"name": "Premium_LRS"}, "properties": map[string]any{"supportsHttpsTrafficOnly": true}})
	v.Flags = nil
	if _, err := l.s.shareOfVolume(context.Background(), l.cl.ResourceID, v); err == nil || !strings.Contains(err.Error(), "secure transfer") {
		t.Error(err)
	}
}

func TestSizesAsKubernetesWritesThem(t *testing.T) {
	for q, want := range map[string]int{"5Gi": 5, "1500Mi": 2, "1G": 1, "0.5Ti": 512, "1073741825": 2, "": 0, "-1Gi": 0, "5Xi": 0, "NaN": 0, "1e30Gi": 0} {
		if got, err := gibibytes(q); got != want || (err != nil) != (want == 0) {
			t.Error(q, got, err)
		}
	}
}
