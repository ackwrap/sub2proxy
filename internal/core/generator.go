package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/sagernet/sing-box/option"

	"sub2proxy/internal/core/ssr"
	"sub2proxy/internal/model"
)

const (
	defaultProbeTestURL = "https://www.gstatic.com/generate_204"
	defaultTestInterval = 180 // seconds
	defaultToleranceMS  = 150
	fallbackToleranceMS = 5000
	maxChainHops        = 64
)

// GroupBuildSpec pairs a NodeGroup definition with its resolved ordered member UIDs.
type GroupBuildSpec struct {
	Group      model.NodeGroup
	MemberUIDs []string
}

// ConfigInput contains all domain inputs required to render a sing-box configuration.
type ConfigInput struct {
	Nodes          []model.Node
	Groups         []GroupBuildSpec
	Bindings       []model.PortBinding
	Settings       model.Settings
	ClashAPIAddr   string
	ClashAPISecret string
	EmbeddedMode   bool
}

// ConfigMeta describes the active tags, skipped nodes, and non-fatal warnings produced by GenerateConfig.
type ConfigMeta struct {
	ActiveNodeTags map[string]string
	GroupTags      map[int64]string
	InboundTags    map[int64]string
	SkippedNodes   map[string]string
	Warnings       []string
}

// OutboundTag returns the deterministic sing-box outbound/endpoint tag for a node UID.
func OutboundTag(uid string) string {
	return "node-" + uid
}

// GroupTag returns the deterministic sing-box outbound tag for a node group ID.
func GroupTag(groupID int64) string {
	return "group-" + strconv.FormatInt(groupID, 10)
}

// InboundTag returns the deterministic sing-box inbound tag for a port binding ID.
func InboundTag(bindingID int64) string {
	return "in-" + strconv.FormatInt(bindingID, 10)
}

type preparedNode struct {
	uid        string
	tag        string
	rawMap     map[string]any
	chain      *model.NodeChain
	isEndpoint bool
}

