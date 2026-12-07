package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"sub2proxy/internal/core"
	"sub2proxy/internal/model"
	"sub2proxy/internal/store"
)

const (
	defaultProbeConcurrency       = 10
	defaultProbeTimeoutMS         = 5000
	defaultProbeTestURL           = "https://www.gstatic.com/generate_204"
	defaultExitIPURL              = "https://api.ip.sb/geoip"
	defaultDeadPortFailThreshold  = 3
	watchdogMaxConcurrency        = 5
	watchdogMinTimeoutMS          = 6000
	circuitBreakerMinBindings     = 3
	circuitBreakerFailPercent     = 80
	maxExitIPBodyBytes            = 64 * 1024
)

// GroupResolver resolves the nodes belonging to a node group.
type GroupResolver interface {
	ResolveGroupNodes(groupID int64) ([]model.Node, error)
}

// ProgressEvent is emitted as the payload of "probe.progress" events.
type ProgressEvent struct {
	Mode      string `json:"mode"`
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
	Succeeded int    `json:"succeeded"`
	Failed    int    `json:"failed"`
	Current   string `json:"current"`
}

// ExitIPInfo holds parsed GeoIP/ASN fields returned by an exit IP provider.
type ExitIPInfo struct {
	IP      string `json:"ip"`
	Country string `json:"country"`
	ASN     string `json:"asn"`
}

// Service runs concurrent node/binding probes and manages the background health watchdog.
type Service struct {
	store          *store.Store
	coreMgr        *core.Manager
	groups         GroupResolver
	onEvent        func(eventType string, data any)
	onStateChanged func()
	onLog          func(level, module, msg string)

	mu                  sync.Mutex
	watchdogBaseCtx     context.Context
	watchdogCancel      context.CancelFunc
	watchdogDone        chan struct{}
	watchdogIntervalSec int
	watchdogIntervalSet bool
}

// SetLogger attaches a structured log sink (used to write health guardian transitions to daemon logs & sub2proxy-error.log).
func (s *Service) SetLogger(fn func(level, module, msg string)) {
	s.mu.Lock()
	s.onLog = fn
	s.mu.Unlock()
}

func (s *Service) emitLog(level, module, format string, args ...any) {
	s.mu.Lock()
	fn := s.onLog
	s.mu.Unlock()
	if fn != nil {
		fn(level, module, fmt.Sprintf(format, args...))
	}
}

// NewService creates a probe and health watchdog service.
func NewService(
	st *store.Store,
	coreMgr *core.Manager,
	groups GroupResolver,
	onEvent func(eventType string, data any),
	onStateChanged func(),
) *Service {
	return &Service{
		store:          st,
		coreMgr:        coreMgr,
		groups:         groups,
		onEvent:        onEvent,
		onStateChanged: onStateChanged,
	}
}

// Run executes one of the 4 supported probe modes: "delay", "tcping", "verify", or "exit_ip".
func (s *Service) Run(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "exit-ip" {
		mode = "exit_ip"
	}
	if len(req.BindingIDs) > 0 && (req.BindingID > 0 || req.PoolID > 0 || req.GroupID > 0 ||
		req.All || len(req.NodeUIDs) > 0 || (mode != "verify" && mode != "exit_ip")) {
		return nil, errors.New("probe: binding_ids must be the only target for verify or exit_ip")
	}

	settings, err := s.store.GetSettings()
	if err != nil {
		return nil, fmt.Errorf("probe: load settings: %w", err)
	}

	concurrency := settings.ProbeConcurrency
	if concurrency <= 0 {
		concurrency = defaultProbeConcurrency
	}
	timeoutMS := settings.ProbeTimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = defaultProbeTimeoutMS
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond

	testURL := strings.TrimSpace(settings.ProbeTestURL)
	if testURL == "" {
		testURL = defaultProbeTestURL
	}
	probeURLs := buildProbeURLs(testURL, settings.ProbeFallbackURLs)
	exitIPURL := strings.TrimSpace(settings.ExitIPURL)
	if exitIPURL == "" {
		exitIPURL = defaultExitIPURL
	}

	var summary *model.ProbeSummary
	switch mode {
	case "delay":
		summary, err = s.runDelayProbe(ctx, req, probeURLs, timeoutMS, concurrency)
	case "tcping":
		summary, err = s.runTCPingProbe(ctx, req, timeout, concurrency)
	case "verify":
		summary, err = s.runVerifyProbe(ctx, req, probeURLs, timeout, concurrency, settings)
	case "exit_ip":
		summary, err = s.runExitIPProbe(ctx, req, exitIPURL, timeout, concurrency)
	default:
		return nil, fmt.Errorf("probe: unsupported mode %q", req.Mode)
	}
	if err != nil {
		return nil, err
	}

	if summary.Total > 0 && s.onStateChanged != nil && ctx.Err() == nil {
		s.onStateChanged()
	}
	return summary, nil
}

