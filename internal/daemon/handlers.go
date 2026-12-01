package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand"
	"net"
	"os"
	"time"

	"github.com/uhryniuk/godo/internal/buildinfo"
	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
	"github.com/uhryniuk/godo/internal/service"
)

func (d *Daemon) dispatch(req proto.Request) proto.Response {
	switch req.Op {
	case proto.OpPing:
		var uptime int64
		if !d.startedAt.IsZero() {
			uptime = int64(time.Since(d.startedAt).Seconds())
		}
		return ok(proto.PingResponse{
			Version:      Version,
			BuildVersion: buildinfo.Short(),
			PID:          os.Getpid(),
			UptimeSecs:   uptime,
		})
	case proto.OpRun:
		return d.handleRun(req)
	case proto.OpList:
		return d.handleList()
	case proto.OpStop:
		return d.handleStop(req)
	case proto.OpRestart:
		return d.handleRestart(req)
	case proto.OpRemove:
		return d.handleRemove(req)
	case proto.OpPause:
		return d.handlePause(req)
	case proto.OpUpgradeLive:
		return d.handleUpgradeLive()
	case proto.OpRemoveAll:
		return d.handleRemoveAll(req)
	case proto.OpPipe:
		return d.handlePipe(req)
	case proto.OpUnpipe:
		return d.handleUnpipe(req)
	case proto.OpQueueList:
		return d.handleQueueList()
	case proto.OpQueuePause:
		return d.handleQueuePauseResume(req, true)
	case proto.OpQueueResume:
		return d.handleQueuePauseResume(req, false)
	case proto.OpResume:
		return d.handleResume(req)
	case proto.OpLogs:
		return d.handleLogs(req)
	case proto.OpLoadService:
		return d.handleLoadService(req)
	case proto.OpReloadServices:
		return d.handleReloadServices()
	case proto.OpListServices:
		return d.handleListServices()
	case proto.OpStartService:
		return d.handleStartService(req)
	case proto.OpSend:
		return d.handleSend(req)
	case proto.OpPrune:
		return d.handlePrune(req)
	case proto.OpShutdown:
		return d.handleShutdown()
	default:
		return errf("unknown op: %s", req.Op)
	}
}

// armScheduledStart arms the delayed first start for hash (#14). The
// callback guards make a Stop/Remove during the wait win over the timer;
// CancelRestart in Stop/Remove/sweep cancels it outright.
func (d *Daemon) armScheduledStart(hash string, delay time.Duration) {
	d.runner.ScheduleRestart(hash, delay, func() {
		if d.runner.WasStopped(hash) {
			return
		}
		fresh, err := d.registry.GetCopy(hash)
		if err != nil || fresh.State != job.Pending {
			return
		}
		if fresh.Queue != "" {
			// Fire time is queue-submit time (#64).
			if _, err := d.queues.Submit(&fresh); err != nil {
				slog.Error("scheduled queue submit failed", "id", fresh.ShortID(), "err", err)
			}
			return
		}
		if err := d.runner.Start(&fresh); err != nil {
			slog.Error("scheduled start failed", "id", fresh.ShortID(), "err", err)
		}
	})
}

// handleSend injects bytes into a running job's stdin via a transient
// InputSource on the job's merger — exactly the path attach input takes,
// so ordering with any attached human client is the documented
// interleave (#19). The bytes are visible in output.log (PTY echo),
// keeping the log a complete record of the session.
func (d *Daemon) handleSend(req proto.Request) proto.Response {
	var body proto.SendRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode SendRequest: %v", err)
	}
	j, err := d.registry.Resolve(body.Target)
	if err != nil {
		return errf("%s: %v", body.Target, err)
	}
	merger := d.runner.InputMerger(j.Hash)
	if merger == nil {
		if j.State == job.Queued {
			return errf("job %s is queued (position %d in %q) — nothing to send to yet",
				j.Name, d.queues.Position(j.Hash, j.Queue), j.Queue)
		}
		return errf("job %s is not running — nothing to send to", j.Name)
	}
	if len(body.Data) == 0 {
		return errf("nothing to send")
	}
	src := merger.AddSource()
	defer src.Close() // waits for the buffered bytes to flush to the PTY
	if err := src.Send(body.Data); err != nil {
		return errf("send: %v", err)
	}
	return ok(proto.SendResponse{Bytes: len(body.Data)})
}

// handlePrune runs the retention + orphan sweeps. Default is a dry run:
// it reports exactly what would be removed without touching anything
// (#7). Apply executes for real.
func (d *Daemon) handlePrune(req proto.Request) proto.Response {
	var body proto.PruneRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode PruneRequest: %v", err)
	}
	dryRun := !body.Apply

	orphans := d.sweepOrphanDirs(dryRun)
	removed := d.sweepRetention(dryRun)

	resp := proto.PruneResponse{
		DryRun:     dryRun,
		OrphanDirs: orphans,
		Jobs:       len(removed),
	}
	for _, j := range removed {
		if j.CronSchedule != "" {
			resp.CronJobs++
		}
	}
	if len(removed) > 20 {
		removed = removed[:20]
	}
	for _, j := range removed {
		if j.Name != "" {
			resp.Samples = append(resp.Samples, j.Name)
		} else {
			resp.Samples = append(resp.Samples, j.ShortID())
		}
	}
	return ok(resp)
}

func (d *Daemon) handleShutdown() proto.Response {
	// Closing the listener happens in the shutdown goroutine after it
	// reads from shutdownCh. The current connection stays open long
	// enough for handleConn to write our response and close cleanly.
	select {
	case d.shutdownCh <- struct{}{}:
	default:
	}
	return ok(proto.ShutdownResponse{})
}