// GenerateConfig renders a valid sing-box v1.14.7 JSON configuration from ConfigInput.
func GenerateConfig(input ConfigInput) ([]byte, ConfigMeta, error) {
	meta := ConfigMeta{
		ActiveNodeTags: make(map[string]string),
		GroupTags:      make(map[int64]string),
		InboundTags:    make(map[int64]string),
		SkippedNodes:   make(map[string]string),
	}

	// Pass 1: parse, filter, and clean enabled nodes.
	prepared := make([]*preparedNode, 0, len(input.Nodes))
	preparedByUID := make(map[string]*preparedNode, len(input.Nodes))
	var embeddedDecodeCtx context.Context
	if input.EmbeddedMode {
		embeddedDecodeCtx = newEmbeddedDecodeContext(context.Background())
	}

	for _, node := range input.Nodes {
		if !node.Enabled {
			continue
		}
		if node.UID == "" {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("skipping node %q with empty UID", node.DisplayName()))
			continue
		}
		if _, dup := preparedByUID[node.UID]; dup {
			continue
		}

		proto := strings.ToLower(strings.TrimSpace(node.Type))
		if reason := strings.TrimSpace(node.UnsupportedReason); reason != "" {
			meta.SkippedNodes[node.UID] = reason
			continue
		}
		if input.EmbeddedMode {
			if proto != "" && !IsEmbeddedProtocolSupported(proto) {
				meta.SkippedNodes[node.UID] = EmbeddedProtocolUnsupportedReason(proto)
				continue
			}
		} else if proto != "" && !isSafeExternalProtocol(proto) {
			reason := fmt.Sprintf("protocol %q is blocked for untrusted subscriptions", proto)
			meta.SkippedNodes[node.UID] = reason
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
			continue
		}

		if strings.TrimSpace(node.RawJSON) == "" {
			reason := "empty node raw_json"
			meta.SkippedNodes[node.UID] = reason
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
			continue
		}

		var rawMap map[string]any
		if err := json.Unmarshal([]byte(node.RawJSON), &rawMap); err != nil || rawMap == nil {
			reason := "invalid node raw_json"
			meta.SkippedNodes[node.UID] = reason
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
			continue
		}

		if jsonType, ok := rawMap["type"].(string); ok && strings.TrimSpace(jsonType) != "" {
			proto = strings.ToLower(strings.TrimSpace(jsonType))
		}
		if proto == "" {
			reason := "missing node protocol type"
			meta.SkippedNodes[node.UID] = reason
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
			continue
		}

		canonicalProto := NormalizeProtocolForCore(proto)
		if input.EmbeddedMode {
			if !IsEmbeddedProtocolSupported(canonicalProto) {
				meta.SkippedNodes[node.UID] = EmbeddedProtocolUnsupportedReason(proto)
				continue
			}
		} else if !isSafeExternalProtocol(canonicalProto) {
			reason := fmt.Sprintf("protocol %q is blocked for untrusted subscriptions", proto)
			meta.SkippedNodes[node.UID] = reason
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
			continue
		}
		rawMap["type"] = canonicalProto

		if badField := findForbiddenLocalPathField(rawMap, ""); badField != "" {
			reason := fmt.Sprintf("local filesystem or executable path field %q is not allowed in subscription nodes", badField)
			meta.SkippedNodes[node.UID] = reason
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
			continue
		}

		if canonicalProto == "ssh" && !hasNonEmptyStringList(rawMap["host_key"]) {
			reason := "ssh outbound requires host_key to verify server identity"
			meta.SkippedNodes[node.UID] = reason
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
			continue
		}

		if udpVal, ok := rawMap["udp"]; ok {
			if b, isBool := udpVal.(bool); isBool && !b {
				if _, hasNet := rawMap["network"]; !hasNet {
					rawMap["network"] = "tcp"
				}
			}
			delete(rawMap, "udp")
		}

		switch canonicalProto {
		case "shadowsocksr":
			normalizeShadowsocksRForCore(rawMap)
			if input.EmbeddedMode {
				if err := validateEmbeddedSSR(rawMap); err != nil {
					meta.SkippedNodes[node.UID] = err.Error()
					meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): unsupported ShadowsocksR options: %s", node.UID, node.DisplayName(), RedactMessage(err.Error())))
					continue
				}
			}
		case "snell":
			normalizeSnellForCore(rawMap)
		}

		isEndpoint := false
		if canonicalProto == "wireguard" {
			if _, hasPeers := rawMap["peers"]; hasPeers {
				isEndpoint = true
			} else if input.EmbeddedMode {
				reason := "legacy wireguard outbound without peers is unsupported in sing-box 1.14+"
				meta.SkippedNodes[node.UID] = reason
				meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): %s", node.UID, node.DisplayName(), reason))
				continue
			}
		}

		chain, chainErr := model.DecodeNodeChain(rawMap)
		if chainErr != nil {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): ignoring invalid chain metadata", node.UID, node.DisplayName()))
		}

		delete(rawMap, "name")
		delete(rawMap, model.NodeChainMetadataKey)
		tag := OutboundTag(node.UID)
		rawMap["tag"] = tag

		if input.EmbeddedMode {
			if warn := normalizeEmbeddedTLSForCore(rawMap, node.UID, node.DisplayName()); warn != "" {
				meta.Warnings = append(meta.Warnings, warn)
			}
			if err := validateEmbeddedNodeOption(embeddedDecodeCtx, rawMap, isEndpoint); err != nil {
				reason := RedactMessage(err.Error())
				meta.SkippedNodes[node.UID] = reason
				meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s (%s): skipped incompatible embedded sing-box options: %s", node.UID, node.DisplayName(), reason))
				continue
			}
		}

		entry := &preparedNode{
			uid:        node.UID,
			tag:        tag,
			rawMap:     rawMap,
			chain:      chain,
			isEndpoint: isEndpoint,
		}
		prepared = append(prepared, entry)
		preparedByUID[node.UID] = entry
		meta.ActiveNodeTags[node.UID] = tag
	}

	// Pass 2: resolve NodeChain detour references with cycle protection.
	detourTargetUID := make(map[string]string)
	for _, entry := range prepared {
		if entry.chain == nil {
			continue
		}
		detour := strings.TrimSpace(entry.chain.Detour)
		if detour == "" || detour == model.NodeChainDirect {
			delete(entry.rawMap, "detour")
			continue
		}

		var targetUID string
		if strings.HasPrefix(detour, model.NodeChainNodePrefix) {
			targetUID = strings.TrimPrefix(detour, model.NodeChainNodePrefix)
		} else if _, ok := preparedByUID[detour]; ok {
			targetUID = detour
		}

		if targetUID == "" || targetUID == entry.uid {
			delete(entry.rawMap, "detour")
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s: unresolved or self-referencing detour %q", entry.uid, detour))
			continue
		}
		if _, ok := preparedByUID[targetUID]; !ok {
			delete(entry.rawMap, "detour")
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s: detour target %q is unavailable", entry.uid, targetUID))
			continue
		}
		detourTargetUID[entry.uid] = targetUID
	}

	for _, entry := range prepared {
		targetUID, ok := detourTargetUID[entry.uid]
		if !ok {
			continue
		}
		if hasDetourCycle(entry.uid, detourTargetUID) {
			delete(entry.rawMap, "detour")
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("node %s: circular detour chain detected; ignoring detour", entry.uid))
			continue
		}
		entry.rawMap["detour"] = meta.ActiveNodeTags[targetUID]
	}

	// Assemble outbounds and endpoints.
	outbounds := make([]map[string]any, 0, len(prepared)+len(input.Groups)+1)
	outbounds = append(outbounds, map[string]any{
		"type": "direct",
		"tag":  "direct",
	})
	var endpoints []map[string]any

	for _, entry := range prepared {
		if entry.isEndpoint {
			endpoints = append(endpoints, entry.rawMap)
		} else {
			outbounds = append(outbounds, entry.rawMap)
		}
	}

	// Assemble enabled groups that have at least one active member.
	for _, spec := range input.Groups {
		g := spec.Group
		if !g.Enabled {
			continue
		}
		memberTags := make([]string, 0, len(spec.MemberUIDs))
		seenMembers := make(map[string]struct{}, len(spec.MemberUIDs))
		for _, uid := range spec.MemberUIDs {
			tag, ok := meta.ActiveNodeTags[uid]
			if !ok {
				continue
			}
			if _, dup := seenMembers[tag]; dup {
				continue
			}
			seenMembers[tag] = struct{}{}
			memberTags = append(memberTags, tag)
		}
		if len(memberTags) == 0 {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("group %q (id=%d) has no active members; skipped", g.Name, g.ID))
			continue
		}

		gTag := GroupTag(g.ID)
		meta.GroupTags[g.ID] = gTag

		testURL := strings.TrimSpace(g.TestURL)
		if testURL == "" {
			testURL = strings.TrimSpace(input.Settings.ProbeTestURL)
		}
		if testURL == "" {
			testURL = defaultProbeTestURL
		}

		intervalSec := g.TestIntervalSec
		if intervalSec <= 0 {
			intervalSec = defaultTestInterval
		}
		intervalStr := strconv.Itoa(intervalSec) + "s"

		switch strings.ToLower(strings.TrimSpace(g.Type)) {
		case "selector":
			groupObj := map[string]any{
				"type":      "selector",
				"tag":       gTag,
				"outbounds": memberTags,
			}
			if g.SelectedNodeUID != "" {
				if selTag, ok := meta.ActiveNodeTags[g.SelectedNodeUID]; ok && slices.Contains(memberTags, selTag) {
					groupObj["default"] = selTag
				}
			}
			outbounds = append(outbounds, groupObj)

		case "fallback":
			// Stock sing-box v1.14.7 provides selector and urltest; fallback is represented
			// using urltest with a high tolerance (5000ms) so the first healthy member is preferred.
			outbounds = append(outbounds, map[string]any{
				"type":      "urltest",
				"tag":       gTag,
				"outbounds": memberTags,
				"url":       testURL,
				"interval":  intervalStr,
				"tolerance": fallbackToleranceMS,
			})

		default: // urltest
			tol := g.ToleranceMS
			if tol <= 0 {
				tol = defaultToleranceMS
			}
			if tol > 65535 {
				tol = 65535
			}
			outbounds = append(outbounds, map[string]any{
				"type":      "urltest",
				"tag":       gTag,
				"outbounds": memberTags,
				"url":       testURL,
				"interval":  intervalStr,
				"tolerance": tol,
			})
		}
	}

	// Assemble inbounds and corresponding routing rules.
	inbounds := make([]map[string]any, 0, len(input.Bindings))
	bindingRules := make([]map[string]any, 0, len(input.Bindings))
	loopbackInTags := make([]string, 0, len(input.Bindings))
	nonLoopbackInTags := make([]string, 0, len(input.Bindings))
	seenListenPort := make(map[string]struct{}, len(input.Bindings))

	for _, b := range input.Bindings {
		if !b.Enabled {
			continue
		}
		if b.Port < 1 || b.Port > 65535 {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d has invalid port %d; skipped", b.ID, b.Port))
			continue
		}

		proto := strings.ToLower(strings.TrimSpace(b.Protocol))
		if proto != "mixed" && proto != "socks" && proto != "http" {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d has unsupported protocol %q; skipped", b.ID, b.Protocol))
			continue
		}

		var targetTag string
		switch strings.ToLower(strings.TrimSpace(b.TargetType)) {
		case "node":
			tag, ok := meta.ActiveNodeTags[b.TargetRef]
			if !ok {
				meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d port=%d target node %q is unavailable; skipped", b.ID, b.Port, b.TargetRef))
				continue
			}
			targetTag = tag
		case "group":
			groupID, err := strconv.ParseInt(strings.TrimSpace(b.TargetRef), 10, 64)
			if err != nil {
				meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d port=%d has invalid group ref %q; skipped", b.ID, b.Port, b.TargetRef))
				continue
			}
			tag, ok := meta.GroupTags[groupID]
			if !ok {
				meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d port=%d target group %d is unavailable; skipped", b.ID, b.Port, groupID))
				continue
			}
			targetTag = tag
		default:
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d port=%d has unknown target_type %q; skipped", b.ID, b.Port, b.TargetType))
			continue
		}

		listen := strings.TrimSpace(b.Listen)
		if listen == "" {
			listen = strings.TrimSpace(input.Settings.DefaultListen)
		}
		if listen == "" {
			listen = "127.0.0.1"
		}

		isLoopback := IsLoopbackListen(listen)
		if !isLoopback && (strings.TrimSpace(b.Username) == "" || strings.TrimSpace(b.Password) == "") {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d port=%d refused: non-loopback listen %q requires both username and password", b.ID, b.Port, listen))
			continue
		}

		listenKey := fmt.Sprintf("%s:%d", listen, b.Port)
		if _, dup := seenListenPort[listenKey]; dup {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("binding id=%d duplicates listener %s; skipped", b.ID, listenKey))
			continue
		}
		seenListenPort[listenKey] = struct{}{}

		inTag := InboundTag(b.ID)
		meta.InboundTags[b.ID] = inTag
		if isLoopback {
			loopbackInTags = append(loopbackInTags, inTag)
		} else {
			nonLoopbackInTags = append(nonLoopbackInTags, inTag)
		}

		inObj := map[string]any{
			"type":        proto,
			"tag":         inTag,
			"listen":      listen,
			"listen_port": b.Port,
		}
		if b.Username != "" || b.Password != "" {
			inObj["users"] = []map[string]string{
				{
					"username": b.Username,
					"password": b.Password,
				},
			}
		}
		inbounds = append(inbounds, inObj)
		bindingRules = append(bindingRules, map[string]any{
			"inbound":  []string{inTag},
			"outbound": targetTag,
		})
	}

	rules := make([]map[string]any, 0, len(bindingRules)+2)
	if input.Settings.BypassLAN && len(loopbackInTags) > 0 {
		rules = append(rules, map[string]any{
			"inbound":       loopbackInTags,
			"ip_is_private": true,
			"outbound":      "direct",
		})
	}
	if len(nonLoopbackInTags) > 0 {
		rules = append(rules, map[string]any{
			"inbound":       nonLoopbackInTags,
			"ip_is_private": true,
			"action":        "reject",
		})
	}
	rules = append(rules, bindingRules...)

	routeObj := map[string]any{
		"final": "direct",
	}
	if len(rules) > 0 {
		routeObj["rules"] = rules
	}

	cfg := map[string]any{
		"log": map[string]any{
			"level":     normalizeLogLevel(input.Settings.LogLevel),
			"timestamp": false,
		},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route":     routeObj,
	}
	if len(endpoints) > 0 {
		cfg["endpoints"] = endpoints
	}
	if addr := strings.TrimSpace(input.ClashAPIAddr); addr != "" {
		clashAPI := map[string]any{
			"external_controller": addr,
		}
		if secret := strings.TrimSpace(input.ClashAPISecret); secret != "" {
			clashAPI["secret"] = secret
		}
		cfg["experimental"] = map[string]any{
			"clash_api": clashAPI,
		}
	}

	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, meta, fmt.Errorf("marshal sing-box config: %w", err)
	}
	return encoded, meta, nil
}

func normalizeLogLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "trace", "debug", "info", "warn", "warning", "error", "fatal", "panic":
		return strings.ToLower(strings.TrimSpace(level))
	default:
		return "info"
	}
}

// IsLoopbackListen reports whether listen refers strictly to a loopback interface.
func IsLoopbackListen(listen string) bool {
	host := strings.Trim(strings.TrimSpace(listen), "[]")
	if host == "" {
		return true
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isSafeExternalProtocol(proto string) bool {
	switch NormalizeProtocolForCore(proto) {
	case "shadowsocks", "shadowsocksr", "vmess", "vless", "trojan",
		"hysteria", "hysteria2", "tuic", "anytls", "naive", "snell",
		"socks", "http", "wireguard", "ssh", "shadowtls", "juicity", "mieru":
		return true
	default:
		return false
	}
}

var forbiddenLocalPathKeys = map[string]struct{}{
	"executable_path":         {},
	"executable-path":         {},
	"data_directory":          {},
	"data-directory":          {},
	"torrc":                   {},
	"private_key_path":        {},
	"private-key-path":        {},
	"certificate_path":        {},
	"certificate-path":        {},
	"client_certificate_path": {},
	"client-certificate-path": {},
	"client_key_path":         {},
	"client-key-path":         {},
	"config_path":             {},
	"config-path":             {},
	"key_path":                {},
	"key-path":                {},
	"cert_path":               {},
	"cert-path":               {},
	"ca_path":                 {},
	"ca-path":                 {},
	"ca_cert_path":            {},
	"ca-cert-path":            {},
	"credential_path":         {},
	"credential-path":         {},
}

func findForbiddenLocalPathField(rawMap map[string]any, prefix string) string {
	for k, v := range rawMap {
		lower := strings.ToLower(strings.TrimSpace(k))
		fullKey := k
		if prefix != "" {
			fullKey = prefix + "." + k
		}
		if _, banned := forbiddenLocalPathKeys[lower]; banned && hasNonEmptyValue(v) {
			return fullKey
		}
		if prefix != "transport" && (strings.HasSuffix(lower, "_path") || strings.HasSuffix(lower, "-path")) && hasNonEmptyValue(v) {
			return fullKey
		}
		switch nested := v.(type) {
		case map[string]any:
			if found := findForbiddenLocalPathField(nested, fullKey); found != "" {
				return found
			}
		case []any:
			for _, elem := range nested {
				if elemMap, ok := elem.(map[string]any); ok {
					if found := findForbiddenLocalPathField(elemMap, fullKey); found != "" {
						return found
					}
				}
			}
		}
	}
	return ""
}

func hasNonEmptyValue(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(val) != ""
	case []string:
		return len(val) > 0
	case []any:
		return len(val) > 0
	case map[string]any:
		return len(val) > 0
	default:
		return true
	}
}

func hasNonEmptyStringList(v any) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) != ""
	case []string:
		for _, s := range val {
			if strings.TrimSpace(s) != "" {
				return true
			}
		}
	case []any:
		for _, item := range val {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				return true
			}
		}
	}
	return false
}

