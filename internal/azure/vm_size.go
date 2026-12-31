package azure

import (
	"regexp"
	"strconv"
	"strings"
)

// What a VM size has, from its name (learn.microsoft.com/azure/
// virtual-machines/sizes, each series' page, read 2026-12-27).

// irregularSizes are those whose memory their name does not say, in MiB.
var irregularSizes = map[string]struct{ cpus, memory int }{
	"B1ls": {1, 512}, "B1s": {1, 1024}, "B1ms": {1, 2048}, "B2s": {2, 4096}, "B2ts_v2": {2, 1024},
	"DS1_v2": {1, 3584}, "DS2_v2": {2, 7168}, "DS3_v2": {4, 14336}, "DS4_v2": {8, 28672}, "DS5_v2": {16, 57344},
	"D1_v2": {1, 3584}, "D2_v2": {2, 7168}, "D3_v2": {4, 14336}, "D4_v2": {8, 28672}, "D5_v2": {16, 57344},
	"A1_v2": {1, 2048}, "A2_v2": {2, 4096}, "A4_v2": {4, 8192}, "A8_v2": {8, 16384},
}

// regularSize is a family letter, the vCPUs, what else it has and its version.
var regularSize = regexp.MustCompile(`^(B|D|E|F)(\d+)([a-z]*)(?:_v(\d+))?$`)

// vmSizeOf is a size's vCPUs and MiB, and 0 for one whose name says neither.
func vmSizeOf(size string) (cpus, memory int) {
	const prefix = "Standard_"
	if len(size) <= len(prefix) || size[:len(prefix)] != prefix {
		return 0, 0
	}
	size = size[len(prefix):]
	if s, ok := irregularSizes[size]; ok {
		return s.cpus, s.memory
	}
	m := regularSize.FindStringSubmatch(size)
	if m == nil {
		return 0, 0
	}
	cpus, _ = strconv.Atoi(m[2])
	version, _ := strconv.Atoi(m[4])
	low := strings.Contains(m[3], "l") // "low memory", half of its family's
	gib := 0
	switch {
	case m[1] == "B" && strings.Contains(m[3], "t"): // "tiny", and irregular
	case m[1] == "B" && version == 0 && m[3] == "ms", m[1] == "B" && version == 2, m[1] == "D" && version >= 3:
		gib = 4
	case m[1] == "E" && version >= 3 && cpus <= 64:
		gib = 8
	case m[1] == "F" && version == 2:
		gib = 2
	case m[1] == "F" && version >= 6 && m[3] == "as":
		gib = 4
	}
	if low && m[1] != "F" {
		gib /= 2
	}
	if gib == 0 {
		return 0, 0
	}
	return cpus, cpus * gib * 1024
}

// vmSize is what the engine asks a machine's container to keep to.
func (s *Server) vmSize(id string) (float64, int) {
	cpus, memory := vmSizeOf(str(objAt(s.storedBody(id), "properties", "hardwareProfile")["vmSize"]))
	return float64(cpus), memory
}
