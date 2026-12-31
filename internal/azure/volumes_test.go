package azure

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/azure/storage"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

const stFiles = delRG + "/providers/Microsoft.Storage/storageAccounts/stfiles"

// shareServer has an environment with the storage "files": the share docs.
func shareServer(t *testing.T, change func(cfg, tmpl map[string]any)) (*httptest.Server, *Server, *docker.Fake, string) {
	t.Helper()
	srv, s, f := newJobServer(t, change)
	s.dockerHostOnce.Do(func() { s.dockerHost = "the-host" })
	mustPut(t, srv, stFiles, map[string]any{"location": "eastus", "kind": "StorageV2", "sku": map[string]any{"name": "Standard_LRS"}})
	a := s.storage.Store().Account("stfiles")
	a.PutShare("docs", storage.ShareSettings{Quota: 1})
	mustPut(t, srv, envPath+"/storages/files", map[string]any{"properties": map[string]any{"azureFile": map[string]any{
		"accountName": "stfiles", "accountKey": a.Keys[0], "shareName": "docs", "accessMode": "ReadOnly"}}})
	return srv, s, f, a.Keys[0]
}

func mountOf(volume, path, sub string) map[string]any {
	return map[string]any{"volumeName": volume, "mountPath": path, "subPath": sub}
}

// fileVolumes gives a template an init container and two others with one of
// each kind of volume between them.
func fileVolumes(tmpl map[string]any) {
	tmpl["volumes"] = []any{
		map[string]any{"name": "f", "storageType": "AzureFile", "storageName": "files", "mountOptions": "uid=7,nobrl"},
		map[string]any{"name": "e"},
		map[string]any{"name": "s", "storageType": "Secret", "secrets": []any{map[string]any{"secretRef": "pw", "path": "in/pw.txt"}}},
	}
	tmpl["initContainers"] = []any{map[string]any{"name": "prep", "image": "img", "volumeMounts": []any{mountOf("e", "/work", "")}}}
	tmpl["containers"] = []any{
		map[string]any{"name": "main", "image": "img", "volumeMounts": []any{mountOf("f", "/files", "a/b"), mountOf("e", "/work", ""), mountOf("s", "/sec", "")}},
		map[string]any{"name": "side", "image": "img", "volumeMounts": []any{mountOf("e", "/work", "")}},
	}
}

// ran is how the container of a name was last started.
func ran(t *testing.T, f *docker.Fake, name string) docker.RunOptions {
	t.Helper()
	for _, r := range f.Runs {
		if strings.Contains(r.Name, "-"+name+"-") {
			o, _ := f.LastRunOptionsFor(r.Name)
			return o
		}
	}
	t.Fatalf("no container %s was started", name)
	return docker.RunOptions{}
}

func checkFileVolumes(t *testing.T, main, side, prep docker.RunOptions, key string) {
	t.Helper()
	if len(main.Mounts) != 2 {
		t.Fatalf("the main container's mounts = %+v", main.Mounts)
	}
	m := main.Mounts[0]
	if m.Path != "/files" || !m.ReadOnly || m.Options["type"] != "cifs" || m.Options["device"] != "//the-host/docs/a/b" ||
		!strings.Contains(m.Options["o"], "port=4706,username=stfiles,password="+key+",") || !strings.HasSuffix(m.Options["o"], ",uid=7,nobrl") {
		t.Errorf("the share = %+v", m)
	}
	if got, err := os.ReadFile(filepath.Join(main.Mounts[1].Source, "in", "pw.txt")); string(got) != "hush" || !main.Mounts[1].ReadOnly {
		t.Errorf("the secret = %q %v", got, err)
	}
	if len(prep.Anonymous) != 1 || prep.Anonymous[0] != "/work" || len(main.Anonymous) != 0 {
		t.Errorf("the empty volume is %v's and %v's", prep.Anonymous, main.Anonymous)
	}
	for name, o := range map[string]docker.RunOptions{"main": main, "side": side} {
		if len(o.VolumesFrom) != 1 || o.VolumesFrom[0] != prep.Name {
			t.Errorf("%s has the volumes of %v, want %s", name, o.VolumesFrom, prep.Name)
		}
	}
}