// normalizeEmbeddedTLSForCore strips tls.certificate_sha256 (leaf-certificate DER SHA-256 pin
// used by patched sing-box forks) when running stock embedded sing-box, because stock sing-box
// only supports SPKI certificate_public_key_sha256 which has incompatible hash semantics.
func normalizeEmbeddedTLSForCore(rawMap map[string]any, uid, displayName string) string {
	tlsMap, ok := rawMap["tls"].(map[string]any)
	if !ok || tlsMap == nil {
		return ""
	}
	if _, hasPin := tlsMap["certificate_sha256"]; !hasPin {
		return ""
	}
	delete(tlsMap, "certificate_sha256")
	if insecure, ok := tlsMap["insecure"].(bool); ok && insecure {
		return fmt.Sprintf("node %s (%s): embedded sing-box does not support tls.certificate_sha256; stripped pin because tls.insecure=true is already set", uid, displayName)
	}
	return fmt.Sprintf("node %s (%s): embedded sing-box does not support tls.certificate_sha256; stripped leaf-certificate pin and using standard TLS verification", uid, displayName)
}

func validateEmbeddedSSR(rawMap map[string]any) error {
	raw, err := json.Marshal(rawMap)
	if err != nil {
		return err
	}
	var options option.ShadowsocksROutboundOptions
	if err := json.Unmarshal(raw, &options); err != nil {
		return err
	}
	return ssr.ValidateOptions(options)
}