func toServiceInfo(s *service.Spec) proto.ServiceInfo {
	return proto.ServiceInfo{
		DependsOn: s.DependsOn,
		Name:      s.Name,
		Path:      s.Path,
		Command:   s.Command,
		Autostart: s.Autostart,
		Restart:   s.Restart,
		Cron:      s.Cron.Schedule,
	}
}

func (d *Daemon) handleLoadService(req proto.Request) proto.Response {
	var body proto.LoadServiceRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode LoadServiceRequest: %v", err)
	}
	if body.Path == "" {
		return errf("path is required")
	}
	spec, err := d.importServiceFile(body.Path)
	if err != nil {
		return errf("load: %v", err)
	}
	return ok(proto.LoadServiceResponse{Service: toServiceInfo(spec)})
}

func (d *Daemon) handleReloadServices() proto.Response {
	diff, errs := d.reloadServices()
	resp := proto.ReloadServicesResponse{
		Removed: diff.Removed,
	}
	for _, s := range diff.Added {
		resp.Added = append(resp.Added, toServiceInfo(s))
	}
	for _, s := range diff.Modified {
		resp.Modified = append(resp.Modified, toServiceInfo(s))
	}
	for _, e := range errs {
		resp.Errors = append(resp.Errors, e.Error())
	}
	return ok(resp)
}

func (d *Daemon) handleListServices() proto.Response {
	specs := d.svc.snapshot()
	infos := make([]proto.ServiceInfo, 0, len(specs))
	for _, s := range specs {
		infos = append(infos, toServiceInfo(s))
	}
	return ok(proto.ListServicesResponse{Services: infos})
}

// handleStart is universal (#13 PR A): `godo start <target>` starts a
// service by name, or re-runs a terminal job with its recorded spec —
// the "reusable alias" workflow, no service file required. Running or
// paused targets are refused with a hint; a pending scheduled start is
// refused with a cancel hint.
func (d *Daemon) handleStartService(req proto.Request) proto.Response {
	var body proto.StartServiceRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode: %v", err)
	}
	if body.Name == "" {
		return errf("target is required")
	}

	// Service by name first (systemd intuition): covers the case where
	// the service is installed but its job doesn't exist yet (e.g. a
	// never-autostarted dependency of a blocked dependent, #16).
	if spec := d.svc.findByName(body.Name); spec != nil {
		if hash, ok := d.findServiceJobHash(spec.Path); ok {
			if j, err := d.registry.GetCopy(hash); err == nil {
				if j.State == job.Running || j.State == job.Paused {
					return errf("service %q is already running (job %s); use 'godo restart' to restart it", spec.Name, j.ShortID())
				}
			}
		}
		if err := d.startServiceJob(spec); err != nil {
			return errf("start: %v", err)
		}
		hash, found := d.findServiceJobHash(spec.Path)
		if !found {
			return errf("internal: job not found after start")
		}
		snap, _ := d.registry.GetCopy(hash)
		return ok(proto.StartServiceResponse{Job: snap})
	}

	j, err := d.resolveTargetUnified(body.Name)
	if err != nil {
		return errf("%s: %v", body.Name, err)
	}

	// Service path: the resolved job belongs to a service file.
	if j.ServiceFile != "" {
		if spec := d.svc.findByPath(j.ServiceFile); spec != nil {
			if j.State == job.Running || j.State == job.Paused {
				return errf("service %q is already running (job %s); use 'godo restart' to restart it", spec.Name, j.ShortID())
			}
			if err := d.startServiceJob(spec); err != nil {
				return errf("start: %v", err)
			}
			hash, found := d.findServiceJobHash(spec.Path)
			if !found {
				return errf("internal: job not found after start")
			}
			snap, _ := d.registry.GetCopy(hash)
			return ok(proto.StartServiceResponse{Job: snap})
		}
		// Service file gone (reload removed it): fall through and treat
		// the entry as a plain terminal job.
	}

	switch j.State {
	case job.Running, job.Paused:
		return errf("job %s is %s — use 'godo restart' to restart it", j.Name, j.State)
	case job.Pending:
		if !j.RunAfter.IsZero() {
			return errf("job %s is scheduled for %s — 'godo stop %s' cancels the schedule",
				j.Name, j.RunAfter.Local().Format("15:04:05"), j.Name)
		}
		return errf("job %s is pending — use 'godo restart' to force", j.Name)
	}

	// Terminal job: re-run with the recorded spec (same hash, fresh run).
	if err := d.registry.Update(j.Hash, func(jj *job.Job) {
		jj.State = job.Pending
		jj.PID = 0
		jj.ExitCode = 0
		jj.ExitedAt = time.Time{}
		jj.FailStreak = 0
		jj.RestartsExhausted = false
		jj.RunAfter = time.Time{}
	}); err != nil {
		return errf("reset: %v", err)
	}
	fresh, err := d.registry.GetCopy(j.Hash)
	if err != nil {
		return errf("get: %v", err)
	}
	if err := d.runner.Start(&fresh); err != nil {
		return errf("start: %v", err)
	}
	snap, _ := d.registry.GetCopy(j.Hash)
	return ok(proto.StartServiceResponse{Job: snap})
}

