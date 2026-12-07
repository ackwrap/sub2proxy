package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"sub2proxy/internal/control"
	"sub2proxy/internal/exporter"
	"sub2proxy/internal/group"
	"sub2proxy/internal/model"
)

// StartRegionalProxies optionally syncs subscriptions, auto-creates regional node groups,
// creates or rebuilds regional proxy pools/gateways, reconciles sing-box immediately,
// and optionally exports the resulting bindings to CSV.
func (d *Daemon) StartRegionalProxies(ctx context.Context, req model.RegionalLaunchRequest) (_ *model.RegionalLaunchResult, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(d.baseCtx(), cancel)
	defer stop()
	select {
	case d.regionalLaunches <- struct{}{}:
		defer func() { <-d.regionalLaunches }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.isStopping() {
		return nil, errors.New("daemon is stopping")
	}
	if req.SubscriptionID < 0 || req.MaxPerRegion < 0 {
		return nil, fmt.Errorf("%w: subscription_id and max_per_region must not be negative", control.ErrBadRequest)
	}
	if req.SubscriptionID > 0 {
		if _, err := d.store.GetSubscription(req.SubscriptionID); err != nil {
			return nil, fmt.Errorf("subscription #%d: %w", req.SubscriptionID, err)
		}
	}

	settings, err := d.store.GetSettings()
	if err != nil {
		return nil, fmt.Errorf("daemon: load settings: %w", err)
	}

	// Normalize defaults and validate inputs.
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "gateway"
	}
	if mode != "gateway" && mode != "batch" {
		return nil, fmt.Errorf("%w: unsupported mode %q (must be gateway or batch)", control.ErrBadRequest, req.Mode)
	}

	protocol := strings.ToLower(strings.TrimSpace(req.Protocol))
	if protocol == "" {
		protocol = strings.ToLower(strings.TrimSpace(settings.DefaultProtocol))
	}
	if protocol == "" {
		protocol = "mixed"
	}
	switch protocol {
	case "mixed", "socks", "http", "dual":
	default:
		return nil, fmt.Errorf("%w: unsupported protocol %q", control.ErrBadRequest, protocol)
	}

	listen := strings.TrimSpace(req.Listen)
	if listen == "" {
		listen = strings.TrimSpace(settings.DefaultListen)
	}
	if listen == "" {
		listen = "127.0.0.1"
	}
	if strings.EqualFold(listen, "localhost") {
		listen = "127.0.0.1"
	}
	listen = strings.Trim(listen, "[]")
	if net.ParseIP(listen) == nil {
		return nil, fmt.Errorf("%w: invalid regional listen IP %q", control.ErrBadRequest, listen)
	}

	startPort := req.StartPort
	if startPort == 0 {
		startPort = 20000
	}
	if startPort < 1 || startPort > 65535 {
		return nil, fmt.Errorf("%w: start_port %d out of valid range (1-65535)", control.ErrBadRequest, startPort)
	}

	syncMode := strings.ToLower(strings.TrimSpace(req.SyncMode))
	if syncMode == "" {
		syncMode = "dynamic"
	}
	if syncMode != "dynamic" && syncMode != "snapshot" {
		return nil, fmt.Errorf("%w: unsupported sync_mode %q (must be dynamic or snapshot)", control.ErrBadRequest, req.SyncMode)
	}

	authMode := strings.ToLower(strings.TrimSpace(req.AuthMode))
	if authMode == "" {
		authMode = strings.ToLower(strings.TrimSpace(settings.DefaultAuthMode))
	}
	if authMode == "" {
		authMode = "none"
	}
	switch authMode {
	case "none", "shared", "random":
	default:
		return nil, fmt.Errorf("%w: unsupported auth_mode %q", control.ErrBadRequest, authMode)
	}
	if authMode == "shared" && req.AuthUsername == "" && req.AuthPassword == "" {
		req.AuthUsername, req.AuthPassword = settings.DefaultAuthUsername, settings.DefaultAuthPassword
		if req.AuthUsername == "" && req.AuthPassword == "" {
			return nil, fmt.Errorf("%w: shared authentication requires a username or password", control.ErrBadRequest)
		}
	}

	res := &model.RegionalLaunchResult{
		Bindings: []model.PortBinding{},
	}
	defer func() {
		if err == nil {
			return
		}
		if len(res.Warnings) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.Join(res.Warnings, "; "))
		}
		if res.SyncedSubscriptions > 0 || res.GroupsCreated > 0 || res.PoolsCreated > 0 || res.PoolsUpdated > 0 {
			err = fmt.Errorf("%w (already committed: %d subscription(s) synced, %d group(s) created, %d pool(s) created, %d updated)",
				err, res.SyncedSubscriptions, res.GroupsCreated, res.PoolsCreated, res.PoolsUpdated)
		}
	}()

	if req.SyncFirst {
		if err := d.syncRegionalSubscriptions(ctx, req.SubscriptionID, res); err != nil {
			return nil, err
		}
	}

	targetGroups, err := d.ensureRegionalGroups(ctx, req, res)
	if err != nil {
		return nil, err
	}
	if len(targetGroups) == 0 {
		return nil, fmt.Errorf("%w: no regional node groups matched available nodes", control.ErrBadRequest)
	}
	res.GroupsMatched = len(targetGroups)

	targetKind := "group_gateway"
	if mode == "batch" {
		targetKind = "batch"
	}

	existingPools, err := d.poolSvc.ListPools()
	if err != nil {
		return nil, fmt.Errorf("list proxy pools: %w", err)
	}
	existingByGroup := make(map[int64]model.ProxyPool, len(existingPools))
	usedNames := make(map[string]bool, len(existingPools))
	for _, p := range existingPools {
		if p.RegionalManaged && p.Kind == targetKind && p.SourceType == "group" {
			existingByGroup[p.SourceID] = p
		}
		usedNames[strings.ToLower(strings.TrimSpace(p.Name))] = true
	}

	nextPort := startPort
	touchedPoolIDs := make(map[int64]bool, len(targetGroups))

	for _, g := range targetGroups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		enabled := true
		poolReq := model.ProxyPoolRequest{
			RegionalManaged: true,
			Kind:            targetKind,
			SourceType:      "group",
			SourceID:        g.ID,
			Protocol:        protocol,
			Listen:          listen,
			AuthMode:        authMode,
			AuthUsername:    req.AuthUsername,
			AuthPassword:    req.AuthPassword,
			SyncMode:        syncMode,
			Enabled:         &enabled,
		}
		if mode == "batch" {
			poolReq.MaxCount = req.MaxPerRegion
			poolReq.AliveOnly = req.AliveOnly
		}

		if existing, exists := existingByGroup[g.ID]; exists {
			poolReq.Name, poolReq.FixedPort, poolReq.StartPort = existing.Name, existing.FixedPort, existing.StartPort
			if _, err := d.poolSvc.UpdatePoolContext(ctx, existing.ID, poolReq); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("group %q: update pool %q failed: %v", g.Name, existing.Name, err))
				continue
			}
			res.PoolsUpdated++
			touchedPoolIDs[existing.ID] = true
			continue
		}

		usedPorts, err := d.store.ListUsedPorts(0)
		if err != nil {
			return nil, fmt.Errorf("list used ports: %w", err)
		}
		port, err := findNextRegionalPort(ctx, listen, nextPort, protocol, usedPorts)
		if err != nil {
			return nil, err
		}
		if port == 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("group %q: no available local port at or above %d", g.Name, nextPort))
			continue
		}
		baseName := "region-" + g.Name
		if mode == "batch" {
			baseName = "region-batch-" + g.Name
			poolReq.StartPort = port
		} else {
			poolReq.FixedPort = port
		}
		poolReq.Name = pickUniqueRegionalName(baseName, usedNames)
		created, err := d.poolSvc.CreatePoolContext(ctx, poolReq)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("group %q: %v", g.Name, err))
			continue
		}

		res.PoolsCreated++
		usedNames[strings.ToLower(strings.TrimSpace(created.Name))] = true
		touchedPoolIDs[created.ID] = true

		createdBindings, err := d.poolSvc.ListBindings(created.ID)
		if err != nil {
			return nil, err
		}
		highestPort := port
		for _, b := range createdBindings {
			highestPort = max(highestPort, b.Port)
		}
		nextPort = highestPort + 1
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(touchedPoolIDs) == 0 {
		return nil, errors.New("no regional pools could be applied")
	}
	configured, err := d.reconcile(ctx)
	if err != nil {
		return nil, fmt.Errorf("reconcile regional proxies: %w", err)
	}
	selected := make([]model.PortBinding, 0)
	for _, b := range configured {
		if touchedPoolIDs[b.PoolID] && b.Enabled {
			selected = append(selected, b)
		}
	}
	res.Bindings, err = d.regionalBindings(ctx, selected, false)
	if err != nil {
		return nil, err
	}
	res.Warnings = appendRegionalPortWarnings(res.Warnings, selected, res.Bindings, "was not loaded by the core")
	if len(res.Bindings) == 0 {
		return nil, errors.New("no regional ports were loaded by the core")
	}
	if req.AliveOnly {
		var gateways []int64
		for _, b := range res.Bindings {
			if b.TargetType == "group" {
				gateways = append(gateways, b.ID)
			}
		}
		if len(gateways) > 0 {
			if _, err := d.RunProbe(ctx, model.ProbeRequest{Mode: "verify", BindingIDs: gateways}); err != nil {
				return nil, fmt.Errorf("verify regional gateways: %w", err)
			}
		}
		previous := res.Bindings
		res.Bindings, err = d.regionalBindings(ctx, previous, true)
		if err != nil {
			return nil, err
		}
		res.Warnings = appendRegionalPortWarnings(res.Warnings, previous, res.Bindings, "did not pass the alive filter")
		if len(res.Bindings) == 0 {
			return nil, errors.New("no loaded regional ports passed the alive filter")
		}
	}
	if req.ProbeExitIP {
		ids := make([]int64, 0, len(res.Bindings))
		for _, b := range res.Bindings {
			ids = append(ids, b.ID)
		}
		res.ExitIPProbe, err = d.RunProbe(ctx, model.ProbeRequest{Mode: "exit_ip", BindingIDs: ids})
		if err != nil {
			return nil, fmt.Errorf("probe regional exit IPs: %w", err)
		}
		previous := res.Bindings
		res.Bindings, err = d.regionalBindings(ctx, previous, req.AliveOnly)
		if err != nil {
			return nil, err
		}
		res.Warnings = appendRegionalPortWarnings(res.Warnings, previous, res.Bindings, "was no longer available after exit IP probing")
		if len(res.Bindings) == 0 {
			return nil, errors.New("no regional ports remained active after probing")
		}
		exits := make(map[string]model.ProbeItemResult, len(res.ExitIPProbe.Results))
		for _, probe := range res.ExitIPProbe.Results {
			if probe.Success {
				exits[probe.Target] = probe
			}
		}
		for i := range res.Bindings {
			b := &res.Bindings[i]
			if exit, ok := exits[strconv.FormatInt(b.ID, 10)]; ok {
				b.ExitIP, b.ExitCountry, b.ExitASN = exit.ExitIP, exit.ExitCountry, exit.ExitASN
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("port %d in pool %q did not return an exit IP", b.Port, b.PoolName))
			}
		}
	}
	res.TotalBindings = len(res.Bindings)

	if exportPath := strings.TrimSpace(req.ExportCSVPath); exportPath != "" {
		resp, err := exporter.RenderContext(ctx, res.Bindings, model.ExportRequest{
			Format: "csv", Template: "standard", UTF8BOM: true, FilePath: exportPath,
		}, settings)
		if err != nil {
			return nil, fmt.Errorf("export regional csv: %w", err)
		}
		d.recordLastExport(resp.FilePath, resp.Generated)
		res.ExportedPath, res.Export = resp.FilePath, resp
	}

	// Broadcast state updates to connected TUI / event listeners.
	if d.hub != nil {
		d.hub.Broadcast("group.updated", map[string]any{"changed": true})
		d.hub.Broadcast("pool.updated", map[string]any{"binding_count": res.TotalBindings})
	}

	return res, nil
}

