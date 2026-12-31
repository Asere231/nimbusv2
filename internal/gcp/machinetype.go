package gcp

import (
	"strconv"
	"strings"
)

// What a machine type has, from its name (docs.cloud.google.com/compute/docs/
// general-purpose-machines and compute-optimized-machines, read 2026-12-27).
// The shared-core ones may burst to all their vCPUs, and are given them.

var sharedCore = map[string]struct{ cpus, memory int }{
	"e2-micro": {2, 1024}, "e2-small": {2, 2048}, "e2-medium": {2, 4096},
	"f1-micro": {1, 614}, "g1-small": {1, 1741},
}

// memoryPerCPU is each family's MiB for a vCPU.
var memoryPerCPU = map[string]map[string]float64{
	"e2": usual(1024), "n2": usual(1024), "n2d": usual(1024), "t2d": usual(1024), "t2a": usual(1024),
	"c2": usual(2048), "c2d": usual(2048), "c3": usual(2048), "c3d": usual(2048), "n4": usual(2048),
	"n1": {"standard": 3840, "highmem": 6656, "highcpu": 921.6},
	"c4": {"standard": 3840, "highmem": 7936, "highcpu": 2048},
}

func usual(highcpu float64) map[string]float64 {
	return map[string]float64{"standard": 4096, "highmem": 8192, "highcpu": highcpu}
}

// machineSize is a type's vCPUs and MiB, and 0 for one whose name says neither.
func machineSize(name string) (cpus, memory int) {
	if s, ok := sharedCore[name]; ok {
		return s.cpus, s.memory
	}
	parts := strings.Split(name, "-")
	if at := len(parts) - 3; at >= 0 && at <= 1 && parts[at] == "custom" { // custom-2-4096, e2-custom-2-4096
		cpus, err := strconv.Atoi(parts[at+1])
		memory, err2 := strconv.Atoi(parts[at+2])
		if err == nil && err2 == nil {
			return cpus, memory
		}
		return 0, 0
	}
	if len(parts) == 4 && parts[3] == "lssd" {
		parts = parts[:3]
	}
	if len(parts) != 3 {
		return 0, 0
	}
	cpus, _ = strconv.Atoi(parts[2])
	memory = int(float64(cpus) * memoryPerCPU[parts[0]][parts[1]])
	if memory == 0 {
		return 0, 0
	}
	return cpus, memory
}

// instanceSize is what the engine asks an instance's container to keep to.
func (s *Server) instanceSize(link string) (float64, int) {
	res, err := s.store.Get(link)
	if err != nil {
		return 0, 0
	}
	cpus, memory := machineSize(lastSegment(str(bodyOf(res)["machineType"])))
	return float64(cpus), memory
}
