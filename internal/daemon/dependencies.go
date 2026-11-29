package daemon

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/service"
)

// Service dependency scheduling (#16): a K8s-style reconciler tick.
// Every 500ms the daemon scans services with depends_on whose job is
// pending-and-blocked; when every dependency satisfies its condition
// the job is promoted to Start. No per-dependency goroutines, nothing
// to clean up at shutdown.

const dependencyTick = 500 * time.Millisecond

// startDependencyLoop runs the reconciler until stop closes.
func (d *Daemon) startDependencyLoop(stop <-chan struct{}) {
	tick := time.NewTicker(dependencyTick)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			d.reconcileDependencies()
		}
	}
}

// reconcileDependencies promotes blocked service jobs whose deps are met.
func (d *Daemon) reconcileDependencies() {
	for _, spec := range d.svc.snapshot() {
		if len(spec.DependsOn) == 0 {
			continue
		}
		hash, ok := d.findServiceJobHash(spec.Path)
		if !ok {
			continue
		}
		snap, err := d.registry.GetCopy(hash)
		if err != nil || snap.State != job.Pending || snap.BlockedOn == "" {
			continue
		}
		unmet := d.unmetDeps(spec)
		if len(unmet) > 0 {
			joined := strings.Join(unmet, ",")
			if joined != snap.BlockedOn {
				_ = d.registry.Update(hash, func(j *job.Job) { j.BlockedOn = joined })
			}
			continue
		}
		// All deps satisfied: promote.
		_ = d.registry.Update(hash, func(j *job.Job) { j.BlockedOn = "" })
		fresh, err := d.registry.GetCopy(hash)
		if err != nil {
			continue
		}
		if err := d.runner.Start(&fresh); err != nil {
			if errors.Is(err, ErrShuttingDown) {
				continue
			}
			// keep blocked; the next tick retries via blocked_on reset below
			_ = d.registry.Update(hash, func(j *job.Job) { j.BlockedOn = strings.Join(spec.DependsOn, ",") })
		}
	}
}

// unmetDeps returns dependency names whose condition is not yet
// satisfied, in spec order.
func (d *Daemon) unmetDeps(spec *service.Spec) []string {
	var unmet []string
	for _, dep := range spec.DependsOn {
		cond := spec.DependsConditions[dep]
		if cond == "" {
			cond = "started"
		}
		if !d.depSatisfied(dep, cond) {
			unmet = append(unmet, dep)
		}
	}
	return unmet
}

// depSatisfied evaluates one dependency condition (#16):
//   - started (default): the dep's job is running or paused
//   - exited: the dep's job reached completed (init-job style)
//   - healthy: started AND the dep's [health] probe currently passes
func (d *Daemon) depSatisfied(name, cond string) bool {
	spec := d.svc.findByName(name)
	if spec == nil {
		return false
	}
	hash, ok := d.findServiceJobHash(spec.Path)
	if !ok {
		return false
	}
	snap, err := d.registry.GetCopy(hash)
	if err != nil {
		return false
	}
	switch cond {
	case "exited":
		return snap.State == job.Completed
	case "healthy":
		if snap.State != job.Running && snap.State != job.Paused {
			return false
		}
		return d.healthProbeOK(spec, snap)
	default: // started
		return snap.State == job.Running || snap.State == job.Paused
	}
}

// healthProbeOK runs the service's [health] probes: log-grep and/or tcp
// dial. All configured probes must pass (#16).
func (d *Daemon) healthProbeOK(spec *service.Spec, snap job.Job) bool {
	if spec.Health.Log != "" {
		re, err := regexp.Compile(spec.Health.Log)
		if err != nil {
			return false
		}
		logPath := filepath.Join(snap.LogDir, outputLogName)
		body, err := os.ReadFile(logPath)
		if err != nil {
			return false
		}
		// Tail only: probes look for recent readiness lines.
		b := body
		if len(b) > 64<<10 {
			b = b[len(b)-64<<10:]
		}
		if !re.Match(b) {
			return false
		}
	}
	if spec.Health.TCP != "" {
		conn, err := net.DialTimeout("tcp", spec.Health.TCP, 2*time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
	}
	return true
}