func (d *Daemon) syncRegionalSubscriptions(ctx context.Context, subID int64, res *model.RegionalLaunchResult) error {
	if subID > 0 {
		if err := d.subSvc.Sync(ctx, subID); err != nil {
			return fmt.Errorf("sync subscription #%d: %w", subID, err)
		}
		res.SyncedSubscriptions++
		return nil
	}
	subs, err := d.subSvc.List()
	if err != nil {
		return err
	}
	for _, s := range subs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !s.Enabled || s.SourceType == "manual" {
			continue
		}
		if err := d.subSvc.Sync(ctx, s.ID); err != nil {
			return fmt.Errorf("sync subscription #%d: %w", s.ID, err)
		}
		res.SyncedSubscriptions++
	}
	return nil
}

func (d *Daemon) ensureRegionalGroups(ctx context.Context, req model.RegionalLaunchRequest, res *model.RegionalLaunchResult) ([]model.NodeGroup, error) {
	nodes, err := d.store.ListNodes(model.NodeFilter{SubscriptionID: req.SubscriptionID, EnabledOnly: true})
	if err != nil {
		return nil, err
	}
	allGroups, err := d.store.ListNodeGroups()
	if err != nil {
		return nil, err
	}
	owned := make(map[string]model.NodeGroup)
	names := make(map[string]bool, len(allGroups))
	for _, g := range allGroups {
		names[strings.ToLower(strings.TrimSpace(g.Name))] = true
		if g.RegionalTemplate != "" && g.RegionalSubscriptionID == req.SubscriptionID {
			owned[g.RegionalTemplate] = g
		}
	}

	var targets []model.NodeGroup
	for _, template := range group.AutoGroupTemplates() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if template.Name == "全部节点" || (template.Name == "自动选择" && !req.IncludeGlobal) {
			continue
		}
		if g, exists := owned[template.Name]; exists {
			if g.Enabled && len(group.MatchNodes(g, nodes)) > 0 {
				targets = append(targets, g)
			}
			continue
		}
		scope := "全部订阅"
		if req.SubscriptionID > 0 {
			scope = fmt.Sprintf("订阅 #%d", req.SubscriptionID)
			template.FilterSubscriptions = strconv.FormatInt(req.SubscriptionID, 10)
		}
		template.RegionalTemplate, template.RegionalSubscriptionID = template.Name, req.SubscriptionID
		template.Name = pickUniqueRegionalName(template.Name+"（"+scope+"）", names)
		draft := model.NodeGroup{
			Enabled: true, RegionalSubscriptionID: req.SubscriptionID,
			FilterInclude: template.FilterInclude, FilterExclude: template.FilterExclude,
		}
		if len(group.MatchNodes(draft, nodes)) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		g, err := d.store.CreateNodeGroup(template, true)
		if err != nil {
			return nil, fmt.Errorf("create regional group %q: %w", template.Name, err)
		}
		res.GroupsCreated++
		d.onGroupChanged()
		names[strings.ToLower(strings.TrimSpace(g.Name))] = true
		targets = append(targets, *g)
	}
	return targets, nil
}