func buildProbeURLs(primary, fallbacksCSV string) []string {
	primary = strings.TrimSpace(primary)
	if primary == "" {
		primary = defaultProbeTestURL
	}
	out := []string{primary}
	seen := map[string]struct{}{primary: {}}

	// When testing against a local loopback server with unchanged default public fallbacks,
	// avoid hitting external internet URLs during offline/unit tests.
	if isLoopbackProbeURL(primary) && strings.TrimSpace(fallbacksCSV) == strings.TrimSpace(model.DefaultProbeFallbackURLs) {
		return out
	}

	fields := strings.FieldsFunc(fallbacksCSV, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	for _, raw := range fields {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	return out
}

func isLoopbackProbeURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func delayTestWithFallback(ctx context.Context, clashClient *core.ClashClient, tag string, probeURLs []string, timeoutMS int) (int, error) {
	var lastErr error
	for _, u := range probeURLs {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		delayMS, err := clashClient.DelayTest(ctx, tag, u, timeoutMS)
		if err == nil && delayMS > 0 {
			return delayMS, nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = errors.New("zero delay returned")
		}
	}
	if lastErr == nil {
		lastErr = errors.New("delay test failed")
	}
	return 0, lastErr
}

func verifyBindingWithFallback(ctx context.Context, b model.PortBinding, probeURLs []string, timeout time.Duration) (int, error) {
	var lastErr error
	for _, u := range probeURLs {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		latencyMS, err := verifyBindingOnce(ctx, b, u, timeout)
		if err == nil {
			return latencyMS, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("verify probe failed")
	}
	return 0, lastErr
}

func (s *Service) runDelayProbe(
	ctx context.Context,
	req model.ProbeRequest,
	probeURLs []string,
	timeoutMS int,
	concurrency int,
) (*model.ProbeSummary, error) {
	if s.coreMgr == nil {
		return nil, errors.New("probe: core manager is not configured")
	}
	clashClient := s.coreMgr.ClashClient()
	if clashClient == nil {
		return nil, errors.New("probe: core is not running or Clash API is unavailable")
	}

	nodes, err := s.resolveTargetNodes(req)
	if err != nil {
		return nil, err
	}

	return s.executePool(ctx, "delay", len(nodes), concurrency, func(idx int) (string, model.ProbeItemResult) {
		node := nodes[idx]
		name := node.DisplayName()
		delayMS, err := delayTestWithFallback(ctx, clashClient, core.OutboundTag(node.UID), probeURLs, timeoutMS)
		now := time.Now().Unix()

		if err == nil && delayMS > 0 {
			_ = s.store.UpdateNodeProbe(node.UID, "alive", delayMS, now)
			return name, model.ProbeItemResult{
				Target:    node.UID,
				Name:      name,
				Success:   true,
				LatencyMS: delayMS,
			}
		}

		errMsg := "delay test failed"
		if err != nil {
			errMsg = err.Error()
		}
		_ = s.store.UpdateNodeProbe(node.UID, "dead", 0, now)
		return name, model.ProbeItemResult{
			Target:  node.UID,
			Name:    name,
			Success: false,
			Error:   errMsg,
		}
	}), nil
}

func (s *Service) runTCPingProbe(
	ctx context.Context,
	req model.ProbeRequest,
	timeout time.Duration,
	concurrency int,
) (*model.ProbeSummary, error) {
	nodes, err := s.resolveTargetNodes(req)
	if err != nil {
		return nil, err
	}

	return s.executePool(ctx, "tcping", len(nodes), concurrency, func(idx int) (string, model.ProbeItemResult) {
		node := nodes[idx]
		name := node.DisplayName()
		now := time.Now().Unix()

		host := strings.TrimSpace(node.Server)
		if host == "" || node.ServerPort <= 0 || node.ServerPort > 65535 {
			_ = s.store.UpdateNodeProbe(node.UID, "dead", 0, now)
			return name, model.ProbeItemResult{
				Target:  node.UID,
				Name:    name,
				Success: false,
				Error:   "invalid server address or port",
			}
		}

		addr := net.JoinHostPort(host, strconv.Itoa(node.ServerPort))
		dialer := net.Dialer{Timeout: timeout}
		start := time.Now()
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			_ = s.store.UpdateNodeProbe(node.UID, "dead", 0, now)
			return name, model.ProbeItemResult{
				Target:  node.UID,
				Name:    name,
				Success: false,
				Error:   err.Error(),
			}
		}
		_ = conn.Close()

		latencyMS := int(time.Since(start).Milliseconds())
		if latencyMS <= 0 {
			latencyMS = 1
		}
		_ = s.store.UpdateNodeProbe(node.UID, "alive", latencyMS, now)
		return name, model.ProbeItemResult{
			Target:    node.UID,
			Name:      name,
			Success:   true,
			LatencyMS: latencyMS,
		}
	}), nil
}

func (s *Service) runVerifyProbe(
	ctx context.Context,
	req model.ProbeRequest,
	probeURLs []string,
	timeout time.Duration,
	concurrency int,
	settings model.Settings,
) (*model.ProbeSummary, error) {
	bindings, err := s.resolveTargetBindings(req)
	if err != nil {
		return nil, err
	}

	type verifyOutcome struct {
		binding   model.PortBinding
		latencyMS int
		err       error
	}
	outcomes := make([]verifyOutcome, len(bindings))

	summary := s.executePool(ctx, "verify", len(bindings), concurrency, func(idx int) (string, model.ProbeItemResult) {
		b := bindings[idx]
		label := formatBindingLabel(b)
		targetID := strconv.FormatInt(b.ID, 10)

		latencyMS, pErr := verifyBindingWithFallback(ctx, b, probeURLs, timeout)
		outcomes[idx] = verifyOutcome{binding: b, latencyMS: latencyMS, err: pErr}
		if pErr != nil {
			return label, model.ProbeItemResult{
				Target:  targetID,
				Name:    label,
				Success: false,
				Error:   pErr.Error(),
			}
		}
		return label, model.ProbeItemResult{
			Target:    targetID,
			Name:      label,
			Success:   true,
			LatencyMS: latencyMS,
		}
	})

	if ctx.Err() != nil {
		return summary, nil
	}

	now := time.Now().Unix()
	threshold := settings.DeadPortFailThreshold
	if threshold <= 0 {
		threshold = defaultDeadPortFailThreshold
	}

	// Anti-false-positive Layer 2: Global outage circuit breaker.
	// If >=80% of tested ports fail simultaneously (with >=3 ports tested), suspect local network outage
	// and do NOT increment failure strikes or close any ports.
	circuitTripped := len(outcomes) >= circuitBreakerMinBindings &&
		summary.Failed*100 >= len(outcomes)*circuitBreakerFailPercent

	if circuitTripped {
		s.emitLog("warn", "probe.guardian",
			"circuit breaker tripped: %d/%d local proxy ports failed simultaneously (suspected local network outage); keeping all ports open without incrementing failure strikes",
			summary.Failed, len(outcomes))
		return summary, nil
	}

	// Anti-false-positive Layer 3: Consecutive failure threshold + auto-disable dead ports.
	for _, oc := range outcomes {
		b := oc.binding
		addr := net.JoinHostPort(b.Listen, strconv.Itoa(b.Port))
		targetName := strings.TrimSpace(b.TargetName)
		if targetName == "" {
			targetName = b.TargetRef
		}
		if oc.err == nil {
			if b.ConsecutiveFailures > 0 {
				s.emitLog("info", "probe.guardian",
					"port %s (%s) recovered (%dms); reset consecutive failures (%d -> 0)",
					addr, targetName, oc.latencyMS, b.ConsecutiveFailures)
			}
			_ = s.store.UpdatePortBindingHealth(b.ID, "ok", oc.latencyMS, now, 0, false, true)
			continue
		}

		strikes := b.ConsecutiveFailures + 1
		if settings.AutoDisableDeadPorts && strikes >= threshold {
			_ = s.store.UpdatePortBindingHealth(b.ID, "error", 0, now, strikes, true, false)
			s.emitLog("error", "probe.guardian",
				"port %s (%s) failed %d/%d consecutive checks (%v); auto-closing local port",
				addr, targetName, strikes, threshold, oc.err)
		} else {
			_ = s.store.UpdatePortBindingHealth(b.ID, "error", 0, now, strikes, false, true)
			s.emitLog("warn", "probe.guardian",
				"port %s (%s) health check failed (%d/%d): %v; keeping port open pending threshold",
				addr, targetName, strikes, threshold, oc.err)
		}
	}

	// Layer 4: Auto-recovery sweep for auto-disabled bindings (only on full sweep when enabled).
	if req.All && settings.AutoRecoverPorts {
		recovered := s.probeAutoDisabledForRecovery(ctx, probeURLs, int(timeout.Milliseconds()), concurrency)
		if recovered > 0 && summary.Total == 0 {
			summary.Total = recovered
			summary.Succeeded = recovered
		}
	}

	return summary, nil
}

func (s *Service) probeAutoDisabledForRecovery(
	ctx context.Context,
	probeURLs []string,
	timeoutMS int,
	concurrency int,
) int {
	if s.coreMgr == nil {
		return 0
	}
	clashClient := s.coreMgr.ClashClient()
	if clashClient == nil {
		return 0
	}
	allBindings, err := s.store.ListPortBindings(0)
	if err != nil {
		return 0
	}
	var paused []model.PortBinding
	for _, b := range allBindings {
		if b.AutoDisabled && !b.Enabled {
			paused = append(paused, b)
		}
	}
	if len(paused) == 0 {
		return 0
	}
	if timeoutMS <= 0 {
		timeoutMS = defaultProbeTimeoutMS
	}

	var (
		mu        sync.Mutex
		recovered int
	)
	now := time.Now().Unix()
	_ = s.executePool(ctx, "recover", len(paused), concurrency, func(idx int) (string, model.ProbeItemResult) {
		b := paused[idx]
		label := formatBindingLabel(b)
		tag, ok := bindingOutboundTag(b)
		if !ok {
			return label, model.ProbeItemResult{Target: strconv.FormatInt(b.ID, 10), Name: label, Success: false, Error: "unsupported target"}
		}
		delayMS, err := delayTestWithFallback(ctx, clashClient, tag, probeURLs, timeoutMS)
		if err != nil || delayMS <= 0 {
			return label, model.ProbeItemResult{Target: strconv.FormatInt(b.ID, 10), Name: label, Success: false}
		}
		if ctx.Err() == nil {
			_ = s.store.UpdatePortBindingHealth(b.ID, "ok", delayMS, now, 0, false, true)
			addr := net.JoinHostPort(b.Listen, strconv.Itoa(b.Port))
			targetName := strings.TrimSpace(b.TargetName)
			if targetName == "" {
				targetName = b.TargetRef
			}
			s.emitLog("info", "probe.guardian",
				"port %s (%s) passed recovery check (%dms); auto-reopening local port",
				addr, targetName, delayMS)
			mu.Lock()
			recovered++
			mu.Unlock()
		}
		return label, model.ProbeItemResult{Target: strconv.FormatInt(b.ID, 10), Name: label, Success: true, LatencyMS: delayMS}
	})
	return recovered
}

func bindingOutboundTag(b model.PortBinding) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(b.TargetType)) {
	case "node":
		if strings.TrimSpace(b.TargetRef) == "" {
			return "", false
		}
		return core.OutboundTag(strings.TrimSpace(b.TargetRef)), true
	case "group":
		gid, err := strconv.ParseInt(strings.TrimSpace(b.TargetRef), 10, 64)
		if err != nil || gid <= 0 {
			return "", false
		}
		return core.GroupTag(gid), true
	default:
		return "", false
	}
}

