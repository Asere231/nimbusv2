package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// RoleStep is the role label of a step's container. Not the engine's own, so
// that a restart never takes one for a service; a delete finds it all the
// same, by the resource it belongs to.
const RoleStep = "step"

// Step is a container run to its end for a service, before it starts: the one
// that puts a web app's code in its volume, and builds it.
//
// It never has a network. What it needs is mounted into it.
type Step struct {
	ResourceID string
	Name       string
	Image      string
	// Command replaces the image's entrypoint, and has to be given.
	Command   []string
	Env       map[string]string
	Volumes   map[string]string // volume name -> container path
	VolumesRO map[string]string // host directory -> container path
}

// StepFailed is a step whose process ended with something other than 0.
type StepFailed struct {
	Code   int
	Output string // the last of what it printed
}

func (e *StepFailed) Error() string {
	if e.Output == "" {
		return fmt.Sprintf("it ended with exit code %d and printed nothing", e.Code)
	}
	return e.Output
}

// stepPoll is how often a running step is looked at.
const stepPoll = 100 * time.Millisecond

// RunStep runs a step and waits for its end. It counts as a start of the
// service: a delete, a newer start and a shutdown call it off and wait for it.
// Its container is always removed, one a killed Nimbus left included, so a
// step has to be one that can be run again from the beginning.
func (e *Engine) RunStep(ctx context.Context, st Step) error {
	svc := &Service{ResourceID: st.ResourceID, Name: st.Name}
	if !e.beginStart() {
		return errShuttingDown(svc)
	}
	defer e.endStart()
	ctx, end, err := e.inFlight.Begin(ctx, st.ResourceID)
	defer end()
	if err != nil {
		return err
	}
	if e.cfg.Wanted != nil && !e.cfg.Wanted(st.ResourceID) {
		return errDeleted(svc)
	}
	if err := e.docker.Available(ctx); err != nil {
		return err
	}
	if err := e.ensureImage(ctx, st.Image); err != nil {
		return err
	}
	name := docker.Name(e.cfg.NamePrefix+"-step", st.ResourceID, st.Name)
	remove := func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = e.docker.Remove(c, name)
	}
	remove()
	defer remove()
	start, cancel := e.uncancelled(ctx)
	defer cancel()
	if _, err := e.docker.Run(start, docker.RunOptions{
		Name: name, Image: st.Image, Network: "none",
		Entrypoint: entrypointOf(st.Command), Args: commandArgs(st.Command, nil),
		Env: st.Env, Volumes: st.Volumes, VolumesRO: st.VolumesRO,
		Labels: map[string]string{
			docker.LabelService: st.Name, docker.LabelResource: st.ResourceID, docker.LabelRole: RoleStep,
		},
	}); err != nil {
		return err
	}
	return e.waitStep(ctx, svc, name)
}

// waitStep waits for the end of a container that is to end by itself.
func (e *Engine) waitStep(ctx context.Context, svc *Service, name string) error {
	for {
		c, err := e.docker.Inspect(ctx, name)
		if err != nil {
			return err
		}
		if c.Status == "exited" {
			if c.ExitCode == 0 {
				return nil
			}
			out, _ := e.docker.Logs(ctx, name, time.Time{})
			return &StepFailed{Code: c.ExitCode, Output: lastLines(out)}
		}
		if e.isClosing() {
			return errShuttingDown(svc)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(stepPoll):
		}
	}
}

// runInit runs a replica's init containers. They stay, ended, for as long as
// the replica does: another container may have their volumes, and what they
// printed can be read.
func (e *Engine) runInit(ctx context.Context, svc *Service, main string, replica int) error {
	for _, s := range svc.Init {
		name := sidecarName(e.cfg.NamePrefix, svc, replica, s.Name)
		_ = e.docker.Remove(ctx, name)
		rctx, cancel := e.uncancelled(ctx)
		_, err := e.docker.Run(rctx, docker.RunOptions{
			Name: name, Image: s.Image, Env: s.Env, WorkDir: s.WorkDir, CPUs: s.CPUs, Memory: s.Memory,
			Entrypoint: entrypointOf(s.Command), Args: commandArgs(s.Command, s.Args),
			Anonymous: s.EmptyDirs, VolumesFrom: e.initNames(svc, replica, s.VolumesFrom), Mounts: s.Mounts,
			Labels: map[string]string{
				docker.LabelService: svc.Name, docker.LabelResource: svc.ResourceID, docker.LabelRole: RoleStep, labelOwner: main,
			},
		})
		cancel()
		if err == nil {
			err = e.waitStep(ctx, svc, name)
		}
		if err != nil {
			return fmt.Errorf("the init container %q of %s: %w", s.Name, svc.Name, err)
		}
	}
	return nil
}

// initNames is what a replica's init containers are called.
func (e *Engine) initNames(svc *Service, replica int, names []string) []string {
	var out []string
	for _, n := range names {
		out = append(out, sidecarName(e.cfg.NamePrefix, svc, replica, n))
	}
	return out
}

// ErrImagePull is in the error of a start whose image is not here and could
// not be fetched.
var ErrImagePull = errors.New("pulling")

// ensureImage pulls an image that is not here.
func (e *Engine) ensureImage(ctx context.Context, image string) error {
	if present, err := e.docker.ImagePresent(ctx, image); err == nil && !present {
		if err := e.docker.Pull(ctx, image); err != nil {
			return fmt.Errorf("%w %s: %w\n\nPre-pull it while online: docker pull %s", ErrImagePull, image, err, image)
		}
	}
	return nil
}

// lastLines is the end of what a container printed.
func lastLines(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > failedLines {
		lines = lines[len(lines)-failedLines:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ContainerName is what the container of a service is called, whether or not
// it is there.
func (e *Engine) ContainerName(resourceID, name string) string {
	return docker.Name(e.cfg.NamePrefix, resourceID, name)
}
