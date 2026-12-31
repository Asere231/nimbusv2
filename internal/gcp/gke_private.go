package gcp

import "strings"

// Private nodes (docs.cloud.google.com/kubernetes-engine/docs/concepts/private-cluster-concept,
// read 2026-12-28): a cluster, or one of its pools, whose nodes have no external
// address, so that their pods reach the internet only through a Cloud NAT on the
// cluster's subnetwork.
//
// A pool says it in networkConfig.enablePrivateNodes, and one that does not has
// the cluster's: networkConfig.defaultEnablePrivateNodes, or the older
// privateClusterConfig.enablePrivateNodes. A cluster's pools share their nodes
// here, so they are private where every pool's would be.

func (s *Server) nodesArePrivate(clusterLink, _ string) bool {
	res, err := s.store.Get(clusterLink)
	if err != nil {
		return false
	}
	body := bodyOf(res)
	config := mapOf(body["networkConfig"])
	byDefault, said := config["defaultEnablePrivateNodes"].(bool)
	if !said {
		byDefault, _ = mapOf(body["privateClusterConfig"])["enablePrivateNodes"].(bool)
	}
	pools, _ := body["nodePools"].([]any)
	for _, p := range pools {
		private, said := mapOf(mapOf(p)["networkConfig"])["enablePrivateNodes"].(bool)
		if !said {
			private = byDefault
		}
		if !private {
			return false
		}
	}
	if len(pools) == 0 && !byDefault {
		return false
	}
	region := res.Location
	if strings.Count(region, "-") == 2 { // a zone
		region = regionOfZone(region)
	}
	return !s.natServes(s.linkFor(orDefaultString(str(config["network"]), "global/networks/default")), s.linkFor(str(config["subnetwork"])), region)
}