type exitIPTask struct {
	target  string
	name    string
	nodeUID string // non-empty when result should be persisted via UpdateNodeExitIP
	binding *model.PortBinding
}

func (s *Service) runExitIPProbe(
	ctx context.Context,
	req model.ProbeRequest,
	exitIPURL string,
	timeout time.Duration,
	concurrency int,
) (*model.ProbeSummary, error) {
	tasks, err := s.resolveExitIPTasks(req)
	if err != nil {
		return nil, err
	}

	return s.executePool(ctx, "exit_ip", len(tasks), concurrency, func(idx int) (string, model.ProbeItemResult) {
		task := tasks[idx]
		if task.binding == nil {
			return task.name, model.ProbeItemResult{
				Target:  task.target,
				Name:    task.name,
				Success: false,
				Error:   "node has no active local port binding; bind node to a local proxy port before probing exit IP",
			}
		}

		info, latencyMS, err := probeExitIPViaBinding(ctx, *task.binding, exitIPURL, timeout)
		if err != nil {
			return task.name, model.ProbeItemResult{
				Target:  task.target,
				Name:    task.name,
				Success: false,
				Error:   err.Error(),
			}
		}

		if task.nodeUID != "" && ctx.Err() == nil {
			_ = s.store.UpdateNodeExitIP(task.nodeUID, info.IP, info.Country, info.ASN, time.Now().Unix())
		}
		return task.name, model.ProbeItemResult{
			Target:      task.target,
			Name:        task.name,
			Success:     true,
			LatencyMS:   latencyMS,
			ExitIP:      info.IP,
			ExitCountry: info.Country,
			ExitASN:     info.ASN,
		}
	}), nil
}

