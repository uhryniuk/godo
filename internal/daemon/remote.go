package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/uhryniuk/godo/internal/proto"
)

// Remote frontend (#66): the daemon optionally serves TCP+TLS (pueue
// model) so clients on other machines drive the same daemon. The unix
// socket stays default+always-on — remote is additive.
//
// Auth = shared secret + cert pinning:
//   - The daemon generates a self-signed cert at first boot (persisted
//     in the state dir) and a shared secret (0600 file). The operator
//     copies the secret to client machines.
//   - Every remote connection's FIRST frame must be Auth{secret}
//     (constant-time compare); anything else is rejected and closed.
//   - Clients pin the server cert fingerprint on first connect (TOFU)
//     and refuse mismatches forever after — a swapped cert is a loud
//     MITM alarm, not a silent accept.
//
// The wire protocol is unchanged: length-prefixed frames over any
// io.ReadWriteCloser — TLS just swaps the transport.

const (
	remoteCertFile   = "remote-cert.pem"
	remoteKeyFile    = "remote-key.pem"
	remoteSecretFile = "remote-secret"
)

// RemoteConfig is the [remote] server section (#66).
type RemoteConfig struct {
	// Listen is the TCP address to serve (e.g. "127.0.0.1:7700").
	// Empty = remote off (default).
	Listen string
}

// ensureRemoteIdentity loads or creates the cert pair + secret in the
// state dir. Returns the TLS certificate and the secret.
func ensureRemoteIdentity(stateDir string) (tls.Certificate, string, error) {
	certPath := filepath.Join(stateDir, remoteCertFile)
	keyPath := filepath.Join(stateDir, remoteKeyFile)
	secretPath := filepath.Join(stateDir, remoteSecretFile)

	if _, err := os.Stat(certPath); errors.Is(err, os.ErrNotExist) {
		if err := generateSelfSigned(certPath, keyPath); err != nil {
			return tls.Certificate{}, "", fmt.Errorf("generate remote cert: %w", err)
		}
		slog.Info("remote: generated self-signed certificate", "cert", certPath)
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("load remote cert: %w", err)
	}

	secret, err := os.ReadFile(secretPath)
	if errors.Is(err, os.ErrNotExist) {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return tls.Certificate{}, "", err
		}
		secret = []byte(fmt.Sprintf("%x", raw))
		if werr := os.WriteFile(secretPath, secret, 0o600); werr != nil {
			return tls.Certificate{}, "", fmt.Errorf("write remote secret: %w", werr)
		}
		slog.Info("remote: generated shared secret", "path", secretPath)
	} else if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("read remote secret: %w", err)
	}
	return cert, string(secret), nil
}

// generateSelfSigned writes a 10-year cert for any IP/hostname (clients
// pin fingerprints, not names).
func generateSelfSigned(certPath, keyPath string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return err
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "godo-remote"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return err
	}
	return os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)
}

// serveRemote accepts TLS connections until ln closes or ctx cancels.
// remoteAuthed tracks per-connection auth so one bad secret can't ride
// a connection.
func (d *Daemon) serveRemote(ctx context.Context, ln net.Listener, cert tls.Certificate, secret string) {
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			default:
			}
			slog.Warn("remote accept", "err", err)
			return
		}
		tc := tls.Server(conn, tlsCfg)
		go func() {
			defer func() {
				_ = tc.Close()
			}()
			if err := tc.HandshakeContext(ctx); err != nil {
				slog.Warn("remote tls handshake", "err", err)
				return
			}
			// First frame MUST be Auth{secret} (constant-time).
			var req proto.Request
			_ = tc.SetReadDeadline(time.Now().Add(10 * time.Second))
			if err := proto.ReadFrame(tc, &req); err != nil {
				return
			}
			_ = tc.SetReadDeadline(time.Time{})
			if req.Op != proto.OpAuth || !authSecretEqual(secret, req.Body) {
				_ = proto.WriteFrame(tc, proto.Response{OK: false, Error: "auth failed"})
				slog.Warn("remote: auth failed", "remote", tc.RemoteAddr())
				return
			}
			_ = proto.WriteFrame(tc, proto.Response{OK: true})
			// Same dispatch as the unix socket — transport-agnostic frames.
			d.handleConn(tc)
		}()
	}
}

// authSecretEqual is a constant-time secret compare over the raw JSON
// body.
func authSecretEqual(secret string, body []byte) bool {
	var ar proto.AuthRequest
	if err := json.Unmarshal(body, &ar); err != nil {
		return false
	}
	a := []byte(secret)
	b := []byte(ar.Secret)
	if len(a) != len(b) {
		// Still do a compare to keep timing flat; lengths differ so it
		// fails regardless.
		subtle.ConstantTimeCompare(a, a)
		return false
	}
	return subtle.ConstantTimeCompare(a, b) == 1
}
