package azure

import "testing"

// Rows of Microsoft's own tables, read 2026-12-27.
func TestVMSizes(t *testing.T) {
	for size, want := range map[string][2]int{
		"Standard_B1ls": {1, 512}, "Standard_B1s": {1, 1024}, "Standard_B2ms": {2, 8192}, "Standard_B20ms": {20, 81920},
		"Standard_B2ts_v2": {2, 1024}, "Standard_B2ls_v2": {2, 4096}, "Standard_B2s_v2": {2, 8192}, "Standard_B32ls_v2": {32, 65536},
		"Standard_DS1_v2": {1, 3584}, "Standard_D5_v2": {16, 57344}, "Standard_D2s_v3": {2, 8192}, "Standard_D96ds_v5": {96, 393216},
		"Standard_D8s_v6": {8, 32768}, "Standard_A2_v2": {2, 4096}, "Standard_E20s_v5": {20, 163840}, "Standard_F72s_v2": {72, 147456},
		"Standard_F8as_v6": {8, 32768},
		// Those whose names do not say, or that nobody has looked up.
		"Standard_E96s_v5": {}, "Standard_D11_v2": {}, "Standard_B2ats_v2": {}, "Standard_NC24": {}, "Standard_M8-2ms": {}, "": {}, "B1s": {}, "Basic_A1": {},
	} {
		if cpus, memory := vmSizeOf(size); cpus != want[0] || memory != want[1] {
			t.Errorf("%s: %d, %d, want %v", size, cpus, memory, want)
		}
	}
}