func (s *Service) resolveTargetNodes(req model.ProbeRequest) ([]model.Node, error) {
	if len(req.NodeUIDs) > 0 {
		seen := make(map[string]struct{}, len(req.NodeUIDs))
		out := make([]model.Node, 0, len(req.NodeUIDs))
		for _, uid := range req.NodeUIDs {
			uid = strings.TrimSpace(uid)
			if uid == "" {
				continue
			}
			if _, dup := seen[uid]; dup {
				continue
			}
			seen[uid] = struct{}{}
			n, err := s.store.GetNode(uid)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				return nil, fmt.Errorf("probe: get node %q: %w", uid, err)
			}
			out = append(out, *n)
		}
		return out, nil
	}

	if req.GroupID > 0 {
		if s.groups == nil {
			return nil, errors.New("probe: group resolver is not configured")
		}
		nodes, err := s.groups.ResolveGroupNodes(req.GroupID)
		if err != nil {
			return nil, fmt.Errorf("probe: resolve group %d nodes: %w", req.GroupID, err)
		}
		return nodes, nil
	}

	if req.All {
		nodes, err := s.store.ListNodes(model.NodeFilter{EnabledOnly: true})
		if err != nil {
			return nil, fmt.Errorf("probe: list enabled nodes: %w", err)
		}
		return nodes, nil
	}

	return nil, errors.New("probe: specify node_uids, group_id, or all=true")
}