// resolveTargetUnified implements the #13 resolution precedence:
// explicit job name (--name / cron) → service name → implicit job name
// (command-line-derived) → hash prefix. A target matching BOTH an
// explicit job name and a service name is an error (rename one). Service
// matches resolve to the service's job entry, so every verb
// (stop/restart/logs/…) works on services transparently.
func (d *Daemon) resolveTargetUnified(target string) (*job.Job, error) {
	if target == "" {
		return nil, fmt.Errorf("target is required")
	}

	// 1. Explicit job name.
	var explicit *job.Job
	for _, j := range d.registry.Snapshot() {
		j := j
		if j.Name == target && j.Named {
			explicit = &j
			break
		}
	}
	// 2. Service name (resolves to the service's job entry).
	var serviceJob *job.Job
	if spec := d.svc.findByName(target); spec != nil {
		if hash, ok := d.findServiceJobHash(spec.Path); ok {
			if j, err := d.registry.GetCopy(hash); err == nil {
				serviceJob = &j
			}
		}
	}
	if explicit != nil && serviceJob != nil {
		if explicit.Hash == serviceJob.Hash {
			// Same entry: the service's own job carries the service name.
			return serviceJob, nil
		}
		return nil, fmt.Errorf("ambiguous: %q names both a job and a service; rename one", target)
	}
	if explicit != nil {
		return explicit, nil
	}
	if serviceJob != nil {
		return serviceJob, nil
	}

	// 3. Implicit job name.
	for _, j := range d.registry.Snapshot() {
		j := j
		if j.Name == target {
			return &j, nil
		}
	}

	// 4. Hash prefix (registry.Resolve handles ambiguity).
	return d.registry.Resolve(target)
}

func (d *Daemon) resolveTarget(req proto.Request) (*job.Job, *proto.Response) {
	var body proto.TargetRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		r := errf("decode target: %v", err)
		return nil, &r
	}
	if body.Target == "" {
		r := errf("target is required")
		return nil, &r
	}
	j, err := d.resolveTargetUnified(body.Target)
	if err != nil {
		r := errf("%s: %v", body.Target, err)
		return nil, &r
	}
	return j, nil
}

func (d *Daemon) handleStop(req proto.Request) proto.Response {
	j, errResp := d.resolveTarget(req)
	if errResp != nil {
		return *errResp
	}
	// Queued job (#64): no process exists — cancel the line entry.
	if j.State == job.Queued {
		d.queues.Remove(j.Hash, j.Queue)
		if err := d.registry.Update(j.Hash, func(jj *job.Job) {
			jj.State = job.Cancelled
			jj.ExitedAt = time.Now()
		}); err != nil {
			return errf("cancel queued: %v", err)
		}
		snap, _ := d.registry.GetCopy(j.Hash)
		return ok(proto.StopResponse{Job: snap})
	}
	if err := d.runner.Stop(j.Hash); err != nil {
		return errf("stop: %v", err)
	}
	snap, _ := d.registry.GetCopy(j.Hash)
	return ok(proto.StopResponse{Job: snap})
}

func (d *Daemon) handleRestart(req proto.Request) proto.Response {
	j, errResp := d.resolveTarget(req)
	if errResp != nil {
		return *errResp
	}
	// Queued job (#64): stop = leave the line; restart = re-submit
	// through the queue (explicit intent, but the domain still applies).
	if j.State == job.Queued {
		d.queues.Remove(j.Hash, j.Queue)
		if err := d.registry.Update(j.Hash, func(jj *job.Job) {
			jj.State = job.Pending
		}); err != nil {
			return errf("reset queued: %v", err)
		}
		snap, _ := d.registry.GetCopy(j.Hash)
		if _, err := d.queues.Submit(&snap); err != nil {
			return errf("restart: queue submit: %v", err)
		}
		snap, _ = d.registry.GetCopy(j.Hash)
		return ok(proto.RestartResponse{Job: snap})
	}
	if err := d.stopAndWait(j.Hash); err != nil {
		return errf("restart: stop: %v", err)
	}
	// Manual restart clears the backoff budget (#3): a human said go.
	if err := d.registry.Update(j.Hash, func(j *job.Job) {
		j.State = job.Pending
		j.PID = 0
		j.ExitCode = 0
		j.ExitedAt = time.Time{}
		j.FailStreak = 0
		j.RestartsExhausted = false
	}); err != nil {
		return errf("reset: %v", err)
	}
	snap, _ := d.registry.GetCopy(j.Hash)
	if err := d.runner.Start(&snap); err != nil {
		return errf("start: %v", err)
	}
	snap, _ = d.registry.GetCopy(j.Hash)
	return ok(proto.RestartResponse{Job: snap})
}

// stopAndWait terminates hash's process and waits for the exit to be fully
// recorded: SIGCONT+SIGTERM, a 3s grace window, then SIGKILL with a further
// 2s. Polling registry state isn't enough: Stop sets state=Cancelled
// synchronously before the child has died, so a state-based wait would
// short-circuit and leave two processes racing for the same resources
// (e.g. a port). Gating on the per-proc done channel instead — the done
// channel closes only after the watcher has recorded terminal state (see
// runner.watch ordering).
//
// Shared by restart and `rm --force` (#4).
func (d *Daemon) stopAndWait(hash string) error {
	if err := d.runner.Stop(hash); err != nil {
		return fmt.Errorf("stop: %w", err)
	}
	done, isRunning := d.runner.WaitExit(hash)
	if !isRunning {
		return nil
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		// SIGTERM didn't land within the grace window — escalate.
		if err := d.runner.Kill(hash); err != nil {
			return fmt.Errorf("escalate to SIGKILL: %w", err)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			return fmt.Errorf("process for %s did not exit after SIGKILL", hash)
		}
	}
	return nil
}

func (d *Daemon) handlePause(req proto.Request) proto.Response {
	j, errResp := d.resolveTarget(req)
	if errResp != nil {
		return *errResp
	}
	if err := d.runner.Pause(j.Hash); err != nil {
		return errf("pause: %v", err)
	}
	snap, _ := d.registry.GetCopy(j.Hash)
	return ok(proto.PauseResponse{Job: snap})
}

