package azure

import (
	"maps"
	"net/http"
	"slices"
	"strings"
)

// What a location offers. az reads it before it creates or restores a server
// and refuses, before anything is sent, a size, a version or a storage size
// that is not in it: az 2.92.0 said "No available SKUs in this location" to the
// empty list Nimbus had.
//
// The sizes are a short list of Azure's own, and are not a limit: nothing in
// Nimbus depends on one, so a client that asks for another gets it.

var postgresTiers = []struct {
	name, usual string
	memory      int // MB for each vCore
	skus        map[string]int
}{
	{"Burstable", "Standard_B1ms", 2048, map[string]int{"Standard_B1ms": 1, "Standard_B2s": 2, "Standard_B2ms": 2, "Standard_B4ms": 4, "Standard_B8ms": 8}},
	{"GeneralPurpose", "Standard_D2s_v3", 4096, map[string]int{"Standard_D2s_v3": 2, "Standard_D4s_v3": 4, "Standard_D8s_v3": 8,
		"Standard_D2ds_v4": 2, "Standard_D4ds_v4": 4, "Standard_D2ds_v5": 2, "Standard_D4ds_v5": 4, "Standard_D8ds_v5": 8}},
	{"MemoryOptimized", "Standard_E2s_v3", 8192, map[string]int{"Standard_E2s_v3": 2, "Standard_E4s_v3": 4,
		"Standard_E2ds_v4": 2, "Standard_E4ds_v4": 4, "Standard_E2ds_v5": 2, "Standard_E4ds_v5": 4}},
}

// servePostgresCapabilities answers .../locations/{location}/capabilities and a
// server's own .../capabilities, which have one shape.
func (s *Server) servePostgresCapabilities(w http.ResponseWriter, t target) bool {
	typ := strings.ToLower(t.Type)
	if typ != "microsoft.dbforpostgresql/locations/capabilities" && typ != strings.ToLower(typePostgresFlexibleServer)+"/capabilities" {
		return false
	}
	feature := func(name, status string) map[string]any { return map[string]any{"name": name, "status": status} }
	var editions, versions []any
	for _, tier := range postgresTiers {
		var skus, sizes []any
		for _, name := range slices.Sorted(maps.Keys(tier.skus)) {
			skus = append(skus, map[string]any{"name": name, "vCores": tier.skus[name], "supportedIops": 640 * tier.skus[name],
				"supportedMemoryPerVcoreMb": tier.memory, "supportedZones": []string{"1", "2", "3"}, "supportedHaMode": []string{}})
		}
		for gb := 32; gb <= 32768; gb *= 2 {
			sizes = append(sizes, map[string]any{"storageSizeMb": gb * 1024, "supportedIops": 120, "defaultIopsTier": "P4",
				"supportedIopsTiers": []any{map[string]any{"name": "P4", "iops": 120}}})
		}
		editions = append(editions, map[string]any{"name": tier.name, "defaultSkuName": tier.usual, "supportedServerSkus": skus,
			"supportedStorageEditions": []any{map[string]any{"name": "ManagedDisk", "defaultStorageSizeMb": 32768, "supportedStorageMb": sizes}}})
	}
	for _, v := range postgresVersions { // and no upgrade in place
		versions = append(versions, map[string]any{"name": v, "supportedVersionsToUpgrade": []string{}, "supportedFeatures": []any{}})
	}
	writeJSON(w, 200, map[string]any{"value": []any{map[string]any{
		"name": "FlexibleServerCapabilities", "supportedServerEditions": editions, "supportedServerVersions": versions,
		"supportedFeatures": []any{feature("OfferRestricted", "Disabled"), feature("ZoneRedundantHa", "Disabled"), feature("GeoBackup", "Disabled"),
			feature("OnlineResize", "Enabled"), feature("IndexTuning", "Disabled")},
	}}})
	return true
}
