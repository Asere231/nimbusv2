package vm

import (
	"context"
	"log"
)

// An instance's size: what its type gives it of CPUs and memory, as limits on
// its container. A program that wants more memory than a small machine has is
// killed here as it is there, and one that wants more CPU waits.
//
// What a program reads is another matter: /proc says what this computer has, as
// it does in every container, so `free` and `nproc` show more than there is.
// And a type with more than this computer has is no promise of it.

func (e *Engine) size(i *Instance) (cpus float64, memory int64) {
	if e.cfg.Size == nil {
		return 0, 0
	}
	cpus, mib := e.cfg.Size(i.ResourceID)
	return cpus, int64(mib) << 20
}

// Resize gives an instance the limits of the type it has now. It fails without
// a word to the caller: the machine runs all the same.
func (e *Engine) Resize(ctx context.Context, i *Instance) {
	cpus, memory := e.size(i)
	if cpus == 0 && memory == 0 {
		return
	}
	if i.System != "" && memory > 0 {
		memory += machineOverhead // and the machine has it when it boots
	}
	if err := e.docker.SetLimits(ctx, i.Container, cpus, memory); err != nil {
		log.Printf("nimbus: instance %s keeps the CPUs and memory it had: %v", i.Name, err)
	}
}
