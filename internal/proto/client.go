package proto

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Client is a thin wrapper that opens a fresh Unix-socket connection per Call.
type Client struct {
	SocketPath string

	// Remote transport (#66): when set, Dial uses TLS + auth instead of
	// the unix socket. Everything above Dial is transport-agnostic
	// (length-prefixed frames over any io.ReadWriteCloser).
	remote *RemoteDial
}

func NewClient(socketPath string) *Client {
	return &Client{SocketPath: socketPath}
}

// RemoteDial carries the TLS dial parameters for a named remote (#66).
type RemoteDial struct {
	Address     string
	Secret      string
	Fingerprint string // expected SHA256 of the server cert (hex, no colons); empty = pin on first connect (returned via PinnedFingerprint)
	// PinnedFingerprint is written back by Dial on first connect (TOFU).
	PinnedFingerprint string
}

// NewRemoteClient returns a Client speaking TLS to a remote daemon (#66).
func NewRemoteClient(rd *RemoteDial) *Client {
	return &Client{remote: rd}
}

// Dial opens a connection to the daemon: unix socket (local) or TLS +
// shared-secret auth (remote). The caller owns Close.
func (c *Client) Dial(ctx context.Context) (net.Conn, error) {
	if c.remote == nil {
		var d net.Dialer
		return d.DialContext(ctx, "unix", c.SocketPath)
	}
	return c.dialRemote(ctx)
}

// dialRemote: TLS (self-signed server; pin-or-TOFU), then the first
// frame must be an Auth request carrying the shared secret. The server
// rejects anything else, so a connection without the secret is useless.
func (c *Client) dialRemote(ctx context.Context) (net.Conn, error) {
	rd := c.remote
	var d net.Dialer
	tlsDialer := &tls.Dialer{
		NetDialer: &d,
		Config: &tls.Config{
			InsecureSkipVerify: true, // self-signed; pinning is below
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				if len(rawCerts) == 0 {
					return fmt.Errorf("remote: server sent no certificate")
				}
				sum := sha256.Sum256(rawCerts[0])
				fp := hex.EncodeToString(sum[:])
				if rd.Fingerprint == "" {
					rd.PinnedFingerprint = fp // TOFU: caller persists
					return nil
				}
				if !strings.EqualFold(fp, rd.Fingerprint) {
					return fmt.Errorf("remote: CERT MISMATCH — server fingerprint %s != pinned %s (possible MITM; update the fingerprint only if you re-trusted the daemon)", fp, rd.Fingerprint)
				}
				return nil
			},
		},
	}
	conn, err := tlsDialer.DialContext(ctx, "tcp", rd.Address)
	if err != nil {
		return nil, err
	}
	// Auth handshake: first frame on every connection.
	auth, _ := json.Marshal(AuthRequest{Secret: rd.Secret})
	if err := WriteFrame(conn, Request{Op: OpAuth, Body: auth}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var resp Response
	if err := ReadFrame(conn, &resp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, fmt.Errorf("remote auth failed: %s", resp.Error)
	}
	return conn, nil
}

