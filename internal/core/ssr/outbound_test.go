package ssr

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"sub2proxy/internal/core/ssr/transport/obfs"
	"sub2proxy/internal/core/ssr/transport/protocol"
	"sub2proxy/internal/core/ssr/transport/shadowstream"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	singjson "github.com/sagernet/sing/common/json"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/protocol/socks"
)

const (
	testLoopback        = "127.0.0.1"
	testFixtureCipher   = "aes-128-cfb"
	testFixturePassword = "synthetic-ssr-only"
	testRequestPayload  = "request through SSR"
	testReplyPayload    = "reply from SSR peer"
	testProbeTimeout    = 5 * time.Second
)

func newTestBox(ctx context.Context, config []byte, registry *outbound.Registry) (*box.Box, error) {
	ctx = box.Context(
		ctx,
		include.InboundRegistry(),
		registry,
		include.EndpointRegistry(),
		include.DNSTransportRegistry(),
		include.ServiceRegistry(),
		include.CertificateProviderRegistry(),
	)
	options, err := singjson.UnmarshalExtendedContext[option.Options](ctx, config)
	if err != nil {
		return nil, err
	}
	return box.New(box.Options{Context: ctx, Options: options})
}

func newTestBoxWithSSR(ctx context.Context, config []byte) (*box.Box, error) {
	registry := include.OutboundRegistry()
	RegisterOutbound(registry)
	return newTestBox(ctx, config, registry)
}

func TestStockRegistryRejectsSSR(t *testing.T) {
	instance, err := newTestBox(t.Context(), testSSRConfig(0, 1, testFixtureCipher, false), include.OutboundRegistry())
	if instance != nil {
		_ = instance.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "ShadowsocksR is deprecated and removed") {
		t.Fatalf("expected the upstream SSR stub to reject the config, got %v", err)
	}
}

func TestEmbeddedSSRRejectsUnsupportedCipher(t *testing.T) {
	instance, err := newTestBoxWithSSR(t.Context(), testSSRConfig(0, 1, "invalid-ssr-cipher", false))
	if instance != nil {
		_ = instance.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "unsupported ShadowsocksR cipher") {
		t.Fatalf("expected the SSR implementation to reject the cipher, got %v", err)
	}
}

func TestSSRCipherObfsProtocolCombinations(t *testing.T) {
	ciphers := []string{
		"none", "dummy",
		"aes-128-cfb", "aes-192-cfb", "aes-256-cfb",
		"aes-128-ctr", "aes-192-ctr", "aes-256-ctr",
		"aes-128-ofb", "aes-192-ofb", "aes-256-ofb",
		"rc4-md5", "rc4-md5-6", "chacha20-ietf",
	}
	for _, method := range ciphers {
		c, err := shadowstream.New(method, testFixturePassword)
		if err != nil {
			t.Fatalf("shadowstream.New(%q) failed: %v", method, err)
		}
		if len(c.Key()) == 0 {
			t.Fatalf("shadowstream.New(%q) returned empty key", method)
		}
	}

	baseCipher, err := shadowstream.New(testFixtureCipher, testFixturePassword)
	if err != nil {
		t.Fatal(err)
	}

	for _, obfsName := range []string{"plain", "http_simple", "http_post", "random_head", "tls1.2_ticket_auth"} {
		o, _, err := obfs.PickObfs(obfsName, &obfs.Base{
			Host:   "example.com",
			Port:   443,
			Key:    baseCipher.Key(),
			IVSize: baseCipher.IVSize(),
			Param:  "cdn.example.com",
		})
		if err != nil || o == nil {
			t.Fatalf("PickObfs(%q) failed: %v", obfsName, err)
		}
	}

	for _, protoName := range []string{"origin", "auth_sha1_v4", "auth_aes128_md5", "auth_aes128_sha1", "auth_chain_a", "auth_chain_b"} {
		p, err := protocol.PickProtocol(protoName, &protocol.Base{
			Key:      baseCipher.Key(),
			Overhead: 0,
			Param:    "1000:test",
		})
		if err != nil || p == nil {
			t.Fatalf("PickProtocol(%q) failed: %v", protoName, err)
		}
	}
}

