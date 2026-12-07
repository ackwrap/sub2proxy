package vless

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing-vmess/vless/encryption"
	M "github.com/sagernet/sing/common/metadata"
)

func newTestEncryptionClient(t *testing.T) *encryption.ClientInstance {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	crypt, err := encryption.NewClient("mlkem768x25519plus.native.0rtt." + base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	return crypt
}

func TestEncryptionHandshakeHonorsCancellation(t *testing.T) {
	crypt := newTestEncryptionClient(t)
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := (&vlessDialer{encryption: crypt}).applyEncryption(ctx, client)
		result <- err
	}()
	if _, err := server.Read(make([]byte, 4096)); err != nil {
		t.Fatalf("handshake did not begin: %v", err)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("wanted context cancellation, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not interrupt the blocked encryption handshake")
	}
}

type pipeDialer struct {
	conn net.Conn
}

func (d pipeDialer) DialContext(context.Context, string, M.Socksaddr) (net.Conn, error) {
	return d.conn, nil
}

func (d pipeDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("unexpected packet listener")
}

type writeErrorConn struct {
	net.Conn
	err error
}

func (c writeErrorConn) Write([]byte) (int, error) {
	return 0, c.err
}

func TestVLESSConnectClosesFailedEncryptionHandshake(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	writeErr := errors.New("fixture handshake write failed")
	h := &vlessDialer{
		dialer:     pipeDialer{conn: writeErrorConn{Conn: client, err: writeErr}},
		encryption: newTestEncryptionClient(t),
	}

	host := M.ParseSocksaddr("192.0.2.1:443")
	if conn, err := h.DialContext(context.Background(), "tcp", host); conn != nil || !errors.Is(err, writeErr) {
		t.Fatalf("dial returned %v, %v; want the handshake write error", conn, err)
	}
	_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := server.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the underlying connection stayed open: %v", err)
	}
}

func TestPacketAddrRejectsDomainsBeforeDialing(t *testing.T) {
	h := &vlessDialer{packetAddr: true}
	host := M.ParseSocksaddr("example.invalid:443")
	if _, err := h.DialContext(context.Background(), "udp", host); err == nil {
		t.Fatal("UDP dial accepted a domain destination")
	}
	if _, err := h.ListenPacket(context.Background(), host); err == nil {
		t.Fatal("UDP listen accepted a domain destination")
	}
}