func (d *Daemon) handleResume(req proto.Request) proto.Response {
	j, errResp := d.resolveTarget(req)
	if errResp != nil {
		return *errResp
	}
	if err := d.runner.Resume(j.Hash); err != nil {
		return errf("resume: %v", err)
	}
	snap, _ := d.registry.GetCopy(j.Hash)
	return ok(proto.ResumeResponse{Job: snap})
}

func (d *Daemon) handleRemove(req proto.Request) proto.Response {
	var body proto.RemoveRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode remove: %v", err)
	}
	if body.Target == "" {
		return errf("target is required")
	}
	j, err := d.registry.Resolve(body.Target)
	if err != nil {
		return errf("%s: %v", body.Target, err)
	}
	switch j.State {
	case job.Running, job.Paused:
		if !body.Force {
			return errf("job %s is %s — stop it first (godo stop %s) or use 'godo rm --force'", j.Name, j.State, j.Name)
		}
		// force: terminate the live process (running or frozen) and wait for
		// the exit to be recorded, so we never delete the log dir of, or
		// orphan, a still-alive process (#4).
		if err := d.stopAndWait(j.Hash); err != nil {
			return errf("rm --force: %v", err)
		}
	}
	// Pipe edges (#65): strip this job from any peer's persisted edge
	// fields — a removed endpoint must not leave stale arrows in list.
	for _, to := range j.PipedTo {
		_ = d.registry.Update(to, func(peer *job.Job) {
			peer.PipedFrom = removeStr(peer.PipedFrom, j.Hash)
		})
	}
	for _, from := range j.PipedFrom {
		_ = d.registry.Update(from, func(peer *job.Job) {
			peer.PipedTo = removeStr(peer.PipedTo, j.Hash)
		})
	}
	d.pipes.TeardownAllFor(j.Hash)
	logDir := j.LogDir
	d.runner.CancelRestart(j.Hash) // a pending backoff respawn must not fire post-remove (#3)
	d.registry.Remove(j.Hash)
	if logDir != "" {
		if err := os.RemoveAll(logDir); err != nil {
			slog.Warn("remove log dir", "path", logDir, "err", err)
		}
	}
	if err := d.Save(); err != nil {
		slog.Warn("save after remove", "err", err)
	}
	return ok(proto.RemoveResponse{ID: j.Hash})
}

func (d *Daemon) handleLogs(req proto.Request) proto.Response {
	j, errResp := d.resolveTarget(req)
	if errResp != nil {
		return *errResp
	}
	// Segment-aware (#60): rotation may have split history into files.
	body, _ := readLogAll(j.LogDir)
	return ok(proto.LogsResponse{Output: string(body)})
}

// handleLogsStream serves the one-shot log as DataFrames + EOF, with no
// size cap (#1). The legacy OpLogs request/response path is preserved for
// pre-1.1 CLIs, which cannot parse the stream shape.
func (d *Daemon) handleLogsStream(req proto.Request, conn net.Conn) {
	var body proto.LogsStreamRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		_ = proto.WriteFrame(conn, errf("decode target: %v", err))
		return
	}
	j, err := d.registry.Resolve(body.Target)
	if err != nil {
		_ = proto.WriteFrame(conn, errf("%s: %v", body.Target, err))
		return
	}
	if err := proto.WriteFrame(conn, proto.Response{OK: true}); err != nil {
		return
	}
	// Segment-aware (#60). frameWriter keeps the copy loop on the wire
	// protocol (io.Copy would write raw bytes otherwise).
	if body.TailLines > 0 {
		// Plan first so the truncation marker (#21 UX) can PRECEDE the
		// tail bytes — only when lines were actually cut.
		pieces, truncated, terr := planLogTail(j.LogDir, body.TailLines)
		if terr == nil && truncated {
			_ = proto.WriteFrame(conn, proto.DataFrame{
				Data: fmt.Appendf(nil, "[godo: showing last %d lines — full history: godo logs <id>]\n", body.TailLines),
			})
		}
		for _, p := range pieces {
			_, _ = copySegmentFrom(frameWriter{conn}, p.seg, p.offset, -1)
		}
	} else {
		_ = streamLogAll(frameWriter{conn}, j.LogDir)
	}
	_ = proto.WriteFrame(conn, proto.DataFrame{EOF: true})
}

// tailStartOffset returns the byte offset where the last maxLines of the
// file begin (0 if the whole file fits). Reads backwards in 64 KiB chunks
// counting newlines — no full-file read, so a 10 GB log tails as cheaply
// as a 1 KB one (#21).
func tailStartOffset(f *os.File, size int64, maxLines int) (int64, error) {
	if maxLines <= 0 || size == 0 {
		return 0, nil
	}
	const chunk = 64 << 10
	var (
		offset   = size
		newlines int
	)
	buf := make([]byte, chunk)
	for offset > 0 && newlines <= maxLines {
		step := int64(chunk)
		if offset < step {
			step = offset
		}
		offset -= step
		if _, err := f.ReadAt(buf[:step], offset); err != nil {
			return 0, err
		}
		for i := step - 1; i >= 0; i-- {
			if buf[i] == '\n' {
				newlines++
				if newlines > maxLines {
					// Start just after this newline.
					return offset + int64(i) + 1, nil
				}
			}
		}
	}
	return 0, nil
}