func (d *Daemon) regionalBindings(ctx context.Context, expected []model.PortBinding, aliveOnly bool) ([]model.PortBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	loaded, err := d.listExportBindings(true)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]model.PortBinding, len(expected))
	for _, b := range expected {
		byID[b.ID] = b
	}
	bindings := make([]model.PortBinding, 0, len(expected))
	for _, b := range loaded {
		want, ok := byID[b.ID]
		if !ok || b.PoolID != want.PoolID || !b.SameListener(want) {
			continue
		}
		if aliveOnly && !exporter.IsBindingAlive(b) {
			continue
		}
		bindings = append(bindings, b)
	}
	return bindings, nil
}

func appendRegionalPortWarnings(warnings []string, expected, available []model.PortBinding, reason string) []string {
	if len(expected) == len(available) {
		return warnings
	}
	availableIDs := make(map[int64]bool, len(available))
	for _, b := range available {
		availableIDs[b.ID] = true
	}
	for _, b := range expected {
		if !availableIDs[b.ID] {
			warnings = append(warnings, fmt.Sprintf("port %d in pool %q %s", b.Port, b.PoolName, reason))
		}
	}
	return warnings
}

func pickUniqueRegionalName(base string, usedLower map[string]bool) string {
	candidate := strings.TrimSpace(base)
	if !usedLower[strings.ToLower(candidate)] {
		return candidate
	}
	for suffix := 2; ; suffix++ {
		next := fmt.Sprintf("%s-%d", candidate, suffix)
		if !usedLower[strings.ToLower(next)] {
			return next
		}
	}
}

func findNextRegionalPort(ctx context.Context, listen string, startPort int, protocol string, usedPorts map[int]bool) (int, error) {
	dual := protocol == "dual"
	maxStart := 65535
	if dual {
		maxStart = 65534
	}
	for port := startPort; port <= maxStart; port++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if usedPorts[port] {
			continue
		}
		if dual && usedPorts[port+1] {
			continue
		}
		if !isLocalPortFree(listen, port) {
			continue
		}
		if dual && !isLocalPortFree(listen, port+1) {
			continue
		}
		return port, nil
	}
	return 0, nil
}

func isLocalPortFree(listen string, port int) bool {
	if port < 1 || port > 65535 {
		return false
	}
	host := strings.TrimSpace(listen)
	if host == "" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}
