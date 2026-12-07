package core

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"sub2proxy/internal/core/ssr"
	"sub2proxy/internal/core/vless"

	"github.com/sagernet/sing-box/adapter/endpoint"
	"github.com/sagernet/sing-box/adapter/outbound"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/include"
)

// OutboundRegistrar registers one or more custom outbound constructors into a
// sing-box outbound.Registry before box configuration decoding.
type OutboundRegistrar func(registry *outbound.Registry)

var (
	customOutboundsMu sync.RWMutex
	customOutbounds   = make(map[string]OutboundRegistrar)
)

// nonNodeOutbounds are sing-box built-in internal/utility outbounds that are
// registered in include.OutboundRegistry() but are not standalone remote
// subscription proxy nodes.
var nonNodeOutbounds = map[string]struct{}{
	C.TypeDirect:    {},
	C.TypeBlock:     {},
	C.TypeBridge:    {},
	C.TypeSelector:  {},
	C.TypeURLTest:   {},
	C.TypeDNS:       {},
	C.TypeTor:       {},
	C.TypeShadowTLS: {},
}

// supportedNodeEndpoints lists endpoint types supported as subscription nodes
// when built into the embedded sing-box core.
var supportedNodeEndpoints = map[string]func() bool{
	C.TypeWireGuard: func() bool { return embeddedBuildHasWireGuard },
}

func init() {
	RegisterCustomOutbound(C.TypeShadowsocksR, ssr.RegisterOutbound)
	RegisterCustomOutbound(C.TypeVLESS, vless.RegisterOutbound)
}

// RegisterCustomOutbound registers (or replaces) a custom outbound protocol
// registrar for the embedded sing-box core. Passing a nil registrar removes the
// custom registration for protocolType.
func RegisterCustomOutbound(protocolType string, registrar OutboundRegistrar) {
	canonical := NormalizeProtocolForCore(protocolType)
	if canonical == "" {
		return
	}
	customOutboundsMu.Lock()
	defer customOutboundsMu.Unlock()
	if registrar == nil {
		delete(customOutbounds, canonical)
		return
	}
	customOutbounds[canonical] = registrar
}

// BuildOutboundRegistry constructs a fresh sing-box outbound registry starting
// from include.OutboundRegistry() and applying all registered custom outbounds.
func BuildOutboundRegistry() *outbound.Registry {
	registry := include.OutboundRegistry()

	customOutboundsMu.RLock()
	keys := make([]string, 0, len(customOutbounds))
	for k := range customOutbounds {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	registrars := make([]OutboundRegistrar, 0, len(keys))
	for _, k := range keys {
		if fn := customOutbounds[k]; fn != nil {
			registrars = append(registrars, fn)
		}
	}
	customOutboundsMu.RUnlock()

	for _, register := range registrars {
		register(registry)
	}
	return registry
}

// BuildEndpointRegistry constructs a fresh sing-box endpoint registry.
func BuildEndpointRegistry() *endpoint.Registry {
	return include.EndpointRegistry()
}

// NormalizeProtocolForCore maps common subscription/parser protocol aliases to
// their canonical sing-box outbound/endpoint type names.
func NormalizeProtocolForCore(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "ssr", "shadowsocksr":
		return C.TypeShadowsocksR
	case "ss", "shadowsocks":
		return C.TypeShadowsocks
	case "hy2", "hysteria2":
		return C.TypeHysteria2
	case "wg", "wireguard":
		return C.TypeWireGuard
	case "socks5", "socks4", "socks4a", "socks":
		return C.TypeSOCKS
	case "https", "http":
		return C.TypeHTTP
	default:
		return strings.ToLower(strings.TrimSpace(proto))
	}
}