func (s *Service) resolveTargetBindings(req model.ProbeRequest) ([]model.PortBinding, error) {
	if len(req.BindingIDs) > 0 {
		selected := make(map[int64]bool, len(req.BindingIDs))
		for _, id := range req.BindingIDs {
			if id <= 0 {
				return nil, errors.New("probe: binding_ids must contain positive IDs")
			}
			selected[id] = true
		}
		bindings, err := s.store.ListPortBindings(0)
		if err != nil {
			return nil, err
		}
		out := make([]model.PortBinding, 0, len(selected))
		for _, b := range bindings {
			if b.Enabled && selected[b.ID] {
				out = append(out, b)
			}
		}
		return out, nil
	}
	if req.BindingID > 0 {
		b, err := s.store.GetPortBinding(req.BindingID)
		if err != nil {
			return nil, fmt.Errorf("probe: get port binding %d: %w", req.BindingID, err)
		}
		return []model.PortBinding{*b}, nil
	}

	if req.PoolID > 0 {
		list, err := s.store.ListPortBindings(req.PoolID)
		if err != nil {
			return nil, fmt.Errorf("probe: list pool %d bindings: %w", req.PoolID, err)
		}
		out := make([]model.PortBinding, 0, len(list))
		for _, b := range list {
			if b.Enabled {
				out = append(out, b)
			}
		}
		return out, nil
	}

	if req.All {
		list, err := s.store.ListPortBindings(0)
		if err != nil {
			return nil, fmt.Errorf("probe: list all bindings: %w", err)
		}
		out := make([]model.PortBinding, 0, len(list))
		for _, b := range list {
			if b.Enabled {
				out = append(out, b)
			}
		}
		return out, nil
	}

	return nil, errors.New("probe: specify binding_id, pool_id, or all=true")
}

