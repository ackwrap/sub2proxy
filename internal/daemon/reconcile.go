package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sub2proxy/internal/core"
	"sub2proxy/internal/group"
	"sub2proxy/internal/model"
)

const (
	reconcileDebounceDelay = 250 * time.Millisecond
	maxIsolatedBadNodes    = 16
)

var badNodeTagPattern = regexp.MustCompile(`\[(node-[A-Za-z0-9_-]+)\]`)

type coreCandidate struct {
	config   []byte
	bindings []model.PortBinding
	meta     core.ConfigMeta
}

// ScheduleReconcile debounces reconciliation requests (250ms window) so bursts of
// mutations coalesce into a single core reload and auto-export pass.
func (d *Daemon) ScheduleReconcile() {
	d.debounceMu.Lock()
	defer d.debounceMu.Unlock()

	if d.reconcileStopped {
		return
	}
	if d.debounceTimer != nil {
		d.debounceTimer.Reset(reconcileDebounceDelay)
		return
	}
	d.debounceTimer = time.AfterFunc(reconcileDebounceDelay, func() {
		if err := d.ReconcileNow(); err != nil {
			d.logf("app", "error", "reconcile", "scheduled reconcile failed: %v", err)
		}
	})
}

func (d *Daemon) stopReconciler() {
	d.debounceMu.Lock()
	d.reconcileStopped = true
	if d.debounceTimer != nil {
		d.debounceTimer.Stop()
		d.debounceTimer = nil
	}
	d.debounceMu.Unlock()
}

// ReconcileNow synchronously reconciles dynamic pools, generates and validates a candidate
// sing-box config, starts/reloads the core, executes auto-sync export targets, and broadcasts
// live state events.
func (d *Daemon) ReconcileNow() error {
	d.debounceMu.Lock()
	if d.debounceTimer != nil {
		d.debounceTimer.Stop()
		d.debounceTimer = nil
	}
	d.debounceMu.Unlock()

	_, err := d.reconcile(d.baseCtx())
	return err
}