// handleLogsFollow streams the job's combined log: first replays the
// existing on-disk content up to the moment of subscription, then forwards
// live writes from the multiplexer until the job exits or the client
// disconnects. The replay/follow handoff is atomic: SubscribeWithLockedSnapshot
// captures the file size and registers the subscriber under the same
// mux lock, so no chunk is dropped or duplicated across the boundary.
func (d *Daemon) handleLogsFollow(req proto.Request, conn net.Conn) {
	j, errResp := d.resolveTarget(req)
	if errResp != nil {
		_ = proto.WriteFrame(conn, *errResp)
		return
	}
	if err := proto.WriteFrame(conn, proto.Response{OK: true}); err != nil {
		return
	}

	logDir := j.LogDir
	mux := d.runner.Multiplexer(j.Hash)

	var (
		sub     *Subscriber
		logSnap logState
	)
	if mux != nil {
		// Atomic handoff: the segment snapshot is captured under the mux
		// lock — and since the durable sink writes synchronously (#76),
		// the snapshot covers every byte mux'd to date. Rotated segments
		// are immutable; the active file's captured size is the boundary.
		s, snap, err := mux.SubscribeWithLockedSnapshot(func() (any, error) {
			return snapshotLogState(logDir), nil
		})
		if err == nil {
			sub = s
			logSnap, _ = snap.(logState)
			defer sub.Cancel()
		}
	} else {
		logSnap = snapshotLogState(logDir)
	}

	// Replay the frozen history boundary from disk (all segments, then
	// the active file up to the captured size).
	if err := streamLogPrefix(frameWriter{conn}, logDir, logSnap); err != nil {
		_ = proto.WriteFrame(conn, proto.DataFrame{EOF: true})
		return
	}

	// Forward live writes until the mux closes (job exit) or the client
	// disconnects (write fails).
	if sub != nil {
		for chunk := range sub.Ch {
			if err := proto.WriteFrame(conn, proto.DataFrame{Data: chunk}); err != nil {
				return
			}
		}
	}

	// Tell the viewer how much it personally missed (buffer-full drops).
	// The on-disk log file is complete regardless (#2).
	eof := proto.DataFrame{EOF: true}
	if sub != nil {
		eof.Dropped = sub.Dropped()
	}
	_ = proto.WriteFrame(conn, eof)
}

// handleAttach is the bidirectional PTY-proxy stream. The daemon
// subscribes the client to the job's output multiplexer and registers a
// new input source on the job's input merger. Output frames go from mux
// to client; input frames go from client to merger. Resize frames bypass
// the merger and call pty.Setsize on the master directly.
//
// The connection ends when EITHER side hangs up: the job exits (mux
// closes its subscriber channel) or the client disconnects (frame read
// fails). Both paths cleanly tear down the input source and subscription.
func (d *Daemon) handleAttach(req proto.Request, conn net.Conn) {
	var body proto.AttachRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		_ = proto.WriteFrame(conn, errf("decode attach: %v", err))
		return
	}
	j, err := d.registry.Resolve(body.Target)
	if err != nil {
		_ = proto.WriteFrame(conn, errf("%s: %v", body.Target, err))
		return
	}
	if j.State == job.Queued {
		_ = proto.WriteFrame(conn, errf("job %s is queued (position %d in %q) — attach once it starts",
			j.Name, d.queues.Position(j.Hash, j.Queue), j.Queue))
		return
	}

	mux := d.runner.Multiplexer(j.Hash)
	merger := d.runner.InputMerger(j.Hash)
	if mux == nil || merger == nil {
		_ = proto.WriteFrame(conn, errf("job %s is not running", j.Name))
		return
	}

	// Steal: close every existing attach client cleanly (EOF frame, then
	// conn close — their proxy restores the terminal via its EOF path).
	// A handoff, not a kill: the job keeps running (#20).
	if body.Steal {
		for _, old := range d.runner.StealAttachClients(j.Hash) {
			_ = proto.WriteFrame(old, proto.DataFrame{EOF: true})
			_ = old.Close()
		}
	}

	// Register BEFORE the ack so any client that has seen the ack is
	// guaranteed to be counted — an immediate List from the freshly
	// attached client must observe itself (raced on fast Linux runners,
	// caught by TestAttachCountsTransitions in #45).
	d.runner.RegisterAttachClient(j.Hash, conn)
	defer d.runner.UnregisterAttachClient(j.Hash, conn)

	if err := proto.WriteFrame(conn, proto.Response{OK: true}); err != nil {
		d.runner.UnregisterAttachClient(j.Hash, conn)
		return
	}

	sub := mux.Subscribe()
	src := merger.AddSource()

	// Client -> daemon: input bytes and resize events. Exits on EOF
	// frame or any read error (client disconnected).
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		for {
			var df proto.DataFrame
			if err := proto.ReadFrame(conn, &df); err != nil {
				return
			}
			if df.EOF {
				return
			}
			if df.Resize != nil {
				_ = d.runner.Resize(j.Hash, df.Resize.Cols, df.Resize.Rows)
				continue
			}
			if len(df.Data) > 0 {
				if err := src.Send(df.Data); err != nil {
					return
				}
			}
		}
	}()

	// Daemon -> client: forward mux output until the job exits or the
	// client goroutine signals exit.
	for {
		select {
		case <-clientDone:
			// Client disconnected. Tear down our half.
			sub.Cancel()
			src.Close()
			return
		case chunk, ok := <-sub.Ch:
			if !ok {
				// Job exited. Send EOF, close conn, wait for client
				// goroutine to notice and exit.
				_ = proto.WriteFrame(conn, proto.DataFrame{EOF: true})
				_ = conn.Close()
				<-clientDone
				src.Close()
				return
			}
			if err := proto.WriteFrame(conn, proto.DataFrame{Data: chunk}); err != nil {
				// Write failed (client gone). Close conn so the client
				// goroutine sees the read fail and exits.
				_ = conn.Close()
				<-clientDone
				sub.Cancel()
				src.Close()
				return
			}
		}
	}
}

// BackoffPolicy configures restart backoff (#3). Zero values keep the
// defaults; RestartMax < 0 means unlimited retries.
type BackoffPolicy struct {
	RestartMax       int
	BackoffResetSecs int
}

const (
	defaultRestartMax       = 20
	defaultBackoffResetSecs = 60
)