// Call performs one request/response round-trip on a fresh connection.
func (c *Client) Call(ctx context.Context, req Request) (*Response, error) {
	conn, err := c.Dial(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if err := WriteFrame(conn, req); err != nil {
		return nil, fmt.Errorf("write request: %w", err)
	}
	var resp Response
	if err := ReadFrame(conn, &resp); err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	return &resp, nil
}

// Ping returns the daemon's PingResponse, or an error if the daemon is
// unreachable or returns a non-OK reply.
func (c *Client) Ping(ctx context.Context) (*PingResponse, error) {
	var out PingResponse
	if err := c.callTyped(ctx, Request{Op: OpPing}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Run launches a job. Returns the registered Job (with PID populated).
func (c *Client) Run(ctx context.Context, req RunRequest) (*RunResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var out RunResponse
	if err := c.callTyped(ctx, Request{Op: OpRun, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// List returns a snapshot of every registered job.
func (c *Client) List(ctx context.Context) (*ListResponse, error) {
	var out ListResponse
	if err := c.callTyped(ctx, Request{Op: OpList}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Stop SIGTERMs the running process associated with target (name or hash
// prefix). Idempotent for already-stopped jobs.
func (c *Client) Stop(ctx context.Context, target string) (*StopResponse, error) {
	body, _ := json.Marshal(TargetRequest{Target: target})
	var out StopResponse
	if err := c.callTyped(ctx, Request{Op: OpStop, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Restart stops the job (if running) and starts a fresh instance with the
// same spec. The returned Job carries the new PID and StartedAt.
func (c *Client) Restart(ctx context.Context, target string) (*RestartResponse, error) {
	body, _ := json.Marshal(TargetRequest{Target: target})
	var out RestartResponse
	if err := c.callTyped(ctx, Request{Op: OpRestart, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Remove drops a stopped job from the registry and deletes its log dir.
// Running or paused jobs are refused unless force is set, in which case the
// live process is stopped (TERM → KILL escalation) and waited on first.
func (c *Client) Remove(ctx context.Context, target string, force bool) (*RemoveResponse, error) {
	body, _ := json.Marshal(RemoveRequest{Target: target, Force: force})
	var out RemoveResponse
	if err := c.callTyped(ctx, Request{Op: OpRemove, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Pause sends SIGSTOP to the running job's process group, freezing it
// without ending the process. The PTY, ports, and memory remain held.
func (c *Client) Pause(ctx context.Context, target string) (*PauseResponse, error) {
	body, _ := json.Marshal(TargetRequest{Target: target})
	var out PauseResponse
	if err := c.callTyped(ctx, Request{Op: OpPause, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Resume sends SIGCONT to a paused job, returning it to running state.
func (c *Client) Resume(ctx context.Context, target string) (*ResumeResponse, error) {
	body, _ := json.Marshal(TargetRequest{Target: target})
	var out ResumeResponse
	if err := c.callTyped(ctx, Request{Op: OpResume, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LoadService imports a TOML service file at path into the daemon's
// services dir and registers it.
func (c *Client) LoadService(ctx context.Context, path string) (*LoadServiceResponse, error) {
	body, _ := json.Marshal(LoadServiceRequest{Path: path})
	var out LoadServiceResponse
	if err := c.callTyped(ctx, Request{Op: OpLoadService, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReloadServices rescans the services dir and applies changes.
func (c *Client) ReloadServices(ctx context.Context) (*ReloadServicesResponse, error) {
	var out ReloadServicesResponse
	if err := c.callTyped(ctx, Request{Op: OpReloadServices}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListServices returns the daemon's current view of loaded services.
func (c *Client) ListServices(ctx context.Context) (*ListServicesResponse, error) {
	var out ListServicesResponse
	if err := c.callTyped(ctx, Request{Op: OpListServices}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StartService asks the daemon to start a registered service by name.
func (c *Client) StartService(ctx context.Context, name string) (*StartServiceResponse, error) {
	body, _ := json.Marshal(StartServiceRequest{Name: name})
	var out StartServiceResponse
	if err := c.callTyped(ctx, Request{Op: OpStartService, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Shutdown asks the daemon to stop all running children, save state,
// and exit cleanly.
func (c *Client) Shutdown(ctx context.Context) error {
	var out ShutdownResponse
	return c.callTyped(ctx, Request{Op: OpShutdown}, &out)
}

// Logs returns the full contents of the job's combined output.log
// (PTY-merged stdout and stderr) with no size cap (#1), via the OpLogsStream
// path. Falls back to the legacy request/response OpLogs when the daemon
// predates 1.1 — with an actionable error if the legacy path hits its
// 4 MiB frame limit.
func (c *Client) Logs(ctx context.Context, target string) (*LogsResponse, error) {
	out, err := c.logsStream(ctx, target, 0)
	if err == nil {
		return out, nil
	}
	// Old daemons reject unknown ops with a plain error.
	if strings.Contains(err.Error(), "unknown op") {
		return c.logsLegacy(ctx, target)
	}
	return nil, err
}

// LogsTail is Logs with a server-side last-N-lines cap: the daemon
// streams only the tail (plus a truncation marker when history was cut).
// Used by attach replay and the TUI viewer so a 10 GB log doesn't replay
// into the terminal (#21). Falls back to the legacy path (no tail) when
// the daemon predates 1.1.
func (c *Client) LogsTail(ctx context.Context, target string, tailLines int) (*LogsResponse, error) {
	out, err := c.logsStream(ctx, target, tailLines)
	if err == nil {
		return out, nil
	}
	if strings.Contains(err.Error(), "unknown op") {
		return c.logsLegacy(ctx, target)
	}
	return nil, err
}

func (c *Client) logsStream(ctx context.Context, target string, tailLines int) (*LogsResponse, error) {
	body, _ := json.Marshal(LogsStreamRequest{Target: target, TailLines: tailLines})

	conn, err := c.Dial(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	if err := WriteFrame(conn, Request{Op: OpLogsStream, Body: body}); err != nil {
		return nil, err
	}
	var ack Response
	if err := ReadFrame(conn, &ack); err != nil {
		return nil, err
	}
	if !ack.OK {
		return nil, fmt.Errorf("%s", ack.Error)
	}

	var sb strings.Builder
	for {
		var df DataFrame
		if err := ReadFrame(conn, &df); err != nil {
			return nil, err
		}
		if len(df.Data) > 0 {
			sb.Write(df.Data)
		}
		if df.EOF {
			break
		}
	}
	return &LogsResponse{Output: sb.String()}, nil
}

// logsLegacy is the pre-1.1 one-shot path: a single Response frame, capped
// at MaxFrameSize.
func (c *Client) logsLegacy(ctx context.Context, target string) (*LogsResponse, error) {
	body, _ := json.Marshal(TargetRequest{Target: target})
	var out LogsResponse
	if err := c.callTyped(ctx, Request{Op: OpLogs, Body: body}, &out); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read response: EOF — the daemon is older than the CLI and the log exceeds its 4 MiB frame cap; run 'godo upgrade'")
		}
		return nil, err
	}
	return &out, nil
}

// Attach opens a bidirectional PTY-proxy stream to target. Returns an
// AttachStream that implements io.ReadWriter — Read returns PTY output
// bytes from the daemon, Write sends PTY input bytes back. Resize sends
// a window-size update. Close hangs up the connection cleanly.
// Attach opens a bidirectional PTY-proxy stream to target. With steal,
// any existing attach clients for the job are closed cleanly first — a
// session handoff; the job keeps running (#20).
func (c *Client) Attach(ctx context.Context, target string, steal bool) (*AttachStream, error) {
	body, _ := json.Marshal(AttachRequest{Target: target, Steal: steal})
	conn, err := c.Dial(ctx)
	if err != nil {
		return nil, err
	}
	if err := WriteFrame(conn, Request{Op: OpAttach, Body: body}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write attach req: %w", err)
	}
	var ack Response
	if err := ReadFrame(conn, &ack); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read attach ack: %w", err)
	}
	if !ack.OK {
		_ = conn.Close()
		return nil, fmt.Errorf("%s", ack.Error)
	}
	return &AttachStream{conn: conn}, nil
}

// AttachStream is the client side of an OpAttach connection.
type AttachStream struct {
	conn    net.Conn
	readBuf []byte // leftover bytes from a previous DataFrame

	writeMu sync.Mutex // serializes Write and Resize on the wire
}

// Read implements io.Reader. Returns PTY output bytes from the daemon.
// On a clean close from the daemon (EOF frame), returns io.EOF.
func (s *AttachStream) Read(p []byte) (int, error) {
	if len(s.readBuf) > 0 {
		n := copy(p, s.readBuf)
		s.readBuf = s.readBuf[n:]
		return n, nil
	}
	for {
		var df DataFrame
		if err := ReadFrame(s.conn, &df); err != nil {
			return 0, err
		}
		if df.EOF {
			return 0, io.EOF
		}
		if len(df.Data) == 0 {
			continue // resize-only or empty frame; keep reading
		}
		n := copy(p, df.Data)
		if n < len(df.Data) {
			s.readBuf = df.Data[n:]
		}
		return n, nil
	}
}

// Write implements io.Writer. Sends PTY input bytes to the daemon.
func (s *AttachStream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := WriteFrame(s.conn, DataFrame{Data: p}); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Resize sends a window-size update to the daemon.
func (s *AttachStream) Resize(cols, rows uint16) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return WriteFrame(s.conn, DataFrame{Resize: &Size{Cols: cols, Rows: rows}})
}

// Close sends an EOF frame and closes the underlying connection.
func (s *AttachStream) Close() error {
	s.writeMu.Lock()
	_ = WriteFrame(s.conn, DataFrame{EOF: true})
	s.writeMu.Unlock()
	return s.conn.Close()
}

// LogsFollow opens a streaming connection that first replays existing
// log content then forwards live writes. fn is called for every chunk.
// Returns when the daemon sends an EOF frame, the connection breaks,
// ctx is cancelled, or fn returns an error.
// LogsFollow streams the job's log: fn receives each chunk until the job
// exits or ctx is cancelled. The returned dropped count is the bytes this
// subscription missed (buffer-full viewer drops) — the on-disk log file is
// complete regardless (#2).
func (c *Client) LogsFollow(ctx context.Context, target string, fn func(chunk []byte) error) (uint64, error) {
	var dropped uint64
	body, _ := json.Marshal(TargetRequest{Target: target})

	conn, err := c.Dial(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	// Cancel via ctx by closing the conn from a goroutine.
	cancelCh := make(chan struct{})
	defer close(cancelCh)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-cancelCh:
		}
	}()

	if err := WriteFrame(conn, Request{Op: OpLogsFollow, Body: body}); err != nil {
		return 0, err
	}
	var ack Response
	if err := ReadFrame(conn, &ack); err != nil {
		return 0, err
	}
	if !ack.OK {
		return 0, fmt.Errorf("%s", ack.Error)
	}

	for {
		var df DataFrame
		if err := ReadFrame(conn, &df); err != nil {
			if errors.Is(err, io.EOF) {
				return dropped, nil
			}
			return dropped, err
		}
		if df.Dropped > 0 {
			dropped = df.Dropped
		}
		if len(df.Data) > 0 {
			if err := fn(df.Data); err != nil {
				return dropped, err
			}
		}
		if df.EOF {
			return dropped, nil
		}
	}
}

// Send injects data into a running job's stdin (#19). Errors if the job
// is not currently running.
func (c *Client) Send(ctx context.Context, target string, data []byte) (int, error) {
	body, _ := json.Marshal(SendRequest{Target: target, Data: data})
	var out SendResponse
	if err := c.callTyped(ctx, Request{Op: OpSend, Body: body}, &out); err != nil {
		return 0, err
	}
	return out.Bytes, nil
}

// Prune runs the retention + orphan sweep. apply=false is a dry run that
// reports what would go without deleting anything (#7).
func (c *Client) Prune(ctx context.Context, apply bool) (*PruneResponse, error) {
	body, _ := json.Marshal(PruneRequest{Apply: apply})
	var out PruneResponse
	if err := c.callTyped(ctx, Request{Op: OpPrune, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// callTyped is a helper that performs Call, checks OK, and unmarshals
// resp.Body into out.
func (c *Client) callTyped(ctx context.Context, req Request, out any) error {
	resp, err := c.Call(ctx, req)
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Error)
	}
	if out == nil || len(resp.Body) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.Body, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// Reachable returns true if the daemon answers a Ping within timeout.
func (c *Client) Reachable(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := c.Ping(ctx)
	if err == nil {
		return true
	}
	// A connection-refused or no-such-file error means not reachable; we want
	// to distinguish from a daemon that answered but errored. Future steps may
	// inspect the error type more carefully.
	var nerr *net.OpError
	if errors.As(err, &nerr) {
		return false
	}
	return false
}

// QueueList reports per-queue scheduler state (#64).
func (c *Client) QueueList(ctx context.Context) (*QueueListResponse, error) {
	var out QueueListResponse
	if err := c.callTyped(ctx, Request{Op: OpQueueList}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// QueuePause stops draining a queue; waiting jobs stay parked (#64).
func (c *Client) QueuePause(ctx context.Context, name string) (*QueueOpResponse, error) {
	body, _ := json.Marshal(QueueNameRequest{Name: name})
	var out QueueOpResponse
	if err := c.callTyped(ctx, Request{Op: OpQueuePause, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// QueueResume restarts draining and fills freed slots (#64).
func (c *Client) QueueResume(ctx context.Context, name string) (*QueueOpResponse, error) {
	body, _ := json.Marshal(QueueNameRequest{Name: name})
	var out QueueOpResponse
	if err := c.callTyped(ctx, Request{Op: OpQueueResume, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Pipe wires from-job's output into to-job's stdin, live (#65).
func (c *Client) Pipe(ctx context.Context, from, to string) (*PipeResponse, error) {
	body, _ := json.Marshal(PipeRequest{From: from, To: to})
	var out PipeResponse
	if err := c.callTyped(ctx, Request{Op: OpPipe, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Unpipe removes a live pipe edge (#65).
func (c *Client) Unpipe(ctx context.Context, from, to string) (*PipeResponse, error) {
	body, _ := json.Marshal(PipeRequest{From: from, To: to})
	var out PipeResponse
	if err := c.callTyped(ctx, Request{Op: OpUnpipe, Body: body}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpgradeLive triggers a zero-downtime daemon upgrade: the daemon hands
// its listener + running jobs' PTY masters to a fresh process (#67).
// Blocks until the new daemon is Ready (or the upgrade failed — the old
// daemon keeps serving either way).
func (c *Client) UpgradeLive(ctx context.Context) error {
	return c.callTyped(ctx, Request{Op: OpUpgradeLive}, nil)
}

// RemoveAll removes terminal jobs (default) or everything (--force),
// returning the count (#dogfood rm --all).
func (c *Client) RemoveAll(ctx context.Context, force bool) (int, error) {
	body, _ := json.Marshal(RemoveAllRequest{Force: force})
	var out RemoveAllResponse
	if err := c.callTyped(ctx, Request{Op: OpRemoveAll, Body: body}, &out); err != nil {
		return 0, err
	}
	return out.Removed, nil
}
