package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"sub2proxy/internal/core"
	"sub2proxy/internal/group"
	"sub2proxy/internal/model"
)

const reconcileDebounceDelay = 250 * time.Millisecond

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
	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()

	if d.isStopping() {
		return nil
	}

	// Step 1: Reconcile dynamic proxy pools (suppress redundant re-scheduling).
	d.inDynamicReconcile.Store(true)
	dynErr := d.poolSvc.ReconcileDynamicPools()
	d.inDynamicReconcile.Store(false)
	if dynErr != nil {
		d.logf("app", "warn", "reconcile", "dynamic pool reconciliation warning: %v", dynErr)
	}

	// Step 2: Gather state and build core.ConfigInput.
	settings, err := d.store.GetSettings()
	if err != nil {
		return fmt.Errorf("daemon: load settings for reconcile: %w", err)
	}
	nodes, err := d.store.ListNodes(model.NodeFilter{})
	if err != nil {
		return fmt.Errorf("daemon: list nodes for reconcile: %w", err)
	}
	groups, err := d.store.ListNodeGroups()
	if err != nil {
		return fmt.Errorf("daemon: list groups for reconcile: %w", err)
	}
	bindings, err := d.store.ListPortBindings(0)
	if err != nil {
		return fmt.Errorf("daemon: list bindings for reconcile: %w", err)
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

	clashAddr, err := allocateClashAPIAddr(bindings, d.coreMgr.ClashAPIAddr())
	if err != nil {
		return fmt.Errorf("daemon: allocate clash api address: %w", err)
	}
	clashSecret := core.GenerateSecret(16)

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

	// Step 3: Generate candidate config, write to disk, validate & Start/Reload core.
	cfgJSON, meta, err := core.GenerateConfig(cfgInput)
	if err != nil {
		d.logf("app", "error", "reconcile", "generate sing-box config failed: %v", err)
		d.broadcastCoreState()
		return err
	}
	for _, warn := range meta.Warnings {
		d.logf("app", "warn", "core", "%s", warn)
	}

	if err := writeFileAtomic(d.paths.CandidateConfigPath(), cfgJSON, 0o600); err != nil {
		d.logf("app", "warn", "reconcile", "write candidate config failed: %v", err)
	}

	reloadCtx, cancel := context.WithTimeout(d.baseCtx(), 15*time.Second)
	defer cancel()

	if err := d.coreMgr.Reload(reloadCtx, cfgJSON); err != nil {
		redacted := core.RedactConfigError(err.Error(), cfgJSON)
		d.logf("app", "error", "reconcile", "core reload failed (preserving previous instance): %s", redacted)
		d.broadcastCoreState()
		return fmt.Errorf("%s", redacted)
	}

	if err := writeFileAtomic(d.paths.CoreConfigPath(), cfgJSON, 0o600); err != nil {
		d.logf("app", "warn", "reconcile", "write active config failed: %v", err)
	}

	// Notify traffic monitor so it re-subscribes to the freshly started/reloaded Clash API.
	d.wakeTrafficMonitor()

	// Step 4: Execute all auto_sync export targets.
	d.RunAutoExports()

	// Step 5: Broadcast core.state and pool.updated events.
	d.broadcastCoreState()
	d.broadcastPoolUpdated(len(bindings))
	return nil
}

// RunAutoExports runs all export targets marked with auto_sync == true.
func (d *Daemon) RunAutoExports() {
	if d.isStopping() {
		return
	}
	targets, err := d.store.ListExportTargets()
	if err != nil {
		d.logf("app", "error", "export", "list export targets failed: %v", err)
		return
	}
	for _, t := range targets {
		if !t.AutoSync || strings.TrimSpace(t.FilePath) == "" {
			continue
		}
		if _, err := d.runSingleExportTarget(t); err != nil {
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