func normalizeShadowsocksRForCore(rawMap map[string]any) {
	rawMap["type"] = "shadowsocksr"
	moveKeyIfAbsent(rawMap, "port", "server_port")
	moveKeyIfAbsent(rawMap, "cipher", "method")
	moveKeyIfAbsent(rawMap, "protocol-param", "protocol_param")
	moveKeyIfAbsent(rawMap, "obfs-param", "obfs_param")
	normalizeUDPFlagForCore(rawMap)
	delete(rawMap, "group")
}

func normalizeSnellForCore(rawMap map[string]any) {
	rawMap["type"] = "snell"
	moveKeyIfAbsent(rawMap, "port", "server_port")
	moveKeyIfAbsent(rawMap, "user-key", "userkey")
	moveKeyIfAbsent(rawMap, "obfs-mode", "obfs_mode")
	moveKeyIfAbsent(rawMap, "obfs-host", "obfs_host")

	for _, obfsKey := range []string{"obfs-opts", "obfs_opts"} {
		if obfsOpts, ok := rawMap[obfsKey].(map[string]any); ok {
			if mode, ok := obfsOpts["mode"].(string); ok && strings.TrimSpace(mode) != "" {
				if _, exists := rawMap["obfs_mode"]; !exists {
					rawMap["obfs_mode"] = strings.TrimSpace(mode)
				}
			}
			if host, ok := obfsOpts["host"].(string); ok && strings.TrimSpace(host) != "" {
				if _, exists := rawMap["obfs_host"]; !exists {
					rawMap["obfs_host"] = strings.TrimSpace(host)
				}
			}
		}
		delete(rawMap, obfsKey)
	}

	version := anyToInt(rawMap["version"])
	if version == 0 || version == 5 {
		version = 4
	}
	rawMap["version"] = version
	if version == 6 {
		delete(rawMap, "obfs_mode")
		delete(rawMap, "obfs_host")
	} else if version == 4 {
		delete(rawMap, "mode")
	}
	normalizeUDPFlagForCore(rawMap)
}