func (s *Service) resolveExitIPTasks(req model.ProbeRequest) ([]exitIPTask, error) {
	// Node-targeted exit IP probe (via NodeUIDs or GroupID).
	if len(req.NodeUIDs) > 0 || req.GroupID > 0 {
		nodes, err := s.resolveTargetNodes(req)
		if err != nil {
			return nil, err
		}
		allBindings, err := s.store.ListPortBindings(0)
		if err != nil {
			return nil, fmt.Errorf("probe: list bindings for exit_ip: %w", err)
		}
		bindingByNode := make(map[string]model.PortBinding)
		for _, b := range allBindings {
			if !b.Enabled || b.TargetType != "node" || b.TargetRef == "" {
				continue
			}
			if _, exists := bindingByNode[b.TargetRef]; !exists {
				bindingByNode[b.TargetRef] = b
			}
		}

		tasks := make([]exitIPTask, 0, len(nodes))
		for _, n := range nodes {
			t := exitIPTask{
				target:  n.UID,
				name:    n.DisplayName(),
				nodeUID: n.UID,
			}
			if b, ok := bindingByNode[n.UID]; ok {
				cp := b
				t.binding = &cp
			}
			tasks = append(tasks, t)
		}
		return tasks, nil
	}

	// Binding-targeted exit IP probe.
	bindings, err := s.resolveTargetBindings(req)
	if err != nil {
		return nil, err
	}

	tasks := make([]exitIPTask, 0, len(bindings))
	seenNode := make(map[string]struct{})
	for _, b := range bindings {
		cp := b
		task := exitIPTask{
			target:  strconv.FormatInt(b.ID, 10),
			name:    formatBindingLabel(b),
			binding: &cp,
		}
		if b.TargetType == "node" && b.TargetRef != "" {
			task.nodeUID = b.TargetRef
			if len(req.BindingIDs) == 0 {
				task.target = b.TargetRef
				// Pool-wide probes report one result per node even for dual pools.
				if req.BindingID <= 0 {
					if _, dup := seenNode[b.TargetRef]; dup {
						continue
					}
					seenNode[b.TargetRef] = struct{}{}
				}
			}
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func (s *Service) executePool(
	ctx context.Context,
	mode string,
	total int,
	concurrency int,
	fn func(idx int) (currentLabel string, result model.ProbeItemResult),
) *model.ProbeSummary {
	summary := &model.ProbeSummary{
		Mode:    mode,
		Total:   total,
		Results: make([]model.ProbeItemResult, total),
	}
	if total == 0 {
		return summary
	}

	workers := concurrency
	if workers <= 0 {
		workers = defaultProbeConcurrency
	}
	if workers > total {
		workers = total
	}

	jobs := make(chan int, total)
	for i := 0; i < total; i++ {
		jobs <- i
	}
	close(jobs)

	var (
		wg        sync.WaitGroup
		progMu    sync.Mutex
		completed int
		succeeded int
		failed    int
	)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				var (
					label string
					res   model.ProbeItemResult
				)
				if ctx.Err() != nil {
					res = model.ProbeItemResult{
						Success: false,
						Error:   ctx.Err().Error(),
					}
				} else {
					label, res = fn(idx)
				}

				summary.Results[idx] = res

				progMu.Lock()
				completed++
				if res.Success {
					succeeded++
				} else {
					failed++
				}
				evt := ProgressEvent{
					Mode:      mode,
					Completed: completed,
					Total:     total,
					Succeeded: succeeded,
					Failed:    failed,
					Current:   label,
				}
				progMu.Unlock()

				if s.onEvent != nil {
					s.onEvent("probe.progress", evt)
				}
			}
		}()
	}

	wg.Wait()
	summary.Succeeded = succeeded
	summary.Failed = failed
	return summary
}

func verifyBindingOnce(ctx context.Context, b model.PortBinding, testURL string, timeout time.Duration) (int, error) {
	client, tr, err := newProxyHTTPClient(b, timeout)
	if err != nil {
		return 0, err
	}
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, testURL, nil)
	if err != nil {
		return 0, fmt.Errorf("build verify request: %w", err)
	}
	req.Header.Set("User-Agent", "sub2proxy-probe/1.0")

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	if resp.StatusCode >= 400 {
		return 0, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}

	latencyMS := int(time.Since(start).Milliseconds())
	if latencyMS <= 0 {
		latencyMS = 1
	}
	return latencyMS, nil
}