// EmbeddedSupportedProtocols dynamically inspects BuildOutboundRegistry() and
// BuildEndpointRegistry() to return the set of canonical remote proxy node
// protocol types supported by the embedded sing-box engine (excluding internal
// outbounds and un-overridden removed/build-tag stubs).
func EmbeddedSupportedProtocols() map[string]bool {
	outReg := BuildOutboundRegistry()
	epReg := BuildEndpointRegistry()

	customOutboundsMu.RLock()
	customSet := make(map[string]struct{}, len(customOutbounds))
	for k := range customOutbounds {
		customSet[k] = struct{}{}
	}
	customOutboundsMu.RUnlock()

	supported := make(map[string]bool)

	for _, typ := range outReg.OptionTypes() {
		if _, ok := outReg.CreateOptions(typ); !ok {
			continue
		}
		if _, internal := nonNodeOutbounds[typ]; internal {
			continue
		}
		_, isCustom := customSet[typ]
		if !isCustom && isUnbuiltOrRemovedOutboundStub(typ) {
			continue
		}
		supported[typ] = true
	}

	for _, typ := range epReg.OptionTypes() {
		if _, ok := epReg.CreateOptions(typ); !ok {
			continue
		}
		checkFn, allowed := supportedNodeEndpoints[typ]
		if !allowed || !checkFn() {
			continue
		}
		supported[typ] = true
	}

	return supported
}

func isUnbuiltOrRemovedOutboundStub(typ string) bool {
	switch typ {
	case C.TypeShadowsocksR:
		// Upstream sing-box registers a removed stub; only supported when overridden via RegisterCustomOutbound.
		return true
	case C.TypeWireGuard:
		// WireGuard outbound was removed in sing-box 1.13.0; WireGuard is supported via EndpointRegistry instead.
		return true
	case C.TypeNaive:
		return !embeddedBuildHasNaiveOutbound
	case C.TypeHysteria, C.TypeHysteria2, C.TypeTUIC:
		return !embeddedBuildHasQUIC
	default:
		return false
	}
}

// IsEmbeddedProtocolSupported reports whether proto (including common aliases
// such as "ssr", "ss", "hy2", "wg", "socks5", "https") is supported by the
// embedded sing-box engine.
func IsEmbeddedProtocolSupported(proto string) bool {
	canonical := NormalizeProtocolForCore(proto)
	if canonical == "" {
		return false
	}
	return EmbeddedSupportedProtocols()[canonical]
}

// EmbeddedProtocolUnsupportedReason returns an empty string when proto is
// supported in embedded mode, or a human-readable explanation otherwise.
func EmbeddedProtocolUnsupportedReason(proto string) string {
	raw := strings.ToLower(strings.TrimSpace(proto))
	canonical := NormalizeProtocolForCore(raw)
	if canonical == "" {
		return "missing node protocol type"
	}
	if EmbeddedSupportedProtocols()[canonical] {
		return ""
	}
	switch canonical {
	case C.TypeNaive:
		return "protocol naive is not included in this embedded build (requires -tags with_naive_outbound or an external sing-box binary)"
	case C.TypeHysteria, C.TypeHysteria2, C.TypeTUIC:
		return fmt.Sprintf("protocol %s is not included in this embedded build (requires -tags with_quic or an external sing-box binary)", canonical)
	case C.TypeWireGuard:
		return "protocol wireguard is not included in this embedded build (requires -tags with_wireguard or an external sing-box binary)"
	case "mieru":
		return "protocol mieru is not supported by the embedded sing-box core; requires an external patched sing-box binary"
	case C.TypeShadowTLS:
		return "Standalone ShadowTLS is a transport tunnel; sub2proxy requires a chained node model to use it as a proxy"
	case C.TypeTor:
		return "Tor is a managed process outbound, not a remote subscription node"
	case C.TypeDirect, C.TypeBlock, C.TypeBridge, C.TypeDNS, C.TypeSelector, C.TypeURLTest, "fallback", "loadbalance":
		return fmt.Sprintf("sing-box %s is an internal outbound, not a subscription node", canonical)
	case C.TypeOpenConnect, "openvpn", "openvpn-client", "openvpn-server", C.TypeTailscale:
		return fmt.Sprintf("sing-box %s is an endpoint and requires a dedicated endpoint model", canonical)
	default:
		return fmt.Sprintf("unsupported protocol in embedded mode: %s", raw)
	}
}