func TestEmbeddedSSRForwarding(t *testing.T) {
	for _, tc := range []struct {
		name, network, target string
		udpConnect            bool
	}{
		{"tcp_domain", "tcp", "echo.sub2proxy.invalid:8443", false},
		{"udp_ip", "udp", "192.0.2.1:8443", false},
		{"udp_domain", "udp", "echo.sub2proxy.invalid:8443", false},
		{"udp_domain_connected", "udp", "echo.sub2proxy.invalid:8443", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), testProbeTimeout)
			defer cancel()

			destination := M.ParseSocksaddr(tc.target)
			relayPort, relayResult := startSSRRelay(t, tc.network, destination)
			mixedPort := freeSSRTestTCPPort(t)
			instance, err := newTestBoxWithSSR(ctx, testSSRConfig(mixedPort, relayPort, testFixtureCipher, tc.udpConnect))
			if err != nil {
				t.Fatal(err)
			}
			if err := instance.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := instance.Close(); err != nil {
					t.Errorf("close embedded instance: %v", err)
				}
			}()

			client := socks.NewClient(N.SystemDialer, M.ParseSocksaddrHostPort(testLoopback, uint16(mixedPort)), socks.Version5, "", "")
			conn, err := client.DialContext(ctx, tc.network, destination)
			if err != nil {
				t.Fatalf("dial Mixed via SOCKS5: %v", err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(testProbeTimeout)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(conn, testRequestPayload); err != nil {
				t.Fatal(err)
			}

			reply := make([]byte, 2048)
			var n int
			if tc.network == "udp" {
				n, err = conn.Read(reply)
			} else {
				n, err = io.ReadFull(conn, reply[:len(testReplyPayload)])
			}
			select {
			case peerErr := <-relayResult:
				if peerErr != nil {
					t.Fatalf("SSR peer: %v (client read: %v)", peerErr, err)
				}
			case <-ctx.Done():
				t.Fatalf("no round trip through the SSR peer: %v (client read: %v)", ctx.Err(), err)
			}
			if err != nil || string(reply[:n]) != testReplyPayload {
				t.Fatalf("expected the SSR peer reply, got %q and %v", reply[:n], err)
			}
		})
	}
}

func testSSRConfig(mixedPort, relayPort int, method string, udpConnect bool) []byte {
	var udpRule string
	if udpConnect {
		udpRule = `"rules":[{"network":"udp","action":"route-options","udp_connect":true}],`
	}
	return fmt.Appendf(nil, `{
  "log":{"level":"warn"},
  "inbounds":[{"type":"mixed","tag":"mixed","listen":"127.0.0.1","listen_port":%d}],
  "outbounds":[{
    "type":"shadowsocksr","tag":"ssr","server":"127.0.0.1","server_port":%d,
    "method":%q,"password":%q,"protocol":"origin","obfs":"plain"
  }],
  "route":{%s"final":"ssr"}
}`, mixedPort, relayPort, method, testFixturePassword, udpRule)
}

func freeSSRTestTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func startSSRRelay(t *testing.T, network string, destination M.Socksaddr) (int, <-chan error) {
	t.Helper()
	codec, err := shadowstream.New(testFixtureCipher, testFixturePassword)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	if network == "tcp" {
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() { result <- serveSSRTCPRelay(listener, codec, destination) }()
		return listener.Addr().(*net.TCPAddr).Port, result
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() { result <- serveSSRUDPRelay(codec.PacketConn(conn), destination) }()
	return conn.LocalAddr().(*net.UDPAddr).Port, result
}

func serveSSRTCPRelay(listener *net.TCPListener, codec *shadowstream.Cipher, destination M.Socksaddr) error {
	if err := listener.SetDeadline(time.Now().Add(testProbeTimeout)); err != nil {
		return err
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(testProbeTimeout)); err != nil {
		return err
	}
	stream := codec.StreamConn(conn)
	if err := checkSSRRequest(stream, destination); err != nil {
		return err
	}
	_, err = io.WriteString(stream, testReplyPayload)
	return err
}

func serveSSRUDPRelay(conn net.PacketConn, destination M.Socksaddr) error {
	if err := conn.SetDeadline(time.Now().Add(testProbeTimeout)); err != nil {
		return err
	}
	data := make([]byte, 2048)
	n, source, err := conn.ReadFrom(data)
	if err != nil {
		return err
	}
	packet := bytes.NewReader(data[:n])
	if err := checkSSRRequest(packet, destination); err != nil {
		return err
	}
	if packet.Len() != 0 {
		return fmt.Errorf("SSR request contains %d trailing bytes", packet.Len())
	}
	var reply bytes.Buffer
	if err := M.SocksaddrSerializer.WriteAddrPort(&reply, destination); err != nil {
		return err
	}
	reply.WriteString(testReplyPayload)
	_, err = conn.WriteTo(reply.Bytes(), source)
	return err
}

func checkSSRRequest(reader io.Reader, destination M.Socksaddr) error {
	actual, err := M.SocksaddrSerializer.ReadAddrPort(reader)
	if err != nil {
		return fmt.Errorf("decode target: %w", err)
	}
	if actual != destination {
		return fmt.Errorf("expected target %s, got %s", destination, actual)
	}
	request := make([]byte, len(testRequestPayload))
	if _, err := io.ReadFull(reader, request); err != nil {
		return err
	}
	if string(request) != testRequestPayload {
		return fmt.Errorf("unexpected relay request %q", request)
	}
	return nil
}