func (d *Daemon) reconcile(ctx context.Context) ([]model.PortBinding, error) {
	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.isStopping() {
		return nil, nil
	}

	// Step 1: Reconcile dynamic proxy pools (suppress redundant re-scheduling).
	d.inDynamicReconcile.Store(true)
	dynErr := d.poolSvc.ReconcileDynamicPoolsContext(ctx)
	d.inDynamicReconcile.Store(false)
	if dynErr != nil {
		d.logf("app", "warn", "reconcile", "dynamic pool reconciliation warning: %v", dynErr)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Step 2: Gather state and build core.ConfigInput, isolating any single node that
	// fails runtime core validation (e.g. malformed UUID/Reality key) so healthy nodes stay up.
	settings, err := d.store.GetSettings()
	if err != nil {
		return nil, fmt.Errorf("daemon: load settings for reconcile: %w", err)
	}
	var candidate coreCandidate
	excludedUIDs := make(map[string]struct{})
	for attempt := 0; attempt <= maxIsolatedBadNodes; attempt++ {
		candidate, err = d.buildCoreCandidateWithExclusions(settings, excludedUIDs)
		if err != nil {
			break
		}
		err = d.applyCoreCandidate(ctx, candidate, nil, nil)
		if err == nil {
			break
		}
		badUID := extractOffendingNodeUID(err.Error())
		if badUID == "" {
			break
		}
		if _, already := excludedUIDs[badUID]; already {
			break
		}
		excludedUIDs[badUID] = struct{}{}
		d.logf("app", "warn", "reconcile", "isolating invalid node %s after core validation error: %s", badUID, core.RedactMessage(err.Error()))
	}
	if err != nil {
		d.logf("app", "error", "reconcile", "apply core configuration failed: %s", core.RedactMessage(err.Error()))
		d.broadcastCoreState()
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.runAutoExports(ctx)
	d.broadcastCoreState()
	d.broadcastPoolUpdated(len(candidate.bindings))
	return candidate.bindings, nil
}

func (d *Daemon) buildCoreCandidate(settings model.Settings) (coreCandidate, error) {
	return d.buildCoreCandidateWithExclusions(settings, nil)
}

func (d *Daemon) buildCoreCandidateWithExclusions(settings model.Settings, excludedUIDs map[string]struct{}) (coreCandidate, error) {
	nodes, err := d.store.ListNodes(model.NodeFilter{})
	if err != nil {
		return coreCandidate{}, fmt.Errorf("daemon: list nodes for reconcile: %w", err)
	}
	if len(excludedUIDs) > 0 {
		filtered := make([]model.Node, 0, len(nodes))
		for _, n := range nodes {
			if _, skip := excludedUIDs[n.UID]; skip {
				continue
			}
			filtered = append(filtered, n)
		}
		nodes = filtered
	}
	groups, err := d.store.ListNodeGroups()
	if err != nil {
		return coreCandidate{}, fmt.Errorf("daemon: list groups for reconcile: %w", err)
	}
	bindings, err := d.store.ListPortBindings(0)
	if err != nil {
		return coreCandidate{}, fmt.Errorf("daemon: list bindings for reconcile: %w", err)
	}

	groupSpecs := make([]core.GroupBuildSpec, 0, len(groups))
	for _, g := range groups {
		if !g.Enabled {
			continue
		}
		matched := group.MatchNodes(g, nodes)
		uids := make([]string, 0, len(matched))
		for _, n := range matched {
			uids = append(uids, n.UID)
		}
		groupSpecs = append(groupSpecs, core.GroupBuildSpec{
			Group:      g,
			MemberUIDs: uids,
		})
	}

	clashAddr, clashSecret := "", ""
	if d.coreMgr.IsRunning() {
		clashAddr = d.coreMgr.ClashAPIAddr()
		clashSecret = d.coreMgr.ClashAPISecret()
	}
	if clashAddr == "" || hasBindingOnAddress(bindings, clashAddr) {
		clashAddr, err = allocateClashAPIAddr(bindings, clashAddr)
		if err != nil {
			return coreCandidate{}, fmt.Errorf("daemon: allocate clash api address: %w", err)
		}
		clashSecret = core.GenerateSecret(16)
	}

	embeddedMode := !strings.EqualFold(strings.TrimSpace(settings.EngineMode), "external")
	cfgInput := core.ConfigInput{
		Nodes:          sanitizeNodesForCore(nodes),
		Groups:         groupSpecs,
		Bindings:       bindings,
		Settings:       settings,
		ClashAPIAddr:   clashAddr,
		ClashAPISecret: clashSecret,
		EmbeddedMode:   embeddedMode,
	}

	cfgJSON, meta, err := core.GenerateConfig(cfgInput)
	if err != nil {
		return coreCandidate{}, err
	}
	return coreCandidate{config: cfgJSON, bindings: bindings, meta: meta}, nil
}

func (d *Daemon) applyCoreCandidate(ctx context.Context, candidate coreCandidate, replacement core.Engine, commit func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	changed := replacement != nil || !d.coreMgr.IsRunning() ||
		!bytes.Equal(candidate.config, d.coreMgr.ActiveConfig())
	if changed {
		d.emitChangedCoreWarnings(candidate.meta.Warnings)
		if err := writeFileAtomic(d.paths.CandidateConfigPath(), candidate.config, 0o600); err != nil {
			d.logf("app", "warn", "reconcile", "write candidate config failed: %v", err)
		}
	}

	reloadCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	d.bindingMu.Lock()
	if err := d.coreMgr.ApplyConfig(reloadCtx, candidate.config, replacement, commit); err != nil {
		d.bindingMu.Unlock()
		message := core.RedactConfigError(err.Error(), candidate.config)
		if ctxErr := reloadCtx.Err(); ctxErr != nil {
			return fmt.Errorf("%w: %s", ctxErr, message)
		}
		return fmt.Errorf("%s", message)
	}

	active := make(map[int64]model.PortBinding, len(candidate.meta.InboundTags))
	for _, binding := range candidate.bindings {
		if _, exists := candidate.meta.InboundTags[binding.ID]; exists {
			active[binding.ID] = binding
		}
	}
	d.activeBindings = active
	d.bindingMu.Unlock()

	if changed {
		if err := writeFileAtomic(d.paths.CoreConfigPath(), candidate.config, 0o600); err != nil {
			d.logf("app", "warn", "reconcile", "write active config failed: %v", err)
		}
		d.wakeTrafficMonitor()
	}
	return nil
}

func (d *Daemon) emitChangedCoreWarnings(warnings []string) {
	next := make(map[string]struct{}, len(warnings))
	var toEmit []string

	d.warnMu.Lock()
	prev := d.prevCoreWarnings
	for _, warn := range warnings {
		if _, dup := next[warn]; dup {
			continue
		}
		next[warn] = struct{}{}
		if _, alreadyLogged := prev[warn]; !alreadyLogged {
			toEmit = append(toEmit, warn)
		}
	}
	d.prevCoreWarnings = next
	d.warnMu.Unlock()

	for _, warn := range toEmit {
		d.logf("app", "warn", "core", "%s", warn)
	}
}

func extractOffendingNodeUID(errMsg string) string {
	match := badNodeTagPattern.FindStringSubmatch(errMsg)
	if len(match) < 2 {
		return ""
	}
	tag := match[1]
	return strings.TrimPrefix(tag, "node-")
}

func hasBindingOnAddress(bindings []model.PortBinding, addr string) bool {
	_, rawPort, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(rawPort)
	for _, binding := range bindings {
		if binding.Enabled && binding.Port == port {
			return true
		}
	}
	return false
}

// RunAutoExports runs all export targets marked with auto_sync == true.
func (d *Daemon) RunAutoExports() {
	d.runAutoExports(d.baseCtx())
}

func (d *Daemon) runAutoExports(ctx context.Context) {
	if d.isStopping() || ctx.Err() != nil {
		return
	}
	targets, err := d.store.ListExportTargets()
	if err != nil {
		d.logf("app", "error", "export", "list export targets failed: %v", err)
		return
	}
	for _, t := range targets {
		if ctx.Err() != nil {
			return
		}
		if !t.AutoSync || strings.TrimSpace(t.FilePath) == "" {
			continue
		}
		if _, err := d.runSingleExportTarget(ctx, t); err != nil {
			d.logf("app", "error", "export", "auto-export target %q (id=%d) failed: %v", t.Name, t.ID, err)
		}
	}
}

func (d *Daemon) broadcastCoreState() {
	if d.hub == nil {
		return
	}
	d.hub.Broadcast("core.state", map[string]any{
		"running": d.coreMgr.IsRunning(),
		"mode":    d.coreMgr.Mode(),
		"version": d.coreMgr.Version(),
		"error":   d.coreMgr.LastError(),
	})
}

func (d *Daemon) broadcastPoolUpdated(bindingCount int) {
	if d.hub == nil {
		return
	}
	d.hub.Broadcast("pool.updated", map[string]any{
		"binding_count": bindingCount,
	})
}

func (d *Daemon) wakeTrafficMonitor() {
	select {
	case d.trafficWake <- struct{}{}:
	default:
	}
}

func (d *Daemon) startTrafficMonitor() {
	ctx := d.baseCtx()
	d.bgWG.Add(1)
	go func() {
		defer d.bgWG.Done()
		d.trafficMonitorLoop(ctx)
	}()
}

func (d *Daemon) trafficMonitorLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}

		cc := d.coreMgr.ClashClient()
		if cc == nil {
			d.uploadRate.Store(0)
			d.downloadRate.Store(0)
			d.activeConns.Store(0)
			select {
			case <-ctx.Done():
				return
			case <-d.trafficWake:
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}

		streamCtx, streamCancel := context.WithCancel(ctx)
		stopWatch := make(chan struct{})
		go func() {
			select {
			case <-d.trafficWake:
				streamCancel()
			case <-stopWatch:
			case <-ctx.Done():
				streamCancel()
			}
		}()

		_ = cc.StreamTraffic(streamCtx, func(up, down int64) {
			d.uploadRate.Store(up)
			d.downloadRate.Store(down)

			activeCount := int(d.activeConns.Load())
			qCtx, qCancel := context.WithTimeout(streamCtx, 500*time.Millisecond)
			if conns, err := cc.GetConnections(qCtx); err == nil {
				activeCount = len(conns)
				d.activeConns.Store(int64(activeCount))
			}
			qCancel()

			if d.hub != nil {
				d.hub.Broadcast("traffic.tick", map[string]any{
					"upload_rate":        up,
					"download_rate":      down,
					"active_connections": activeCount,
				})
			}
		})

		close(stopWatch)
		streamCancel()

		if !d.coreMgr.IsRunning() {
			d.uploadRate.Store(0)
			d.downloadRate.Store(0)
			d.activeConns.Store(0)
		}

		select {
		case <-ctx.Done():
			return
		case <-d.trafficWake:
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// sanitizeNodesForCore strips Clash-style metadata fields (such as "udp", "uot", or
// vless "encryption": "none") from copies of node RawJSON before passing them to
// core.GenerateConfig so strict sing-box v1.14+ JSON decoding succeeds cleanly.
func sanitizeNodesForCore(nodes []model.Node) []model.Node {
	if len(nodes) == 0 {
		return nodes
	}
	out := make([]model.Node, len(nodes))
	for i, n := range nodes {
		out[i] = n
		if strings.TrimSpace(n.RawJSON) == "" {
			continue
		}
		var rawMap map[string]any
		if err := json.Unmarshal([]byte(n.RawJSON), &rawMap); err != nil {
			continue
		}

		changed := false
		if udpVal, ok := rawMap["udp"]; ok {
			if b, isBool := udpVal.(bool); isBool && !b {
				if _, hasNet := rawMap["network"]; !hasNet {
					rawMap["network"] = "tcp"
				}
			}
			delete(rawMap, "udp")
			changed = true
		}

		typ := strings.ToLower(strings.TrimSpace(n.Type))
		if tStr, ok := rawMap["type"].(string); ok && strings.TrimSpace(tStr) != "" {
			typ = strings.ToLower(strings.TrimSpace(tStr))
		}

		if typ == "vless" {
			if enc, ok := rawMap["encryption"].(string); ok {
				if e := strings.ToLower(strings.TrimSpace(enc)); e == "" || e == "none" {
					delete(rawMap, "encryption")
					changed = true
				}
			}
		}

		if typ == "socks" {
			if uot, ok := rawMap["uot"]; ok {
				if _, exists := rawMap["udp_over_tcp"]; !exists {
					rawMap["udp_over_tcp"] = uot
				}
				delete(rawMap, "uot")
				changed = true
			}
		}

		for _, clashKey := range []string{
			"tfo", "mptcp", "ip-version", "interface-name",
			"routing-mark", "dialer-proxy", "smux",
		} {
			if _, ok := rawMap[clashKey]; ok {
				delete(rawMap, clashKey)
				changed = true
			}
		}

		if changed {
			if encoded, err := json.Marshal(rawMap); err == nil {
				out[i].RawJSON = string(encoded)
			}
		}
	}
	return out
}

func allocateClashAPIAddr(bindings []model.PortBinding, avoidAddr string) (string, error) {
	avoidPorts := make(map[int]struct{}, len(bindings)+1)
	for _, b := range bindings {
		if b.Port > 0 {
			avoidPorts[b.Port] = struct{}{}
		}
	}
	if _, portStr, err := net.SplitHostPort(strings.TrimSpace(avoidAddr)); err == nil {
		if p, err := strconv.Atoi(portStr); err == nil && p > 0 {
			avoidPorts[p] = struct{}{}
		}
	}

	// Keep rejected listeners open during retries so the OS does not hand back the same port.
	var held []net.Listener
	defer func() {
		for _, ln := range held {
			_ = ln.Close()
		}
	}()

	for attempt := 0; attempt < 32; attempt++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		addr := ln.Addr().String()
		tcpAddr, ok := ln.Addr().(*net.TCPAddr)
		if ok {
			if _, conflict := avoidPorts[tcpAddr.Port]; conflict {
				held = append(held, ln)
				continue
			}
		}
		_ = ln.Close()
		return addr, nil
	}

	return core.AllocateLoopbackAddr()
}