// SetRetention installs registry/log-dir housekeeping knobs (from
// config.toml [retention]). Call before Run (#7).
func (d *Daemon) SetRetention(rc config.RetentionConfig) {
	d.retention = rc
}

// SetLogRotation installs per-job output-log rotation knobs ([log]
// config, #60). Zero value = rotation off. Must be called before Listen
// (jobs started earlier keep their writer).
func (d *Daemon) SetLogRotation(rc config.ResolvedLogConfig) {
	d.runner.SetLogRotation(rc)
}

// SetQueues installs resolved [queues] definitions (#64). Empty map =
// no queueing anywhere. Must be called before Listen; queue definitions
// are config-static for the daemon's lifetime.
func (d *Daemon) SetQueues(rq config.ResolvedQueues) {
	d.queues.Configure(rq.ByName)
}

// SetRemoteListen installs the [remote] listen address (#66). Empty =
// remote off (default). Must be called before Run.
func (d *Daemon) SetRemoteListen(addr string) {
	d.remoteListen = addr
}

// SetHooks installs exit-hook commands (config.toml [hooks], #15).
func (d *Daemon) SetHooks(h config.HooksConfig) {
	d.hooksCfg = h
}

// SetDocs installs the embedded docs tree; Run materializes it under
// <configdir>/docs on every boot (#71).
func (d *Daemon) SetDocs(fsys fs.FS) {
	d.docsFS = fsys
}

// SetBackoffPolicy installs restart backoff knobs (from config.toml
// restart_max / backoff_reset_secs). Call before Run.
func (d *Daemon) SetBackoffPolicy(p BackoffPolicy) {
	if p.RestartMax == 0 {
		p.RestartMax = defaultRestartMax
	}
	if p.BackoffResetSecs == 0 {
		p.BackoffResetSecs = defaultBackoffResetSecs
	}
	d.restartMax = p.RestartMax
	d.backoffResetSecs = p.BackoffResetSecs
}

// jitter widens or narrows d by up to ±20% so simultaneous crash loops
// don't synchronize their retry ticks.
func jitter(d time.Duration) time.Duration {
	return d + time.Duration(float64(d)*(0.4*rand.Float64()-0.2))
}

// onJobExit applies the restart policy with exponential backoff (#3).
// Called from runner.watch after the terminal state is recorded.
func (d *Daemon) onJobExit(hash string, exitCode int, state job.State) {
	// Cancelled (or a Stop that won the race) is user intent: no restart.
	// on_exit hooks still fire — the job did reach a terminal state (#15).
	userStopped := state == job.Cancelled || d.runner.WasStopped(hash)

	snap, err := d.registry.GetCopy(hash)
	if err != nil {
		return
	}

	// Queue slot accounting (#64): a terminal exit frees the slot and
	// drains the waiting line. No-op for jobs without a queue.
	if snap.Queue != "" {
		d.queues.OnExit(hash, snap.Queue)
	}

	// Pipes (#65): an endpoint exit tears down every pipe touching it.
	// A's exit: mux channel close = natural EOF into B. B's exit: pump
	// sees the dead source. Edge fields stay persisted for re-arm on
	// restart — but a terminal (non-restarting) endpoint means the edge
	// is stale only until the other side restarts; keep fields.
	d.pipes.TeardownAllFor(hash)

	willRespawn := false
	if !userStopped && snap.Restart != job.RestartNo && snap.Restart.ShouldRestart(exitCode) {
		// Streak resets after a stable run (backoff_reset_secs, default
		// 60): a job that ran fine for a while and then failed starts
		// over cheap.
		streak := snap.FailStreak + 1
		if !snap.StartedAt.IsZero() &&
			time.Since(snap.StartedAt) >= time.Duration(d.backoffResetSecs)*time.Second {
			streak = 1
		}

		// Budget: after restart_max consecutive fast failures, stop
		// trying until a human intervenes.
		if d.restartMax > 0 && streak > d.restartMax {
			_ = d.registry.Update(hash, func(j *job.Job) {
				j.FailStreak = streak
				j.RestartsExhausted = true
			})
			slog.Warn("restart budget exhausted; leaving job failed",
				"id", snap.ShortID(), "name", snap.Name, "streak", streak,
				"max", d.restartMax, "hint", "godo restart <name> clears the budget")
		} else {
			willRespawn = true
			delay := jitter(job.BaseBackoff(streak))
			if err := d.registry.Update(hash, func(j *job.Job) {
				j.RestartCount++
				j.FailStreak = streak
				j.RestartsExhausted = false
				j.State = job.Pending
				j.PID = 0
				j.ExitCode = 0
				j.ExitedAt = time.Time{}
			}); err != nil {
				slog.Warn("restart: reset failed", "id", snap.ShortID(), "err", err)
				willRespawn = false
			} else {
				slog.Info("restart scheduled", "id", snap.ShortID(), "name", snap.Name,
					"streak", streak, "delay", delay.Round(time.Millisecond))
				// Arm the delayed respawn. Guards inside the callback make
				// a user Stop or Remove during the wait win over the timer.
				d.runner.ScheduleRestart(hash, delay, func() {
					if d.runner.WasStopped(hash) {
						return
					}
					fresh, err := d.registry.GetCopy(hash)
					if err != nil || fresh.State != job.Pending {
						return
					}
					// Queue re-entry (#64): ad-hoc jobs go to the queue
					// TAIL (a crasher re-queues politely behind new
					// work). Services bypass the queue — their daemon
					// comes back NOW, not behind a line (operator
					// decision, 2026-11-30).
					if fresh.Queue != "" && fresh.ServiceFile == "" {
						if _, err := d.queues.Submit(&fresh); err != nil {
							slog.Error("restart: queue submit failed", "id", fresh.ShortID(), "err", err)
						}
						return
					}
					if err := d.runner.Start(&fresh); err != nil {
						slog.Error("restart: start failed", "id", fresh.ShortID(), "err", err)
					}
				})
			}
		}
	}

	// Exit hooks (#15): fire after the registry save. only_final (default
	// true) suppresses them while the policy is about to respawn, so a
	// crash loop notifies once at exhaustion instead of every crash.
	snapCopy := snap
	d.fireExitHooks(&snapCopy, exitCode, state, !willRespawn)
}