func normalizeUDPFlagForCore(rawMap map[string]any) {
	if udpVal, ok := rawMap["udp"]; ok {
		if b, isBool := udpVal.(bool); isBool && !b {
			if _, hasNet := rawMap["network"]; !hasNet {
				rawMap["network"] = "tcp"
			}
		}
		delete(rawMap, "udp")
	}
}

func moveKeyIfAbsent(rawMap map[string]any, from, to string) {
	if val, ok := rawMap[from]; ok {
		if _, exists := rawMap[to]; !exists {
			rawMap[to] = val
		}
		delete(rawMap, from)
	}
}

func anyToInt(v any) int {
	switch val := v.(type) {
	case int:
		return val
	case int32:
		return int(val)
	case int64:
		return int(val)
	case uint64:
		return int(val)
	case float64:
		return int(val)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(val))
		return n
	default:
		return 0
	}
}

func hasDetourCycle(startUID string, next map[string]string) bool {
	visited := make(map[string]struct{}, 8)
	curr := startUID
	for hops := 0; hops <= maxChainHops; hops++ {
		if _, seen := visited[curr]; seen {
			return true
		}
		visited[curr] = struct{}{}
		nxt, ok := next[curr]
		if !ok {
			return false
		}
		curr = nxt
	}
	return true
}