func TestAnAppHasItsVolumes(t *testing.T) {
	srv, s, f, key := shareServer(t, nil)
	f.Answer = true
	f.ExitOnRun = func(o docker.RunOptions) (int, bool) { return 0, strings.Contains(o.Name, "prep") }
	body := containerAppBody("img")
	props := body["properties"].(map[string]any)
	props["managedEnvironmentId"] = envPath
	props["configuration"].(map[string]any)["secrets"] = []any{map[string]any{"name": "pw", "value": "hush"}}
	fileVolumes(props["template"].(map[string]any))
	mustPut(t, srv, delRG+"/providers/Microsoft.App/containerApps/web", body)
	s.waitForProvisions()
	checkFileVolumes(t, ran(t, f, "web"), ran(t, f, "side"), ran(t, f, "prep"), key)
	dir := ran(t, f, "web").Mounts[1].Source
	if code, _ := do(t, srv, "DELETE", delRG+"/providers/Microsoft.App/containerApps/web", nil); code >= 300 {
		t.Fatalf("delete = %d", code)
	}
	s.waitForProvisions()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the secret's file is still there: %v", err)
	}
}

func TestAJobHasItsVolumes(t *testing.T) {
	srv, s, f, key := shareServer(t, nil)
	ends(f, 0)
	mustPut(t, srv, jobID, jobBody(func(cfg, tmpl map[string]any) {
		cfg["secrets"] = []any{map[string]any{"name": "pw", "value": "hush"}}
		fileVolumes(tmpl)
	}))
	startJob(t, srv, nil)
	s.waitForJobs()
	byName := map[string]docker.RunOptions{}
	for _, r := range f.Runs {
		byName[r.Labels["nimbus.container"]] = r
	}
	checkFileVolumes(t, byName["main"], byName["side"], byName["prep"], key)
}

// The account's key is in no read of a storage.
func TestAStoragesKeyIsNotReadBack(t *testing.T) {
	srv, s, _, key := shareServer(t, nil)
	_, out := do(t, srv, "GET", envPath+"/storages/files", nil)
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), key[:20]) || str(out["name"]) != "files" {
		t.Errorf("the storage reads %s", raw)
	}
	// And an update without it keeps it, as azurerm's changes of others do.
	mustPut(t, srv, envPath+"/storages/files", map[string]any{"properties": map[string]any{"azureFile": map[string]any{
		"accountName": "stfiles", "shareName": "docs", "accessMode": "ReadWrite"}}})
	if got := s.secretsOf(envPath + "/storages/files")["accountKey"]; got != key {
		t.Errorf("the key is %q", got)
	}
	for _, body := range []string{
		`{"azureFile":{"accountName":"a","shareName":"b","accessMode":"Both"}}`, `{"azureFile":{"shareName":"b","accessMode":"ReadOnly"}}`,
		`{"nfsAzureFile":{"server":"a","shareName":"b","accessMode":"ReadOnly"}}`,
	} {
		var props map[string]any
		_ = json.Unmarshal([]byte(body), &props)
		if code, _ := do(t, srv, "PUT", envPath+"/storages/x", map[string]any{"properties": props}); code != 400 {
			t.Errorf("%s = %d", body, code)
		}
	}
}

func TestVolumesThatAreRefused(t *testing.T) {
	srv, _, _, _ := shareServer(t, nil)
	mounts := func(ms ...any) []any {
		return []any{map[string]any{"name": "main", "image": "img", "volumeMounts": ms}}
	}
	vol := func(kv ...string) []any {
		v := map[string]any{"name": "v"}
		for i := 0; i < len(kv); i += 2 {
			v[kv[i]] = kv[i+1]
		}
		return []any{v}
	}
	for why, change := range map[string]func(tmpl map[string]any){
		"none of that name":     func(m map[string]any) { m["containers"] = mounts(mountOf("v", "/a", "")) },
		"has no storageName":    func(m map[string]any) { m["volumes"] = vol("storageType", "AzureFile") },
		"Nimbus does not serve": func(m map[string]any) { m["volumes"] = vol("storageType", "Smb", "storageName", "files") },
		"of different kinds": func(m map[string]any) {
			m["volumes"] = vol("storageType", "NfsAzureFile", "storageName", "files")
			m["containers"] = mounts(mountOf("v", "/a", ""))
		},
		"which the environment ": func(m map[string]any) {
			m["volumes"] = vol("storageType", "AzureFile", "storageName", "no")
			m["containers"] = mounts(mountOf("v", "/a", ""))
		},
		"mount option 'addr=x'": func(m map[string]any) {
			m["volumes"] = vol("storageType", "AzureFile", "storageName", "files", "mountOptions", "uid=1,addr=x")
		},
		"absolute path": func(m map[string]any) { m["volumes"] = vol(); m["containers"] = mounts(mountOf("v", "a", "")) },
		"two volumes at": func(m map[string]any) {
			m["volumes"] = vol()
			m["containers"] = mounts(mountOf("v", "/a", ""), mountOf("v", "/a/", ""))
		},
		"not a path in the volume": func(m map[string]any) {
			m["volumes"] = vol("storageType", "AzureFile", "storageName", "files")
			m["containers"] = mounts(mountOf("v", "/a", "../x"))
		},
		"for file shares alone": func(m map[string]any) { m["volumes"] = vol(); m["containers"] = mounts(mountOf("v", "/a", "x")) },
		"at the same path": func(m map[string]any) {
			m["volumes"] = vol()
			m["containers"] = append(mounts(mountOf("v", "/a", "")), map[string]any{"name": "b", "image": "img", "volumeMounts": []any{mountOf("v", "/b", "")}})
		},
		"there is none of that name": func(m map[string]any) {
			m["volumes"] = []any{map[string]any{"name": "v", "storageType": "Secret", "secrets": []any{map[string]any{"secretRef": "gone"}}}}
			m["containers"] = mounts(mountOf("v", "/a", ""))
		},
	} {
		code, out := do(t, srv, "PUT", jobID, jobBody(func(_, tmpl map[string]any) { change(tmpl) }))
		if raw, _ := json.Marshal(out); code != 400 || !strings.Contains(string(raw), why) {
			t.Errorf("%s: %d %s", why, code, raw)
		}
	}
}