func (d *Daemon) handleRun(req proto.Request) proto.Response {
	var body proto.RunRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode RunRequest: %v", err)
	}
	if body.Command == "" {
		return errf("command is required")
	}

	opts := []job.Option{}
	if body.Name != "" {
		opts = append(opts, job.WithName(body.Name))
	}
	if body.WorkingDir != "" {
		opts = append(opts, job.WithWorkingDir(body.WorkingDir))
	}
	if body.Env != nil {
		opts = append(opts, job.WithEnv(body.Env))
	}
	if body.EnvSnapshot != nil {
		opts = append(opts, job.WithEnvSnapshot(body.EnvSnapshot))
	}
	if body.Nice != 0 {
		opts = append(opts, job.WithNice(body.Nice))
	}
	if body.Restart != "" {
		opts = append(opts, job.WithRestart(job.RestartPolicy(body.Restart)))
	}
	scheduled := body.RunAfter.After(time.Now())
	if scheduled {
		opts = append(opts, job.WithRunAfter(body.RunAfter))
	}

	if body.Queue != "" {
		if _, defined := d.queues.LookupDef(body.Queue); !defined {
			return errf("queue %q is not defined in config.toml [queues]", body.Queue)
		}
	}
	if body.Queue != "" {
		opts = append(opts, job.WithQueue(body.Queue))
	}
	if body.Priority != 0 {
		opts = append(opts, job.WithPriority(body.Priority))
	}

	j := job.New(body.Command, body.Args, opts...)
	if err := d.registry.Add(j); err != nil {
		if errors.Is(err, ErrNameTaken) {
			// j.Name is the resolved name — body.Name may be empty for implicit
			// names, which previously produced the baffling 'name already in
			// use: ' with nothing after the colon (#5).
			return errf("%v", err)
		}
		return errf("register: %v", err)
	}
	if scheduled {
		// Delayed start (#14): the job sits Pending until RunAfter, kept
		// on the runner's timer registry (Stop/Remove cancel it). The
		// fire callback routes through the queue (#64) so a scheduled
		// job is queued when it becomes READY, not when it's submitted.
		d.armScheduledStart(j.Hash, time.Until(body.RunAfter))
	} else if j.Queue != "" {
		// Queue submit (#64): scheduler starts it now or parks it.
		if _, err := d.queues.Submit(j); err != nil {
			d.registry.Remove(j.Hash)
			return errf("queue submit: %v", err)
		}
	} else if err := d.runner.Start(j); err != nil {
		// Roll back the registration so we don't leak a Pending job that
		// never started.
		d.registry.Remove(j.Hash)
		return errf("start: %v", err)
	}
	// Return the post-Start snapshot under the registry lock so the
	// response sees the freshly-set PID and Running state.
	snap, err := d.registry.GetCopy(j.Hash)
	if err != nil {
		return errf("post-start get: %v", err)
	}
	return ok(proto.RunResponse{Job: snap})
}

func (d *Daemon) handleList() proto.Response {
	// Metrics are filtered to currently-live jobs: the sampler publishes
	// on a 2s tick and a just-exited job would otherwise carry a stale
	// sample for up to a full tick (#17).
	pidToHash := d.runner.LivePIDs()
	liveHashes := make(map[string]bool, len(pidToHash))
	for _, hash := range pidToHash {
		liveHashes[hash] = true
	}
	allMetrics := d.metrics.MetricsSnapshot()
	liveMetrics := make(map[string]proto.JobMetric, len(allMetrics))
	for h, m := range allMetrics {
		if liveHashes[h] {
			liveMetrics[h] = m
		}
	}

	return ok(proto.ListResponse{
		Jobs:     d.registry.Snapshot(),
		Dropped:  d.runner.DroppedTotals(),
		Attached: d.runner.AttachCounts(),
		Metrics:  liveMetrics,
	})
}

func errf(format string, args ...any) proto.Response {
	return proto.Response{OK: false, Error: fmt.Sprintf(format, args...)}
}

// frameWriter adapts a net.Conn to io.Writer on the wire protocol: every
// Write emits one DataFrame. Used by the segment copy loops (#60) so
// history replays arrive as frames, not raw bytes.
type frameWriter struct{ conn net.Conn }

func (fw frameWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := proto.WriteFrame(fw.conn, proto.DataFrame{Data: p}); err != nil {
		return 0, err
	}
	return len(p), nil
}

// handleQueueList reports per-queue scheduler state (#64).
func (d *Daemon) handleQueueList() proto.Response {
	infos := d.queues.List()
	out := make([]proto.QueueInfo, 0, len(infos))
	for _, qi := range infos {
		out = append(out, proto.QueueInfo{
			Name:        qi.Name,
			MaxParallel: qi.MaxParallel,
			Running:     qi.Running,
			Waiting:     qi.Waiting,
			Paused:      qi.Paused,
		})
	}
	return ok(proto.QueueListResponse{Queues: out})
}