func probeExitIPViaBinding(ctx context.Context, b model.PortBinding, exitIPURL string, timeout time.Duration) (ExitIPInfo, int, error) {
	client, tr, err := newProxyHTTPClient(b, timeout)
	if err != nil {
		return ExitIPInfo{}, 0, err
	}
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, exitIPURL, nil)
	if err != nil {
		return ExitIPInfo{}, 0, fmt.Errorf("build exit_ip request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "sub2proxy-probe/1.0")

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return ExitIPInfo{}, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ExitIPInfo{}, 0, fmt.Errorf("exit_ip endpoint returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxExitIPBodyBytes))
	if err != nil {
		return ExitIPInfo{}, 0, fmt.Errorf("read exit_ip response: %w", err)
	}

	info, err := ParseExitIPResponse(body)
	if err != nil {
		return ExitIPInfo{}, 0, err
	}

	latencyMS := int(time.Since(start).Milliseconds())
	if latencyMS <= 0 {
		latencyMS = 1
	}
	return info, latencyMS, nil
}

func newProxyHTTPClient(b model.PortBinding, timeout time.Duration) (*http.Client, *http.Transport, error) {
	if b.Port < 1 || b.Port > 65535 {
		return nil, nil, fmt.Errorf("invalid binding port %d", b.Port)
	}
	proxyAddr := net.JoinHostPort(localConnectHost(b.Listen), strconv.Itoa(b.Port))
	proto := strings.ToLower(strings.TrimSpace(b.Protocol))

	baseDialer := &net.Dialer{Timeout: timeout}
	tr := &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: timeout,
		TLSHandshakeTimeout:   timeout,
	}

	switch proto {
	case "socks", "socks5":
		var auth *proxy.Auth
		if b.Username != "" || b.Password != "" {
			auth = &proxy.Auth{
				User:     b.Username,
				Password: b.Password,
			}
		}
		socksDialer, err := proxy.SOCKS5("tcp", proxyAddr, auth, baseDialer)
		if err != nil {
			return nil, nil, fmt.Errorf("create socks5 dialer: %w", err)
		}
		if ctxDialer, ok := socksDialer.(proxy.ContextDialer); ok {
			tr.DialContext = ctxDialer.DialContext
		} else {
			tr.DialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
				return socksDialer.Dial(network, addr)
			}
		}

	case "http", "mixed", "":
		proxyURL := &url.URL{
			Scheme: "http",
			Host:   proxyAddr,
		}
		if b.Username != "" || b.Password != "" {
			proxyURL.User = url.UserPassword(b.Username, b.Password)
		}
		tr.Proxy = http.ProxyURL(proxyURL)
		tr.DialContext = baseDialer.DialContext

	default:
		return nil, nil, fmt.Errorf("unsupported binding protocol %q", b.Protocol)
	}

	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
	return client, tr, nil
}

func localConnectHost(listen string) string {
	h := strings.TrimSpace(listen)
	switch h {
	case "", "0.0.0.0", "*":
		return "127.0.0.1"
	case "::", "[::]":
		return "::1"
	default:
		return strings.Trim(h, "[]")
	}
}

func formatBindingLabel(b model.PortBinding) string {
	if b.TargetName != "" {
		return fmt.Sprintf(":%d (%s)", b.Port, b.TargetName)
	}
	return fmt.Sprintf("%s:%d", b.Listen, b.Port)
}

