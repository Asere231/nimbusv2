package azure

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/azure/storage"
)

func TestAnAccountJoinsADomain(t *testing.T) {
	srv, az, _ := newACRTestServer(t)
	do(t, srv, "PUT", rgPath("rg"), map[string]any{"location": "eastus"})
	id := rgPath("rg") + "/providers/Microsoft.Storage/storageAccounts/stcorp"
	ad := map[string]any{"domainName": "corp.test", "netBiosDomainName": "CORP", "forestName": "corp.test", "domainGuid": "11111111-2222-3333-4444-555555555555",
		"domainSid": "S-1-5-21-1-2-3", "azureStorageSid": "S-1-5-21-1-2-3-1108"}
	put := func(change func(files, ad map[string]any)) (int, map[string]any) {
		files, ad := map[string]any{"directoryServiceOptions": "AD", "defaultSharePermission": "StorageFileDataSmbShareReader"}, maps.Clone(ad)
		files["activeDirectoryProperties"] = ad
		change(files, ad)
		return do(t, srv, "PUT", id, map[string]any{"location": "eastus", "kind": "StorageV2", "sku": map[string]any{"name": "Standard_LRS"},
			"properties": map[string]any{"azureFilesIdentityBasedAuthentication": files}})
	}
	for what, change := range map[string]func(files, ad map[string]any){
		"domainSid":              func(_, ad map[string]any) { delete(ad, "domainSid") },
		"domainName":             func(f, _ map[string]any) { delete(f, "activeDirectoryProperties") },
		"accountType":            func(_, ad map[string]any) { ad["accountType"] = "Robot" },
		"defaultSharePermission": func(f, _ map[string]any) { f["defaultSharePermission"] = "Everything" },
	} {
		if code, out := put(change); code != 400 || !strings.Contains(fmt.Sprint(out), what) {
			t.Errorf("%s: %d %v", what, code, out)
		}
	}
	if code, out := put(func(_, ad map[string]any) { ad["samAccountName"], ad["accountType"] = "stcorp", "Computer" }); code != 202 {
		t.Fatal(code, out)
	}
	if got, want := az.storageAccountSettings("stcorp").Directory, (storage.Directory{Name: "corp.test", Account: "stcorp", AccountType: "Computer", Share: "StorageFileDataSmbShareReader"}); got != want {
		t.Errorf("%+v", got)
	}

	names := func(path string, body map[string]any) (out string) {
		_, got := do(t, srv, "POST", id+path, body)
		for _, k := range got["keys"].([]any) {
			out += k.(map[string]any)["keyName"].(string) + " "
		}
		return out
	}
	before, _ := az.storage.Store().AccountKeys("stcorp")
	if got := names("/listKeys", nil); got != "key1 key2 " {
		t.Error(got)
	}
	if got := names("/regenerateKey", map[string]any{"keyName": "kerb1"}); got != "key1 key2 kerb1 " {
		t.Error(got)
	}
	if after, _ := az.storage.Store().AccountKeys("stcorp"); after != before {
		t.Error("making kerb1 changed an ordinary key")
	}
	if got := names("/listKeys", nil); got != "key1 key2 " {
		t.Error("the Kerberos keys are for who asks for them:", got)
	}
	if code, _ := do(t, srv, "POST", id+"/regenerateKey", map[string]any{"keyName": "key3"}); code != 400 {
		t.Error("key3:", code)
	}
	// A Kelvin sign is a k in small letters, and longer than one.
	if got := names("/regenerateKey", map[string]any{"keyName": "\u212Aerb1"}); got != "key1 key2 kerb1 " {
		t.Error(got)
	}
}
