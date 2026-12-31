package gcp

import (
	"testing"

	"github.com/Asere231/nimbusv2/internal/core"
)

func TestPrivateNodesReachTheInternetThroughANAT(t *testing.T) {
	s, _ := natServer(t)
	cluster := func(body string) string {
		link := s.clusterLink("us-central1", "c")
		s.store.Put(&core.Resource{ID: link, Cloud: "gcp", Type: TypeGKECluster, Name: "c", Location: "us-central1",
			Body: []byte(`{"status":"RUNNING",` + body + `}`)})
		return link
	}
	const onN = `"network":"projects/nimbus-local/global/networks/n","subnetwork":"projects/nimbus-local/regions/us-central1/subnetworks/a"`
	for _, c := range []struct {
		why, body string
		private   bool
	}{
		{"said nothing", `"networkConfig":{` + onN + `},"nodePools":[{}]`, false},
		{"the older field", `"privateClusterConfig":{"enablePrivateNodes":true},"networkConfig":{` + onN + `},"nodePools":[{}]`, true},
		{"the newer one counts", `"privateClusterConfig":{"enablePrivateNodes":true},"networkConfig":{"defaultEnablePrivateNodes":false,` + onN + `},"nodePools":[{}]`, false},
		{"no pools", `"networkConfig":{"defaultEnablePrivateNodes":true,` + onN + `}`, true},
		{"one pool of two", `"networkConfig":{` + onN + `},"nodePools":[{"networkConfig":{"enablePrivateNodes":true}},{}]`, false},
		{"each pool", `"networkConfig":{` + onN + `},"nodePools":[{"networkConfig":{"enablePrivateNodes":true}}]`, true},
		{"a pool that is not", `"networkConfig":{"defaultEnablePrivateNodes":true,` + onN + `},"nodePools":[{"networkConfig":{"enablePrivateNodes":false}}]`, false},
	} {
		if link := cluster(c.body); s.nodesArePrivate(link, "") != c.private {
			t.Error(c.why)
		}
	}
	link := cluster(`"networkConfig":{"defaultEnablePrivateNodes":true,` + onN + `}`)
	settled(t, s, "POST", natRegion+"routers", `{"name":"r","network":"global/networks/n","nats":[{"name":"x","natIpAllocateOption":"AUTO_ONLY","sourceSubnetworkIpRangesToNat":"LIST_OF_SUBNETWORKS","subnetworks":[{"name":"regions/us-central1/subnetworks/b"}]}]}`)
	if !s.nodesArePrivate(link, "") {
		t.Error("the NAT is another subnetwork's")
	}
	settled(t, s, "PATCH", natRegion+"routers/r", `{"nats":[{"name":"x","natIpAllocateOption":"AUTO_ONLY","sourceSubnetworkIpRangesToNat":"ALL_SUBNETWORKS_ALL_IP_RANGES"}]}`)
	if s.nodesArePrivate(link, "") {
		t.Error("the NAT is theirs")
	}
	if s.nodesArePrivate("gone", "") {
		t.Error("no cluster")
	}
}
