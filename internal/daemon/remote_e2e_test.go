package daemon

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

// startRemoteDaemon: daemon + TLS frontend on 127.0.0.1:<free port>.
func startRemoteDaemon(t *testing.T) (sock, addr, secret string, stop func()) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	sock = filepath.Join(state, "godo.sock")
	d := New(sock)

	// Free port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = ln.Addr().String()
	_ = ln.Close()

	cert, sec, err := ensureRemoteIdentity(state)
	if err != nil {
		t.Fatal(err)
	}
	d.SetRemoteListen(addr)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitForSocket(t, sock, 2*time.Second)
	// Give the TLS goroutine a beat.
	time.Sleep(100 * time.Millisecond)
	return sock, addr, sec, func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("daemon did not stop")
		}
		_ = cert
	}
}

func fingerprintOf(t *testing.T, addr string) string {
	t.Helper()
	d := &net.Dialer{}
	td := &tls.Dialer{NetDialer: d, Config: &tls.Config{InsecureSkipVerify: true}}
	conn, err := td.DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	tlsConn := conn.(*tls.Conn)
	state := tlsConn.ConnectionState()
	sum := sha256.Sum256(state.PeerCertificates[0].Raw)
	_ = conn.Close()
	return hex.EncodeToString(sum[:])
}

func remoteClient(addr, secret, fp string) *proto.Client {
	return proto.NewRemoteClient(&proto.RemoteDial{
		Address:     addr,
		Secret:      secret,
		Fingerprint: fp,
	})
}

// TestRemoteE2EFullRoundTrip: TLS dial + auth, run a job over the wire,
// list it, verify it RAN on the same daemon (unix socket sees it too).
func TestRemoteE2EFullRoundTrip(t *testing.T) {
	sock, addr, secret, stop := startRemoteDaemon(t)
	defer stop()
	fp := fingerprintOf(t, addr)

	c := remoteClient(addr, secret, fp)
	ctx := context.Background()

	resp, err := c.Run(ctx, proto.RunRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 2"}})
	if err != nil {
		t.Fatalf("remote run: %v", err)
	}
	waitForQueueState(t, c, resp.Job.Hash, job.Running, 2*time.Second)

	// The LOCAL unix client sees the same job — one daemon, two fronts.
	local := proto.NewClient(sock)
	list, err := local.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, j := range list.Jobs {
		if j.Hash == resp.Job.Hash {
			found = true
		}
	}
	if !found {
		t.Fatal("remote-submitted job missing from local list")
	}
	_ = config.InitConfig
}

// TestRemoteE2EBadSecret: wrong secret = auth failed, no ops possible.
func TestRemoteE2EBadSecret(t *testing.T) {
	_, addr, _, stop := startRemoteDaemon(t)
	defer stop()
	fp := fingerprintOf(t, addr)

	c := remoteClient(addr, "wrong-secret", fp)
	_, err := c.List(context.Background())
	if err == nil {
		t.Fatal("bad secret must fail")
	}
	if !strings_Contains(err.Error(), "auth failed") {
		t.Fatalf("want auth failure, got: %v", err)
	}
}

// TestRemoteE2EFingerprintMismatch: a pinned fingerprint that doesn't
// match the server cert is a hard refusal (MITM alarm).
func TestRemoteE2EFingerprintMismatch(t *testing.T) {
	_, addr, secret, stop := startRemoteDaemon(t)
	defer stop()
	c := remoteClient(addr, secret, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef")
	_, err := c.List(context.Background())
	if err == nil {
		t.Fatal("fingerprint mismatch must fail")
	}
	if !strings_Contains(err.Error(), "CERT MISMATCH") {
		t.Fatalf("want cert mismatch, got: %v", err)
	}
}

func strings_Contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