// What the kernel would call "permission denied" is said in words.
func TestAMountThatCannotBe(t *testing.T) {
	_, s, _, key := shareServer(t, nil)
	for why, a := range map[string][3]string{
		"no storage account": {"nobody", key, "docs"}, "key it has is not": {"stfiles", "bm90", "docs"}, "no file share": {"stfiles", key, "nope"},
	} {
		if _, err := s.mountShare(context.Background(), a[0], a[1], a[2], "", ""); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", why, err)
		}
	}
}

func TestASitesShares(t *testing.T) {
	srv, s, f, key := shareServer(t, nil)
	site := delRG + "/providers/Microsoft.Web/sites/st"
	body := map[string]any{"location": "eastus", "kind": "app,linux,container",
		"properties": map[string]any{"siteConfig": map[string]any{"linuxFxVersion": "DOCKER|img"}}}
	f.Answer = true
	mustPut(t, srv, site, body)
	s.waitForProvisions()
	share := func(typ, at string) map[string]any {
		return map[string]any{"properties": map[string]any{"m": map[string]any{
			"type": typ, "accountName": "stfiles", "shareName": "docs", "accessKey": key, "mountPath": at}}}
	}
	for _, bad := range []map[string]any{share("AzureBlob", "/a"), share("AzureFiles", "/home"), share("AzureFiles", "a")} {
		if code, _ := do(t, srv, "PUT", site+"/config/azurestorageaccounts", bad); code != 400 {
			t.Errorf("%v = %d", bad, code)
		}
	}
	mustPut(t, srv, site+"/config/azurestorageaccounts", share("AzureFiles", "/data"))
	s.waitForProvisions()
	mustPut(t, srv, site, body) // which does not name them, and leaves them
	s.waitForProvisions()
	if o := ran(t, f, "st"); len(o.Mounts) != 1 || o.Mounts[0].Path != "/data" || o.Mounts[0].Options["device"] != "//the-host/docs" {
		t.Errorf("the site has %+v", o.Mounts)
	}
	_, out := do(t, srv, "POST", site+"/config/azurestorageaccounts/list", nil)
	if m, _ := out["properties"].(map[string]any)["m"].(map[string]any); str(m["mountPath"]) != "/data" {
		t.Errorf("the list = %v", out)
	}
}

// A secret's own name is its file's, and stays in the directory.
func TestASecretsFileStaysInItsPlace(t *testing.T) {
	_, s, _, _ := shareServer(t, nil)
	for _, name := range []string{"../out", "/abs", "a:b", ".", `a\b`} {
		if _, err := s.secretFiles(jobID, nil, map[string]string{name: "x"}); err == nil {
			t.Errorf("%q was written", name)
		}
	}
	a, err := s.secretFiles(jobID, nil, map[string]string{"pw": "x"})
	b, _ := s.secretFiles(jobID, nil, map[string]string{"pw": "y"})
	if err != nil || a == b {
		t.Errorf("%q %q %v: a new value has to be a new directory", a, b, err)
	}
}
