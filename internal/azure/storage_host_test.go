package azure

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/azure/storage"
	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// Every Azure storage library for Python reads the account's name out of the
// hostname like this (base_client.py, StorageAccountHostsMixin), and gives up
// with "Unable to determine account name for shared key credential" where it
// cannot. az 2.92.0 makes its queue, table and directory SAS through it.
func TestAPythonClientFindsTheAccountInTheHostname(t *testing.T) {
	_, s, _ := shareLab(t)
	for svc, url := range s.storageEndpoints("stshares") {
		host := strings.Trim(strings.TrimPrefix(url.(string), "https://"), "/")
		if account, _, ok := strings.Cut(host, "."+svc+".core."); !ok || account != "stshares" {
			t.Errorf("a client finds no account in %s", host)
		}
	}
}

// The name from before is served beside the new one, on the wire, in a copy's
// source, in a job's connection string and to a container.
func TestTheOldStorageHostnameStillWorks(t *testing.T) {
	srv, s, _ := shareLab(t)
	for _, suffix := range []string{StorageSuffix, oldStorageSuffix} {
		s.storageBase = suffix
		if res, body := signedStorage(t, srv, s, "stshares", storage.ServiceBlob, "PUT", "/c-"+suffix[:4]+"?restype=container", "", nil); res.StatusCode != 201 {
			t.Fatalf("%s: creating a container answered %d %s", suffix, res.StatusCode, body)
		}
		signedStorage(t, srv, s, "stshares", storage.ServiceBlob, "PUT", "/c-"+suffix[:4]+"/a.txt", "hello", map[string]string{"x-ms-blob-type": "BlockBlob"})
		for _, from := range []string{StorageSuffix, oldStorageSuffix} {
			src := "https://stshares.blob." + withPort(from, s.cfg.PublicURL) + "/c-" + suffix[:4] + "/a.txt"
			res, body := signedStorage(t, srv, s, "stshares", storage.ServiceBlob, "PUT", "/c-"+suffix[:4]+"/copy-"+from[:4], "", map[string]string{"x-ms-copy-source": src})
			if res.StatusCode != http.StatusAccepted {
				t.Errorf("%s: a copy from %s answered %d %s", suffix, src, res.StatusCode, body)
			}
		}
		key := s.storage.Store().Account("stshares").Keys[0]
		conn := "AccountName=stshares;AccountKey=" + key + ";EndpointSuffix=" + withPort(suffix, s.cfg.PublicURL)
		if _, err := s.connectionAccount(conn); err != nil {
			t.Errorf("%s: %v", suffix, err)
		}
		if h := "stshares.queue." + suffix; !hostSet(t, s)[h] {
			t.Errorf("a container cannot resolve %s", h)
		}
		if why := s.storageBearer(bearerWithAudience("https://stshares.blob."+withPort(suffix, s.cfg.PublicURL)), "stshares", "blob"); why != "" {
			t.Errorf("%s: a token for the account's own address: %s", suffix, why)
		}
	}
}

func bearerWithAudience(aud string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", storageToken("someone", map[string]any{"aud": aud}))
	return r
}

// A blob's id in a Terraform state is its URL, which azurerm takes apart by the
// suffix of the metadata document, so a kept lab goes on with the one it has.
func TestAKeptLabKeepsItsStorageHostname(t *testing.T) {
	dir := t.TempDir()
	start := func() *Server {
		bus := core.NewBus(10)
		store, err := core.NewStore(bus, dir)
		if err != nil {
			t.Fatal(err)
		}
		s := New(Config{PublicURL: "https://localhost:4701", DataDir: dir}, store, bus)
		s.useDocker(docker.NewFakeFor(t))
		noFilesAfter(t, s)
		return s
	}
	id := "/subscriptions/" + DefaultSubscriptionID + "/resourceGroups/rg"
	s := start()
	putResource(t, s, id, `{"location":"eastus"}`)
	body := `{"location":"eastus","sku":{"name":"Standard_LRS"},"kind":"StorageV2","properties":{}}`
	putResource(t, s, id+"/providers/Microsoft.Storage/storageAccounts/stkept", body)
	s.waitForProvisions()
	if got := start().storageSuffix(); got != "core.nimbus.localhost:4701" {
		t.Errorf("a lab made today came back with %s", got)
	}

	file := filepath.Join(dir, "state.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.ReplaceAll(string(raw), "core.nimbus.localhost", "storage.nimbus.localhost")
	if old == string(raw) {
		t.Fatal("the state has no storage hostname in it")
	}
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := start().storageSuffix(); got != "storage.nimbus.localhost:4701" {
		t.Errorf("a lab from before came back with %s", got)
	}
}