// ParseExitIPResponse parses JSON responses from ip.sb, ip-api.com, ipinfo.io, or compatible GeoIP APIs.
func ParseExitIPResponse(data []byte) (ExitIPInfo, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return ExitIPInfo{}, fmt.Errorf("decode exit_ip json: %w", err)
	}

	ip := firstNonEmptyString(raw, "ip", "query")
	if ip == "" {
		return ExitIPInfo{}, errors.New("exit_ip response missing ip/query field")
	}

	country := firstNonEmptyString(raw, "country_code", "countryCode", "country")
	asn := extractASN(raw)

	return ExitIPInfo{
		IP:      ip,
		Country: country,
		ASN:     asn,
	}, nil
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s := strings.TrimSpace(anyToString(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func extractASN(m map[string]any) string {
	// Direct combined AS field (e.g. ip-api.com: "AS13335 Cloudflare, Inc.").
	if asVal := firstNonEmptyString(m, "as"); asVal != "" {
		return asVal
	}

	// Structured ASN field (e.g. ip.sb: asn=2497, asn_organization="IIJ").
	org := firstNonEmptyString(m, "asn_organization", "organization", "org", "isp")
	if rawASN, ok := m["asn"]; ok {
		asnStr := normalizeASNValue(rawASN)
		if asnStr != "" {
			if org != "" && !strings.Contains(strings.ToUpper(asnStr), strings.ToUpper(org)) &&
				!strings.HasPrefix(strings.ToUpper(org), strings.ToUpper(asnStr)) {
				return asnStr + " " + org
			}
			if org != "" && strings.HasPrefix(strings.ToUpper(org), strings.ToUpper(asnStr)) {
				return org
			}
			return asnStr
		}
	}

	// Fallback to org / organization / isp (e.g. ipinfo.io: org="AS15169 Google LLC").
	return org
}

func normalizeASNValue(v any) string {
	switch val := v.(type) {
	case float64:
		n := int64(val)
		if n <= 0 {
			return ""
		}
		return fmt.Sprintf("AS%d", n)
	case int:
		if val <= 0 {
			return ""
		}
		return fmt.Sprintf("AS%d", val)
	case int64:
		if val <= 0 {
			return ""
		}
		return fmt.Sprintf("AS%d", val)
	case string:
		s := strings.TrimSpace(val)
		if s == "" || s == "0" {
			return ""
		}
		if _, err := strconv.ParseInt(s, 10, 64); err == nil {
			return "AS" + s
		}
		return s
	default:
		return ""
	}
}

func anyToString(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	default:
		return ""
	}
}

// StartWatchdog starts the periodic health check loop when HealthCheckIntervalSec > 0.
func (s *Service) StartWatchdog(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	s.watchdogBaseCtx = ctx
	intervalSec := s.watchdogIntervalSec
	explicit := s.watchdogIntervalSet
	s.mu.Unlock()

	if !explicit {
		if settings, err := s.store.GetSettings(); err == nil {
			intervalSec = settings.HealthCheckIntervalSec
		}
	}

	s.mu.Lock()
	s.watchdogIntervalSec = intervalSec
	s.restartWatchdogLocked()
	s.mu.Unlock()
}

// StopWatchdog stops any running health watchdog goroutine and waits for it to terminate.
func (s *Service) StopWatchdog() {
	s.mu.Lock()
	cancel := s.watchdogCancel
	done := s.watchdogDone
	s.watchdogCancel = nil
	s.watchdogDone = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// UpdateWatchdogInterval dynamically updates the watchdog interval in seconds.
// Setting sec <= 0 stops the watchdog; setting sec > 0 starts or restarts it immediately if StartWatchdog was called.
func (s *Service) UpdateWatchdogInterval(sec int) {
	if sec < 0 {
		sec = 0
	}
	s.mu.Lock()
	s.watchdogIntervalSec = sec
	s.watchdogIntervalSet = true
	s.restartWatchdogLocked()
	s.mu.Unlock()
}

func (s *Service) restartWatchdogLocked() {
	for s.watchdogCancel != nil || s.watchdogDone != nil {
		prevCancel := s.watchdogCancel
		prevDone := s.watchdogDone
		s.watchdogCancel = nil
		s.watchdogDone = nil

		if prevCancel != nil {
			prevCancel()
		}
		if prevDone != nil {
			s.mu.Unlock()
			<-prevDone
			s.mu.Lock()
		}
	}

	if s.watchdogIntervalSec <= 0 || s.watchdogBaseCtx == nil || s.watchdogBaseCtx.Err() != nil {
		return
	}

	wCtx, cancel := context.WithCancel(s.watchdogBaseCtx)
	done := make(chan struct{})
	interval := time.Duration(s.watchdogIntervalSec) * time.Second

	s.watchdogCancel = cancel
	s.watchdogDone = done

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-wCtx.Done():
				return
			case <-ticker.C:
				s.runWatchdogSweep(wCtx)
			}
		}
	}()
}

// runWatchdogSweep runs a conservative low-concurrency verification + recovery sweep to avoid self-inflicted false positives.
func (s *Service) runWatchdogSweep(ctx context.Context) {
	settings, err := s.store.GetSettings()
	if err != nil {
		return
	}
	concurrency := settings.ProbeConcurrency
	if concurrency <= 0 || concurrency > watchdogMaxConcurrency {
		concurrency = watchdogMaxConcurrency
	}
	timeoutMS := settings.ProbeTimeoutMS
	if timeoutMS < watchdogMinTimeoutMS {
		timeoutMS = watchdogMinTimeoutMS
	}
	testURL := strings.TrimSpace(settings.ProbeTestURL)
	if testURL == "" {
		testURL = defaultProbeTestURL
	}
	probeURLs := buildProbeURLs(testURL, settings.ProbeFallbackURLs)
	summary, err := s.runVerifyProbe(ctx, model.ProbeRequest{Mode: "verify", All: true}, probeURLs, time.Duration(timeoutMS)*time.Millisecond, concurrency, settings)
	if err == nil && summary != nil && summary.Total > 0 && s.onStateChanged != nil && ctx.Err() == nil {
		s.onStateChanged()
	}
}