// handleQueuePauseResume pauses/resumes a queue's draining (#64).
func (d *Daemon) handleQueuePauseResume(req proto.Request, pause bool) proto.Response {
	var body proto.QueueNameRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode queue name: %v", err)
	}
	if body.Name == "" {
		return errf("queue name is required")
	}
	if mp, defined := d.queues.LookupDef(body.Name); !defined {
		return errf("queue %q is not defined in config.toml [queues]", body.Name)
	} else if pause {
		d.queues.Pause(body.Name)
		slog.Info("queue paused", "queue", body.Name, "max_parallel", mp)
	} else {
		d.queues.Resume(body.Name)
		slog.Info("queue resumed", "queue", body.Name, "max_parallel", mp)
	}
	return ok(proto.QueueOpResponse{Name: body.Name, Paused: pause})
}

// handlePipe wires A's output into B's input (#65).
func (d *Daemon) handlePipe(req proto.Request) proto.Response {
	var body proto.PipeRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode pipe: %v", err)
	}
	from, err := d.registry.Resolve(body.From)
	if err != nil {
		return errf("from: %v", err)
	}
	to, err := d.registry.Resolve(body.To)
	if err != nil {
		return errf("to: %v", err)
	}
	if from.Hash == to.Hash {
		return errf("cannot pipe a job into itself")
	}
	if err := d.pipes.Pipe(from.Hash, to.Hash); err != nil {
		return errf("%v", err)
	}
	// Persist the edge on both jobs (dedup).
	_ = d.registry.Update(from.Hash, func(j *job.Job) {
		if !containsStr(j.PipedTo, to.Hash) {
			j.PipedTo = append(j.PipedTo, to.Hash)
		}
	})
	_ = d.registry.Update(to.Hash, func(j *job.Job) {
		if !containsStr(j.PipedFrom, from.Hash) {
			j.PipedFrom = append(j.PipedFrom, from.Hash)
		}
	})
	if err := d.Save(); err != nil {
		slog.Warn("save after pipe", "err", err)
	}
	armed := false
	for _, e := range d.pipes.Edges() {
		if e[0] == from.Hash && e[1] == to.Hash {
			armed = true
			break
		}
	}
	return ok(proto.PipeResponse{From: from.Hash, To: to.Hash, Armed: armed})
}

// handleUnpipe removes a pipe edge (#65).
func (d *Daemon) handleUnpipe(req proto.Request) proto.Response {
	var body proto.PipeRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode unpipe: %v", err)
	}
	from, err := d.registry.Resolve(body.From)
	if err != nil {
		return errf("from: %v", err)
	}
	to, err := d.registry.Resolve(body.To)
	if err != nil {
		return errf("to: %v", err)
	}
	d.pipes.Teardown(from.Hash, to.Hash)
	_ = d.registry.Update(from.Hash, func(j *job.Job) {
		j.PipedTo = removeStr(j.PipedTo, to.Hash)
	})
	_ = d.registry.Update(to.Hash, func(j *job.Job) {
		j.PipedFrom = removeStr(j.PipedFrom, from.Hash)
	})
	if err := d.Save(); err != nil {
		slog.Warn("save after unpipe", "err", err)
	}
	return ok(proto.PipeResponse{From: from.Hash, To: to.Hash})
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func removeStr(list []string, s string) []string {
	out := list[:0]
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

// handleUpgradeLive triggers the zero-downtime handoff (#67).
//
// The trigger runs ASYNC: tableflip's Upgrade waits for the OLD process
// to exit, and this very RPC connection is what keeps it alive — a
// synchronous trigger deadlocks (response waits Upgrade, Upgrade waits
// conn close). So: ack immediately, hand off ~100ms later (after the
// frame is flushed and the conn closed). Failure is logged loudly; the
// old daemon keeps serving (fallback = stop-and-restart).
func (d *Daemon) handleUpgradeLive() proto.Response {
	if d.upgrader == nil {
		return errf("live upgrade not enabled on this daemon")
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		if err := d.triggerLiveUpgrade(); err != nil {
			slog.Error("live upgrade failed (old daemon still running)", "err", err)
		}
	}()
	return ok(proto.UpgradeLiveResponse{})
}

// handleRemoveAll removes many jobs at once (#dogfood rm --all):
// terminal jobs (completed/failed/cancelled) + queued line entries by
// default; --force also stops and removes live ones (running/paused).
// Pipe edges are cleaned off surviving peers; the caller saves.
func (d *Daemon) handleRemoveAll(req proto.Request) proto.Response {
	var body proto.RemoveAllRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return errf("decode remove-all: %v", err)
	}
	removed := 0
	for _, snap := range d.registry.Snapshot() {
		live := snap.State == job.Running || snap.State == job.Paused
		if live && !body.Force {
			continue
		}
		if snap.State == job.Queued {
			d.queues.Remove(snap.Hash, snap.Queue)
		}
		// Pipe-edge cleanup on peers before the record disappears.
		for _, to := range snap.PipedTo {
			_ = d.registry.Update(to, func(peer *job.Job) {
				peer.PipedFrom = removeStr(peer.PipedFrom, snap.Hash)
			})
		}
		for _, from := range snap.PipedFrom {
			_ = d.registry.Update(from, func(peer *job.Job) {
				peer.PipedTo = removeStr(peer.PipedTo, snap.Hash)
			})
		}
		d.pipes.TeardownAllFor(snap.Hash)
		if live && body.Force {
			if err := d.stopAndWait(snap.Hash); err != nil {
				slog.Warn("remove-all: stop failed", "id", snap.ShortID(), "err", err)
			}
		}
		logDir := snap.LogDir
		d.runner.CancelRestart(snap.Hash)
		d.registry.Remove(snap.Hash)
		_ = os.RemoveAll(logDir)
		removed++
	}
	if err := d.Save(); err != nil {
		slog.Warn("save after remove-all", "err", err)
	}
	slog.Info("remove-all", "removed", removed, "force", body.Force)
	return ok(proto.RemoveAllResponse{Removed: removed})
}
