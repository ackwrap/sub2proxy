package tui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"sub2proxy/internal/exporter"
	"sub2proxy/internal/model"
	"sub2proxy/internal/tui/components"
)

func (m *AppModel) selectedPool() *model.ProxyPool {
	if len(m.pools) == 0 || m.poolCursor < 0 || m.poolCursor >= len(m.pools) {
		return nil
	}
	return &m.pools[m.poolCursor]
}

func (m *AppModel) visibleBindings() []model.PortBinding {
	if !m.proxyScopeSelected {
		return m.bindings
	}
	p := m.selectedPool()
	if p == nil {
		return m.bindings
	}
	filtered := make([]model.PortBinding, 0, len(m.bindings))
	for _, b := range m.bindings {
		if b.PoolID == p.ID {
			filtered = append(filtered, b)
		}
	}
	return filtered
}

func (m *AppModel) selectedBinding() *model.PortBinding {
	vis := m.visibleBindings()
	if len(vis) == 0 || m.bindingCursor < 0 || m.bindingCursor >= len(vis) {
		return nil
	}
	b := vis[m.bindingCursor]
	return &b
}

// nextFreePort scans existing bindings and pools and returns the first unused port >= base.
func (m *AppModel) nextFreePort(base int) int {
	if base <= 0 {
		base = 20000
	}
	used := make(map[int]bool, len(m.bindings)+len(m.pools)*2)
	for _, b := range m.bindings {
		if b.Port > 0 {
			used[b.Port] = true
		}
	}
	for _, p := range m.pools {
		if p.FixedPort > 0 {
			used[p.FixedPort] = true
			if strings.EqualFold(p.Protocol, "dual") {
				used[p.FixedPort+1] = true
			}
		}
		if p.StartPort > 0 {
			used[p.StartPort] = true
		}
	}
	port := base
	for used[port] && port < 65535 {
		port++
	}
	return port
}

// uniquePoolName returns base if unused, or appends -2, -3, ... to avoid colliding with existing pools.
func (m *AppModel) uniquePoolName(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "pool"
	}
	exists := make(map[string]bool, len(m.pools))
	for _, p := range m.pools {
		exists[strings.ToLower(strings.TrimSpace(p.Name))] = true
	}
	if !exists[strings.ToLower(base)] {
		return base
	}
	for i := 2; i < 10000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !exists[strings.ToLower(cand)] {
			return cand
		}
	}
	return base
}

func (m *AppModel) handleProxiesKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "w", "h", "l", "left", "right":
		m.proxyFocusPane = 1 - m.proxyFocusPane
	case "f":
		m.proxyScopeSelected = !m.proxyScopeSelected
		m.bindingCursor = ClampCursor(m.bindingCursor, len(m.visibleBindings()))
		if m.proxyScopeSelected {
			name := m.tr("selected pool", "当前选中池")
			if p := m.selectedPool(); p != nil {
				name = p.Name
			}
			return m, m.setToast(components.ToastInfo, m.trf("Bindings scope: Selected Pool Only (%s)", "端口范围: 仅显示当前代理池 (%s)", name))
		}
		return m, m.setToast(components.ToastInfo, m.tr("Bindings scope: All Pools", "端口范围: 显示全部代理池"))
	case "up", "k":
		if m.proxyFocusPane == 0 {
			if m.poolCursor > 0 {
				m.poolCursor--
				m.bindingCursor = ClampCursor(m.bindingCursor, len(m.visibleBindings()))
			}
		} else {
			if m.bindingCursor > 0 {
				m.bindingCursor--
			}
		}
	case "down", "j":
		if m.proxyFocusPane == 0 {
			if m.poolCursor < len(m.pools)-1 {
				m.poolCursor++
				m.bindingCursor = ClampCursor(m.bindingCursor, len(m.visibleBindings()))
			}
		} else {
			vis := m.visibleBindings()
			if m.bindingCursor < len(vis)-1 {
				m.bindingCursor++
			}
		}
	case "S":
		m.openStartRegionalProxiesModal(0, false)
	case "b":
		m.openBatchPoolWizard("group", 0, nil)
	case "g":
		m.openGroupGatewayModal(0, "")
	case "a":
		m.openPinPortModal("", "")
	case "e", "enter":
		if m.proxyFocusPane == 0 {
			if p := m.selectedPool(); p != nil {
				m.openEditPoolModal(*p)
			} else {
				m.openBatchPoolWizard("group", 0, nil)
			}
		} else {
			if b := m.selectedBinding(); b != nil {
				m.openEditBindingModal(*b)
			} else if p := m.selectedPool(); p != nil {
				m.openEditPoolModal(*p)
			}
		}
	case "R":
		if p := m.selectedPool(); p != nil {
			return m, m.rebuildPoolCmd(p.ID, p.Name)
		}
		return m, m.setToast(components.ToastWarn, m.tr("Select a pool to rebuild", "请先选择要重建的代理池"))
	case "v":
		if m.proxyFocusPane == 1 {
			if b := m.selectedBinding(); b != nil {
				return m, m.runProbeCmd(model.ProbeRequest{Mode: "verify", BindingID: b.ID}, reloadStatus|reloadBindings|reloadPools)
			}
		}
		if m.proxyFocusPane == 0 {
			if p := m.selectedPool(); p != nil {
				return m, m.runProbeCmd(model.ProbeRequest{Mode: "verify", PoolID: p.ID}, reloadStatus|reloadBindings|reloadPools)
			}
		}
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "verify", All: true}, reloadStatus|reloadBindings|reloadPools)
	case "i":
		if p := m.selectedPool(); p != nil && m.proxyFocusPane == 0 {
			return m, m.runProbeCmd(model.ProbeRequest{Mode: "exit_ip", PoolID: p.ID}, reloadStatus|reloadBindings|reloadNodes)
		}
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "exit_ip", All: true}, reloadStatus|reloadBindings|reloadNodes)
	case "x":
		m.openVisualExportModal()
	case "c":
		if b := m.selectedBinding(); b != nil {
			m.openCopyBindingModal(*b)
		} else {
			return m, m.setToast(components.ToastWarn, m.tr("No port binding selected to copy", "未选中可复制的端口绑定"))
		}
	case "s":
		m.showAuthPlain = !m.showAuthPlain
		state := m.tr("masked (***)", "已脱敏 (***)")
		if m.showAuthPlain {
			state = m.tr("visible (plain)", "明文显示")
		}
		return m, m.setToast(components.ToastInfo, m.tr("Proxy credentials: ", "代理认证密码: ")+state)
	case "d":
		if m.proxyFocusPane == 0 {
			if p := m.selectedPool(); p != nil {
				m.confirmModal = m.newConfirmModal(
					"pool.delete",
					m.tr("Delete Proxy Pool?", "删除代理池？"),
					m.trf("Delete pool #%d %q and close all %d bound local port(s)?", "确认删除代理池 #%d %q 并关闭其全部 %d 个本地监听端口？", p.ID, p.Name, p.BindingCount),
					true,
					p.ID,
				)
			}
		} else {
			if b := m.selectedBinding(); b != nil {
				m.confirmModal = m.newConfirmModal(
					"binding.delete",
					m.tr("Delete Port Binding?", "删除端口绑定？"),
					m.trf("Remove local listener %s:%d (%s -> %s)?", "确认移除本地监听 %s:%d (%s -> %s)？", b.Listen, b.Port, b.Protocol, b.TargetName),
					true,
					b.ID,
				)
			}
		}
	case "r":
		return m, tea.Batch(m.loadPoolsCmd(), m.loadBindingsCmd())
	}
	return m, nil
}

func (m *AppModel) renderProxiesView(w, h int) string {
	// Top pane: Pools list (~35% height, min 5 lines); Bottom pane: Port Bindings table (rest)
	topH := h * 36 / 100
	if topH < 5 {
		topH = 5
	}
	if topH > 12 {
		topH = 12
	}
	botH := h - topH
	if botH < 5 {
		botH = 5
	}

	topPane := m.renderPoolsPane(w, topH)
	botPane := m.renderBindingsPane(w, botH)
	return topPane + "\n" + botPane
}

func (m *AppModel) renderPoolsPane(w, h int) string {
	focused := m.proxyFocusPane == 0
	innerW := w - 2
	if innerW < 40 {
		innerW = 40
	}

	title := m.trf(" Proxy Pools (%d) ", " 代理池 (%d) ", len(m.pools))
	if focused {
		title = styleCyan.Render("▸" + title + m.tr("[FOCUSED] ", "[当前焦点] "))
	} else {
		title = styleMuted.Render(" " + title + m.tr("(press [w] to focus) ", "(按 [w] 切换焦点) "))
	}

	// Columns: Dot(2) ID(4) Name(flex) Kind(13) Proto(6) Listen(14) Bindings(9) Sync(8)
	fixed := 2 + 4 + 13 + 6 + 14 + 9 + 8 + 8
	nameW := innerW - fixed
	if nameW < 10 {
		nameW = 10
	}

	hdr := strings.Join([]string{
		"  ",
		PadRight("ID", 4),
		PadRight(m.tr("Pool Name", "代理池名称"), nameW),
		PadRight(m.tr("Kind", "类型"), 13),
		PadRight(m.tr("Proto", "协议"), 6),
		PadRight(m.tr("Listen", "监听地址"), 14),
		PadLeft(m.tr("Alive/Tot", "存活/总数"), 9),
		PadRight(m.tr("Sync", "同步"), 8),
	}, " ")

	lines := []string{title, styleTableHeader.Width(innerW).MaxWidth(innerW).Render(hdr)}
	listH := h - 3
	if listH < 1 {
		listH = 1
	}

	if len(m.pools) == 0 {
		lines = append(lines, styleCyan.Render(m.tr("  No proxy pools yet — press [b] Batch Pool Wizard, [g] Group Gateway, or [a] Pinned Port.", "  暂无代理池 — 按 [b] 批量代理池向导、[g] 分组网关 或 [a] 固定单端口。")))
	} else {
		start, end := WindowRange(m.poolCursor, len(m.pools), listH)
		for i := start; i < end; i++ {
			p := m.pools[i]
			sel := focused && i == m.poolCursor
			bCount := fmt.Sprintf("%d/%d", p.AliveBindings, p.BindingCount)
			if sel {
				row := strings.Join([]string{
					"▸ ",
					PadRight(fmt.Sprintf("%d", p.ID), 4),
					PadRight(p.Name, nameW),
					PadRight(p.Kind, 13),
					PadRight(p.Protocol, 6),
					PadRight(p.Listen, 14),
					PadLeft(bCount, 9),
					PadRight(p.SyncMode, 8),
				}, " ")
				lines = append(lines, styleRowSelected.Width(innerW).MaxWidth(innerW).Render(row))
			} else {
				mark := FormatEnabledDot(p.Enabled)
				if i == m.poolCursor {
					mark = styleCyan.Render("›")
				}
				row := strings.Join([]string{
					mark + " ",
					PadRight(fmt.Sprintf("%d", p.ID), 4),
					PadRight(p.Name, nameW),
					styleIndigo.Render(PadRight(p.Kind, 13)),
					styleCyan.Render(PadRight(p.Protocol, 6)),
					PadRight(p.Listen, 14),
					PadLeft(bCount, 9),
					styleMuted.Render(PadRight(p.SyncMode, 8)),
				}, " ")
				lines = append(lines, styleRowNormal.Width(innerW).MaxWidth(innerW).Render(row))
			}
		}
	}

	box := stylePanelBorder
	if focused {
		box = stylePanelFocused
	}
	return box.Width(w - 2).Height(h - 2).MaxHeight(h).Render(strings.Join(lines, "\n"))
}

func (m *AppModel) renderBindingsPane(w, h int) string {
	focused := m.proxyFocusPane == 1
	innerW := w - 2
	if innerW < 40 {
		innerW = 40
	}

	vis := m.visibleBindings()
	m.bindingCursor = ClampCursor(m.bindingCursor, len(vis))

	scopeLabel := m.tr("Scope:All Pools([f])", "范围:全部池([f])")
	countStr := fmt.Sprintf("%d", len(vis))
	if m.proxyScopeSelected {
		pName := m.tr("Selected", "当前池")
		if p := m.selectedPool(); p != nil {
			pName = Truncate(p.Name, 14)
		}
		scopeLabel = m.trf("Scope:%s([f])", "范围:%s([f])", pName)
		countStr = fmt.Sprintf("%d/%d", len(vis), len(m.bindings))
	}

	authLabel := m.tr("Auth:masked([s])", "密码:脱敏([s])")
	if m.showAuthPlain {
		authLabel = m.tr("Auth:PLAIN([s])", "密码:明文([s])")
	}
	title := m.trf(" Port Bindings (%s)  %s  %s ", " 端口绑定 (%s)  %s  %s ", countStr, scopeLabel, authLabel)
	if focused {
		title = styleCyan.Render("▸" + title + m.tr("[FOCUSED] ", "[当前焦点] "))
	} else {
		title = styleMuted.Render(" " + title + m.tr("(press [w] to focus) ", "(按 [w] 切换焦点) "))
	}

	// Columns: Sel(2) Port(6) Proto(6) Listen(11) Pool(flex) Target(flex) Auth(11) Lat(6) Ver(4) Exit(flex)
	fixed := 2 + 6 + 6 + 11 + 11 + 6 + 4 + 10
	rem := innerW - fixed
	if rem < 24 {
		rem = 24
	}
	poolW := rem * 22 / 100
	targetW := rem * 44 / 100
	exitW := rem - poolW - targetW
	if poolW < 8 {
		poolW = 8
	}
	if targetW < 10 {
		targetW = 10
	}
	if exitW < 8 {
		exitW = 8
	}

	hdr := strings.Join([]string{
		"  ",
		PadLeft(m.tr("Port", "端口"), 6),
		PadRight(m.tr("Proto", "协议"), 6),
		PadRight(m.tr("Listen", "监听"), 11),
		PadRight(m.tr("Pool", "代理池"), poolW),
		PadRight(m.tr("Target / Node", "目标节点"), targetW),
		PadRight(m.tr("Auth", "认证"), 11),
		PadLeft(m.tr("Lat", "延迟"), 6),
		PadRight(m.tr("Ver", "验证"), 4),
		PadRight(m.tr("Exit IP/Geo", "出口地区"), exitW),
	}, " ")

	lines := []string{title, styleTableHeader.Width(innerW).MaxWidth(innerW).Render(hdr)}
	listH := h - 3
	if listH < 1 {
		listH = 1
	}

	if len(vis) == 0 {
		if m.proxyScopeSelected && len(m.bindings) > 0 {
			lines = append(lines, styleMuted.Render(m.tr("  Selected pool has no port bindings. Press [f] to show All Pools.", "  当前选中代理池暂无端口绑定，按 [f] 切换显示全部代理池。")))
		} else {
			lines = append(lines, styleMuted.Render(m.tr("  No active local port bindings. Create a Batch Pool [b], Group Gateway [g], or Pinned Port [a].", "  暂无活跃本地端口绑定。按 [b] 批量代理池、[g] 分组网关 或 [a] 固定端口创建。")))
		}
	} else {
		start, end := WindowRange(m.bindingCursor, len(vis), listH)
		for i := start; i < end; i++ {
			b := vis[i]
			sel := focused && i == m.bindingCursor
			authStr := "-"
			if b.Username != "" || b.Password != "" {
				if m.showAuthPlain {
					authStr = b.Username + ":" + b.Password
				} else {
					authStr = "***:***"
				}
			}
			lat := b.VerifyLatencyMS
			if lat <= 0 {
				lat = b.NodeLatencyMS
			}
			exitInfo := "-"
			if b.ExitCountry != "" && b.ExitIP != "" {
				exitInfo = b.ExitCountry + " " + b.ExitIP
			} else if b.ExitIP != "" {
				exitInfo = b.ExitIP
			} else if b.ExitCountry != "" {
				exitInfo = b.ExitCountry
			}
			target := nonEmpty(b.TargetName, b.TargetRef)

			if sel {
				latPlain := "-"
				if lat > 0 {
					latPlain = fmt.Sprintf("%dms", lat)
				}
				verPlain := "-"
				if b.AutoDisabled {
					verPlain = "PAUS"
				} else if b.VerifyStatus == "ok" {
					verPlain = "OK"
				} else if b.VerifyStatus == "error" {
					if b.ConsecutiveFailures > 0 {
						verPlain = fmt.Sprintf("E%d", b.ConsecutiveFailures)
					} else {
						verPlain = "ERR"
					}
				}
				row := strings.Join([]string{
					"▸ ",
					PadLeft(fmt.Sprintf("%d", b.Port), 6),
					PadRight(b.Protocol, 6),
					PadRight(b.Listen, 11),
					PadRight(b.PoolName, poolW),
					PadRight(target, targetW),
					PadRight(authStr, 11),
					PadLeft(latPlain, 6),
					PadRight(verPlain, 4),
					PadRight(exitInfo, exitW),
				}, " ")
				lines = append(lines, styleRowSelected.Width(innerW).MaxWidth(innerW).Render(row))
			} else {
				mark := FormatEnabledDot(b.Enabled)
				if i == m.bindingCursor {
					mark = styleCyan.Render("›")
				}
				row := strings.Join([]string{
					mark + " ",
					styleCyan.Render(PadLeft(fmt.Sprintf("%d", b.Port), 6)),
					styleIndigo.Render(PadRight(b.Protocol, 6)),
					PadRight(b.Listen, 11),
					PadRight(b.PoolName, poolW),
					PadRight(target, targetW),
					styleMuted.Render(PadRight(authStr, 11)),
					FormatLatency(lat, b.NodeStatus, 6),
					formatBindingVerifyCell(b),
					styleSubtleText(PadRight(exitInfo, exitW)),
				}, " ")
				lines = append(lines, styleRowNormal.Width(innerW).MaxWidth(innerW).Render(row))
			}
		}
	}

	box := stylePanelBorder
	if focused {
		box = stylePanelFocused
	}
	return box.Width(w - 2).Height(h - 2).MaxHeight(h).Render(strings.Join(lines, "\n"))
}

// --- Pool, Binding & Export Modals ---

func (m *AppModel) openStartRegionalProxiesModal(subID int64, syncFirst bool) {
	subOpts := []components.SelectOption{
		{Label: m.tr("All Subscriptions", "全部订阅"), Value: "0"},
	}
	selectedScope := "0"
	for _, s := range m.subs {
		val := strconv.FormatInt(s.ID, 10)
		subOpts = append(subOpts, components.SelectOption{
			Label: fmt.Sprintf("#%d %s (%d)", s.ID, s.Name, s.NodeCount),
			Value: val,
		})
		if subID > 0 && s.ID == subID {
			selectedScope = val
		}
	}
	if subID > 0 && selectedScope == "0" {
		val := strconv.FormatInt(subID, 10)
		subOpts = append(subOpts, components.SelectOption{
			Label: m.trf("Subscription #%d", "订阅 #%d", subID),
			Value: val,
		})
		selectedScope = val
	}

	defaultListen := nonEmpty(m.settings.DefaultListen, "127.0.0.1")
	defaultProto := nonEmpty(m.settings.DefaultProtocol, "mixed")
	defaultAuth := nonEmpty(m.settings.DefaultAuthMode, "none")
	suggestedPort := m.nextFreePort(20000)

	fields := []*components.FormField{
		{
			Key:     "sub_scope",
			Label:   m.tr("Subscription Scope", "订阅范围"),
			Kind:    components.FieldSelect,
			Value:   selectedScope,
			Options: subOpts,
		},
		{
			Key:       "sync_first",
			Label:     m.tr("Sync Before Launch", "启动前同步订阅"),
			Kind:      components.FieldToggle,
			BoolValue: syncFirst,
			Hint:      m.tr("Fetch & filter latest nodes before grouping", "分组建池前先拉取并过滤最新节点"),
		},
		{
			Key:   "mode",
			Label: m.tr("Launch Mode", "启动模式"),
			Kind:  components.FieldSelect,
			Value: "gateway",
			Options: []components.SelectOption{
				{Label: m.tr("gateway (1 mixed port per region)", "gateway (每地区1个高可用混合端口)"), Value: "gateway"},
				{Label: m.tr("batch (expand nodes per region)", "batch (按地区批量展开全部节点)"), Value: "batch"},
			},
			Hint: m.tr("gateway = 1 mixed port per region; batch = expand nodes per region", "gateway = 每地区1个高可用混合端口；batch = 按地区批量展开全部节点"),
		},
		{
			Key:   "protocol",
			Label: m.tr("Protocol", "代理协议"),
			Kind:  components.FieldSelect,
			Value: defaultProto,
			Options: []components.SelectOption{
				{Label: m.tr("mixed (SOCKS5 + HTTP on same port)", "mixed (同端口同时支持 SOCKS5 + HTTP)"), Value: "mixed"},
				{Label: m.tr("socks (SOCKS5 only)", "socks (仅 SOCKS5)"), Value: "socks"},
				{Label: m.tr("http (HTTP only)", "http (仅 HTTP)"), Value: "http"},
				{Label: m.tr("dual (Paired SOCKS5 + HTTP ports)", "dual (成对分配 SOCKS5 + HTTP 双端口)"), Value: "dual"},
			},
		},
		{
			Key:         "listen",
			Label:       m.tr("Listen Addr", "监听地址"),
			Kind:        components.FieldText,
			Value:       defaultListen,
			Placeholder: m.tr("127.0.0.1 or 0.0.0.0", "127.0.0.1 或 0.0.0.0"),
		},
		{
			Key:      "start_port",
			Label:    m.tr("Start Port", "起始端口"),
			Kind:     components.FieldText,
			Value:    strconv.Itoa(suggestedPort),
			Required: true,
		},
		{
			Key:       "include_global",
			Label:     m.tr("Include Global Group", "包含全局自动选择"),
			Kind:      components.FieldToggle,
			BoolValue: true,
			Hint:      m.tr("Include 自动选择 global gateway", "包含「自动选择」全局高可用网关"),
		},
		{
			Key:       "alive_only",
			Label:     m.tr("Alive Only", "仅存活节点"),
			Kind:      components.FieldToggle,
			BoolValue: false,
			Hint:      m.tr("Use live batch nodes and verify gateways before listing or exporting", "批量池仅用存活节点；网关先自检再列出或导出"),
		},
		{
			Key:         "max_per_region",
			Label:       m.tr("Max Per Region", "每地区上限 (0=不限)"),
			Kind:        components.FieldText,
			Value:       "0",
			Placeholder: m.tr("0 = unlimited (for batch mode)", "0 = 不限（batch 模式生效）"),
		},
		{
			Key:   "auth_mode",
			Label: m.tr("Auth Mode", "认证方式"),
			Kind:  components.FieldSelect,
			Value: defaultAuth,
			Options: []components.SelectOption{
				{Label: m.tr("none (No authentication)", "none (无认证)"), Value: "none"},
				{Label: m.tr("shared (Same user/pass for all)", "shared (所有端口共用账密)"), Value: "shared"},
				{Label: m.tr("random (Unique user/pass per port)", "random (每端口随机独立账密)"), Value: "random"},
			},
		},
		{
			Key:         "auth_user",
			Label:       m.tr("Auth Username", "认证用户名"),
			Kind:        components.FieldText,
			Value:       m.settings.DefaultAuthUsername,
			Placeholder: m.tr("used when auth=shared", "auth=shared 时生效"),
		},
		{
			Key:         "auth_pass",
			Label:       m.tr("Auth Password", "认证密码"),
			Kind:        components.FieldText,
			Value:       m.settings.DefaultAuthPassword,
			Placeholder: m.tr("used when auth=shared", "auth=shared 时生效"),
		},
		{
			Key:         "export_csv",
			Label:       m.tr("Export CSV Path", "导出 CSV 路径"),
			Kind:        components.FieldText,
			Value:       "",
			Placeholder: m.tr("optional e.g. regional-proxies.csv", "可选，留空不导出"),
		},
	}

	fm := m.newFormModal(
		"pool.start_regions",
		m.tr("Start Regional Mixed Proxies", "一键按地区启动混合代理"),
		m.tr("Auto-filters junk nodes, groups by region, and starts local mixed proxy ports immediately", "自动过滤垃圾节点、按地区智能分组并立即启动本地混合代理端口"),
		fields,
	)
	fm.SubmitLabel = m.tr("Start Proxies (Ctrl+S)", "立即启动 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) openBatchPoolWizard(sourceType string, sourceID int64, manualUIDs []string) {
	if sourceType == "" {
		sourceType = "group"
	}
	defaultName := "batch-pool"
	if sourceType == "group" && sourceID > 0 {
		for _, g := range m.groups {
			if g.ID == sourceID {
				defaultName = "pool-" + g.Name
				break
			}
		}
	} else if sourceType == "manual" && len(manualUIDs) > 0 {
		defaultName = fmt.Sprintf("pool-selected-%d", len(manualUIDs))
	}
	defaultName = m.uniquePoolName(defaultName)

	sourceOpts := []components.SelectOption{{Label: m.tr("0 (None / All)", "0 (无 / 全部)"), Value: "0"}}
	for _, g := range m.groups {
		sourceOpts = append(sourceOpts, components.SelectOption{
			Label: m.trf("Group #%d: %s (%d)", "分组 #%d: %s (%d)", g.ID, g.Name, g.MatchedCount),
			Value: strconv.FormatInt(g.ID, 10),
		})
	}
	for _, s := range m.subs {
		sourceOpts = append(sourceOpts, components.SelectOption{
			Label: m.trf("Sub #%d: %s (%d)", "订阅 #%d: %s (%d)", s.ID, s.Name, s.NodeCount),
			Value: strconv.FormatInt(s.ID, 10),
		})
	}

	defaultListen := nonEmpty(m.settings.DefaultListen, "127.0.0.1")
	defaultProto := nonEmpty(m.settings.DefaultProtocol, "mixed")
	defaultAuth := nonEmpty(m.settings.DefaultAuthMode, "none")
	suggestedPort := m.nextFreePort(20000)

	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Pool Name", "代理池名称"), Kind: components.FieldText, Value: defaultName, Required: true},
		{Key: "source_type", Label: m.tr("Source Type", "节点来源"), Kind: components.FieldSelect, Value: sourceType, Options: []components.SelectOption{
			{Label: m.tr("group (Node Group)", "group (节点分组)"), Value: "group"},
			{Label: m.tr("subscription (Subscription)", "subscription (指定订阅)"), Value: "subscription"},
			{Label: m.tr("all (All Enabled Nodes)", "all (全部启用节点)"), Value: "all"},
			{Label: m.tr("manual (Selected Node UIDs)", "manual (手动指定节点 UID)"), Value: "manual"},
		}},
		{Key: "source_id", Label: m.tr("Source ID", "来源 ID"), Kind: components.FieldSelect, Value: strconv.FormatInt(sourceID, 10), Options: sourceOpts},
		{Key: "manual_uids", Label: m.tr("Manual UIDs", "手动节点 UID"), Kind: components.FieldText, Value: strings.Join(manualUIDs, ","), Placeholder: m.tr("comma-separated node UIDs (for manual source)", "逗号分隔节点 UID（仅 manual 来源使用）")},
		{Key: "protocol", Label: m.tr("Protocol", "代理协议"), Kind: components.FieldSelect, Value: defaultProto, Options: []components.SelectOption{
			{Label: m.tr("mixed (SOCKS5 + HTTP on same port)", "mixed (同端口同时支持 SOCKS5 + HTTP)"), Value: "mixed"},
			{Label: m.tr("socks (SOCKS5 only)", "socks (仅 SOCKS5)"), Value: "socks"},
			{Label: m.tr("http (HTTP only)", "http (仅 HTTP)"), Value: "http"},
			{Label: m.tr("dual (Paired SOCKS5 + HTTP ports)", "dual (成对分配 SOCKS5 + HTTP 双端口)"), Value: "dual"},
		}},
		{Key: "listen", Label: m.tr("Listen Addr", "监听地址"), Kind: components.FieldText, Value: defaultListen, Placeholder: m.tr("127.0.0.1 or 0.0.0.0", "127.0.0.1 或 0.0.0.0")},
		{Key: "start_port", Label: m.tr("Start Port", "起始端口"), Kind: components.FieldText, Value: strconv.Itoa(suggestedPort), Required: true},
		{Key: "max_count", Label: m.tr("Max Count (0=all)", "最大数量 (0=全部)"), Kind: components.FieldText, Value: "20"},
		{Key: "alive_only", Label: m.tr("Alive Only", "仅存活节点"), Kind: components.FieldToggle, BoolValue: false},
		{Key: "max_latency_ms", Label: m.tr("Max Latency (ms)", "最大延迟 (ms)"), Kind: components.FieldText, Value: "0", Placeholder: m.tr("0 = unlimited", "0 = 不限")},
		{Key: "dedup_exit_ip", Label: m.tr("Dedup Exit IP", "按出口 IP 去重"), Kind: components.FieldToggle, BoolValue: false},
		{Key: "auth_mode", Label: m.tr("Auth Mode", "认证方式"), Kind: components.FieldSelect, Value: defaultAuth, Options: []components.SelectOption{
			{Label: m.tr("none (No authentication)", "none (无认证)"), Value: "none"},
			{Label: m.tr("shared (Same user/pass for all)", "shared (所有端口共用账密)"), Value: "shared"},
			{Label: m.tr("random (Unique user/pass per port)", "random (每端口随机独立账密)"), Value: "random"},
		}},
		{Key: "auth_user", Label: m.tr("Auth Username", "认证用户名"), Kind: components.FieldText, Value: m.settings.DefaultAuthUsername, Placeholder: m.tr("used when auth=shared", "auth=shared 时生效")},
		{Key: "auth_pass", Label: m.tr("Auth Password", "认证密码"), Kind: components.FieldText, Value: m.settings.DefaultAuthPassword, Placeholder: m.tr("used when auth=shared", "auth=shared 时生效")},
		{Key: "sync_mode", Label: m.tr("Sync Mode", "同步策略"), Kind: components.FieldSelect, Value: "dynamic", Options: []components.SelectOption{
			{Label: m.tr("dynamic (Sticky Port auto-reconcile)", "dynamic (粘性端口自动同步)"), Value: "dynamic"},
			{Label: m.tr("snapshot (Frozen binding set)", "snapshot (快照冻结端口映射)"), Value: "snapshot"},
		}},
	}

	fm := m.newFormModal(
		"pool.batch",
		m.tr("Batch Pool Wizard", "批量代理池向导"),
		m.tr("Press F2 (or Ctrl+P) to Preview port allocation & conflicts before creating", "按 F2（或 Ctrl+P）预览端口分配与冲突检测，按 Ctrl+S 创建"),
		fields,
	)
	fm.HasPreview = true
	fm.PreviewLabel = m.tr("Preview Ports (F2)", "预览端口 (F2)")
	fm.PreviewTitle = m.tr("Port Allocation & Conflict Preview", "端口分配与冲突预览")
	fm.SubmitLabel = m.tr("Create Pool (Ctrl+S)", "创建代理池 (Ctrl+S)")
	m.applyFormPreviewHelp(fm)
	m.formModal = fm
}

func (m *AppModel) openGroupGatewayModal(groupID int64, groupName string) {
	grpOpts := make([]components.SelectOption, 0, len(m.groups)+1)
	for _, g := range m.groups {
		grpOpts = append(grpOpts, components.SelectOption{
			Label: fmt.Sprintf("#%d %s [%s] (%d)", g.ID, g.Name, g.Type, g.MatchedCount),
			Value: strconv.FormatInt(g.ID, 10),
		})
	}
	if len(grpOpts) == 0 {
		grpOpts = append(grpOpts, components.SelectOption{Label: m.tr("No groups yet — create one in [2] Groups", "暂无分组 — 请先在 [2] 分组中创建"), Value: "0"})
	}
	if groupID == 0 && len(m.groups) > 0 {
		groupID = m.groups[0].ID
		groupName = m.groups[0].Name
	}
	defaultName := "gw-group"
	if groupName != "" {
		defaultName = "gw-" + groupName
	}
	defaultName = m.uniquePoolName(defaultName)
	suggestedPort := m.nextFreePort(10808)

	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Gateway Name", "网关名称"), Kind: components.FieldText, Value: defaultName, Required: true},
		{Key: "source_id", Label: m.tr("Target Group", "目标分组"), Kind: components.FieldSelect, Value: strconv.FormatInt(groupID, 10), Options: grpOpts},
		{Key: "protocol", Label: m.tr("Protocol", "代理协议"), Kind: components.FieldSelect, Value: nonEmpty(m.settings.DefaultProtocol, "mixed"), Options: []components.SelectOption{
			{Label: m.tr("mixed (SOCKS5 + HTTP)", "mixed (SOCKS5 + HTTP 同端口)"), Value: "mixed"},
			{Label: m.tr("socks (SOCKS5)", "socks (仅 SOCKS5)"), Value: "socks"},
			{Label: m.tr("http (HTTP)", "http (仅 HTTP)"), Value: "http"},
			{Label: m.tr("dual (SOCKS5 + HTTP pair)", "dual (SOCKS5 + HTTP 双端口)"), Value: "dual"},
		}},
		{Key: "listen", Label: m.tr("Listen Addr", "监听地址"), Kind: components.FieldText, Value: nonEmpty(m.settings.DefaultListen, "127.0.0.1")},
		{Key: "fixed_port", Label: m.tr("Fixed Port", "固定端口"), Kind: components.FieldText, Value: strconv.Itoa(suggestedPort), Required: true},
		{Key: "auth_mode", Label: m.tr("Auth Mode", "认证方式"), Kind: components.FieldSelect, Value: nonEmpty(m.settings.DefaultAuthMode, "none"), Options: []components.SelectOption{
			{Label: m.tr("none", "none (无认证)"), Value: "none"},
			{Label: m.tr("shared", "shared (指定账密)"), Value: "shared"},
			{Label: m.tr("random", "random (随机账密)"), Value: "random"},
		}},
		{Key: "auth_user", Label: m.tr("Auth Username", "认证用户名"), Kind: components.FieldText, Value: m.settings.DefaultAuthUsername},
		{Key: "auth_pass", Label: m.tr("Auth Password", "认证密码"), Kind: components.FieldText, Value: m.settings.DefaultAuthPassword},
	}

	fm := m.newFormModal("pool.gateway", m.tr("Create Group Gateway", "创建分组网关"), m.tr("Expose an entire auto-switching node group on one stable local port", "将整个自动调度节点分组暴露为单一稳定的本地端口"), fields)
	fm.SubmitLabel = m.tr("Create Gateway (Ctrl+S)", "创建网关 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) openPinPortModal(nodeUID, nodeName string) {
	if nodeUID == "" && len(m.nodes) > 0 {
		nodeUID = m.nodes[0].UID
		nodeName = m.nodes[0].DisplayName()
	}
	defaultName := "pin-node"
	if nodeName != "" {
		defaultName = "pin-" + Truncate(nodeName, 20)
	}
	defaultName = m.uniquePoolName(defaultName)
	suggestedPort := m.nextFreePort(10888)

	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Pin Name", "固定端口名称"), Kind: components.FieldText, Value: defaultName, Required: true},
		{Key: "node_uid", Label: m.tr("Node UID", "节点 UID"), Kind: components.FieldText, Value: nodeUID, Placeholder: m.tr("Node stable UID", "节点稳定 UID"), Required: true},
		{Key: "protocol", Label: m.tr("Protocol", "代理协议"), Kind: components.FieldSelect, Value: nonEmpty(m.settings.DefaultProtocol, "mixed"), Options: []components.SelectOption{
			{Label: m.tr("mixed (SOCKS5 + HTTP)", "mixed (SOCKS5 + HTTP 同端口)"), Value: "mixed"},
			{Label: m.tr("socks (SOCKS5)", "socks (仅 SOCKS5)"), Value: "socks"},
			{Label: m.tr("http (HTTP)", "http (仅 HTTP)"), Value: "http"},
			{Label: m.tr("dual (SOCKS5 + HTTP pair)", "dual (SOCKS5 + HTTP 双端口)"), Value: "dual"},
		}},
		{Key: "listen", Label: m.tr("Listen Addr", "监听地址"), Kind: components.FieldText, Value: nonEmpty(m.settings.DefaultListen, "127.0.0.1")},
		{Key: "fixed_port", Label: m.tr("Fixed Port", "固定端口"), Kind: components.FieldText, Value: strconv.Itoa(suggestedPort), Required: true},
		{Key: "auth_mode", Label: m.tr("Auth Mode", "认证方式"), Kind: components.FieldSelect, Value: nonEmpty(m.settings.DefaultAuthMode, "none"), Options: []components.SelectOption{
			{Label: m.tr("none", "none (无认证)"), Value: "none"},
			{Label: m.tr("shared", "shared (指定账密)"), Value: "shared"},
			{Label: m.tr("random", "random (随机账密)"), Value: "random"},
		}},
		{Key: "auth_user", Label: m.tr("Auth Username", "认证用户名"), Kind: components.FieldText, Value: m.settings.DefaultAuthUsername},
		{Key: "auth_pass", Label: m.tr("Auth Password", "认证密码"), Kind: components.FieldText, Value: m.settings.DefaultAuthPassword},
	}
	fm := m.newFormModal("pool.pin", m.tr("Pin Node to Fixed Port", "固定节点到独立端口"), m.tr("Bind one specific node permanently to a dedicated local proxy port", "将指定单个节点永久绑定到一个专用本地代理端口"), fields)
	fm.SubmitLabel = m.tr("Create Pin (Ctrl+S)", "创建绑定 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) openEditPoolModal(p model.ProxyPool) {
	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Pool Name", "代理池名称"), Kind: components.FieldText, Value: p.Name, Required: true},
		{Key: "protocol", Label: m.tr("Protocol", "代理协议"), Kind: components.FieldSelect, Value: nonEmpty(p.Protocol, "mixed"), Options: []components.SelectOption{
			{Label: "mixed", Value: "mixed"},
			{Label: "socks", Value: "socks"},
			{Label: "http", Value: "http"},
			{Label: "dual", Value: "dual"},
		}},
		{Key: "listen", Label: m.tr("Listen Addr", "监听地址"), Kind: components.FieldText, Value: p.Listen},
		{Key: "start_port", Label: m.tr("Start Port", "起始端口"), Kind: components.FieldText, Value: strconv.Itoa(p.StartPort)},
		{Key: "fixed_port", Label: m.tr("Fixed Port", "固定端口"), Kind: components.FieldText, Value: strconv.Itoa(p.FixedPort)},
		{Key: "max_count", Label: m.tr("Max Count", "最大数量"), Kind: components.FieldText, Value: strconv.Itoa(p.MaxCount)},
		{Key: "alive_only", Label: m.tr("Alive Only", "仅存活节点"), Kind: components.FieldToggle, BoolValue: p.AliveOnly},
		{Key: "max_latency_ms", Label: m.tr("Max Latency (ms)", "最大延迟 (ms)"), Kind: components.FieldText, Value: strconv.Itoa(p.MaxLatencyMS)},
		{Key: "dedup_exit_ip", Label: m.tr("Dedup Exit IP", "出口 IP 去重"), Kind: components.FieldToggle, BoolValue: p.DedupExitIP},
		{Key: "auth_mode", Label: m.tr("Auth Mode", "认证方式"), Kind: components.FieldSelect, Value: nonEmpty(p.AuthMode, "none"), Options: []components.SelectOption{
			{Label: "none", Value: "none"},
			{Label: "shared", Value: "shared"},
			{Label: "random", Value: "random"},
		}},
		{Key: "auth_user", Label: m.tr("Auth Username", "认证用户名"), Kind: components.FieldText, Value: p.AuthUsername},
		{Key: "auth_pass", Label: m.tr("Auth Password", "认证密码"), Kind: components.FieldText, Value: p.AuthPassword},
		{Key: "sync_mode", Label: m.tr("Sync Mode", "同步策略"), Kind: components.FieldSelect, Value: nonEmpty(p.SyncMode, "dynamic"), Options: []components.SelectOption{
			{Label: "dynamic", Value: "dynamic"},
			{Label: "snapshot", Value: "snapshot"},
		}},
		{Key: "enabled", Label: m.tr("Enabled", "启用"), Kind: components.FieldToggle, BoolValue: p.Enabled},
	}
	fm := m.newFormModal("pool.edit", m.trf("Edit Pool #%d (%s)", "编辑代理池 #%d (%s)", p.ID, p.Kind), m.tr("Update pool parameters and reconcile listeners", "修改代理池参数并自动重算监听端口"), fields)
	fm.Payload = p
	m.formModal = fm
}

func (m *AppModel) openEditBindingModal(b model.PortBinding) {
	fields := []*components.FormField{
		{Key: "port", Label: m.tr("Port", "端口"), Kind: components.FieldText, Value: strconv.Itoa(b.Port), Required: true},
		{Key: "protocol", Label: m.tr("Protocol", "协议"), Kind: components.FieldSelect, Value: nonEmpty(b.Protocol, "mixed"), Options: []components.SelectOption{
			{Label: "mixed", Value: "mixed"},
			{Label: "socks", Value: "socks"},
			{Label: "http", Value: "http"},
		}},
		{Key: "listen", Label: m.tr("Listen Addr", "监听地址"), Kind: components.FieldText, Value: b.Listen, Required: true},
		{Key: "username", Label: m.tr("Username", "用户名"), Kind: components.FieldText, Value: b.Username},
		{Key: "password", Label: m.tr("Password", "密码"), Kind: components.FieldText, Value: b.Password},
		{Key: "enabled", Label: m.tr("Enabled", "启用"), Kind: components.FieldToggle, BoolValue: b.Enabled},
	}
	fm := m.newFormModal(
		"binding.edit",
		m.trf("Edit Port Binding #%d (:%d)", "编辑端口绑定 #%d (:%d)", b.ID, b.Port),
		m.trf("Pool: %s | Target: %s", "代理池: %s | 目标: %s", b.PoolName, nonEmpty(b.TargetName, b.TargetRef)),
		fields,
	)
	fm.Payload = b.ID
	m.formModal = fm
}

func (m *AppModel) openVisualExportModal() {
	poolOpts := []components.SelectOption{{Label: m.tr("All Pools", "全部代理池"), Value: "0"}}
	for _, p := range m.pools {
		poolOpts = append(poolOpts, components.SelectOption{
			Label: fmt.Sprintf("#%d %s (%d)", p.ID, p.Name, p.BindingCount),
			Value: strconv.FormatInt(p.ID, 10),
		})
	}
	grpOpts := []components.SelectOption{{Label: m.tr("All Groups", "全部分组"), Value: "0"}}
	for _, g := range m.groups {
		grpOpts = append(grpOpts, components.SelectOption{
			Label: fmt.Sprintf("#%d %s", g.ID, g.Name),
			Value: strconv.FormatInt(g.ID, 10),
		})
	}

	defaultPath := "proxies.csv"
	if m.opts.DataDir != "" {
		defaultPath = filepath.Join(m.opts.DataDir, "proxies.csv")
	}

	fields := []*components.FormField{
		{Key: "format", Label: m.tr("Format", "导出格式"), Kind: components.FieldSelect, Value: "csv", Options: []components.SelectOption{
			{Label: m.tr("csv (Excel / Scrapers / Browsers)", "csv (Excel / 爬虫 / 指纹浏览器)"), Value: "csv"},
			{Label: m.tr("json (Structured JSON document)", "json (结构化 JSON 文档)"), Value: "json"},
			{Label: m.tr("txt (Plain proxy URL / host:port list)", "txt (纯文本代理 URL / host:port 列表)"), Value: "txt"},
			{Label: m.tr("env (Shell environment variables)", "env (Shell 环境变量脚本)"), Value: "env"},
		}},
		{Key: "template", Label: m.tr("Template", "导出模板"), Kind: components.FieldSelect, Value: "standard", Options: []components.SelectOption{
			{Label: m.tr("standard (CSV full / JSON)", "standard (标准完整字段)"), Value: "standard"},
			{Label: m.tr("simple (CSV compact for browsers)", "simple (指纹浏览器精简 CSV)"), Value: "simple"},
			{Label: m.tr("url (TXT scheme://user:pass@host:port)", "url (TXT 完整代理 URL)"), Value: "url"},
			{Label: m.tr("hostport (TXT host:port[:user:pass])", "hostport (TXT host:port[:user:pass])"), Value: "hostport"},
			{Label: m.tr("pwsh (Env PowerShell)", "pwsh (PowerShell 环境变量)"), Value: "pwsh"},
			{Label: m.tr("bash (Env Bash/Zsh)", "bash (Bash/Zsh 环境变量)"), Value: "bash"},
			{Label: m.tr("cmd (Env Windows CMD)", "cmd (Windows CMD 环境变量)"), Value: "cmd"},
			{Label: m.tr("dotenv (Env .env file)", "dotenv (.env 文件)"), Value: "dotenv"},
		}},
		{Key: "scheme", Label: m.tr("Scheme (TXT/Simple)", "协议前缀 (TXT/Simple)"), Kind: components.FieldSelect, Value: "socks5", Options: []components.SelectOption{
			{Label: "socks5", Value: "socks5"},
			{Label: "http", Value: "http"},
		}},
		{Key: "scope_pool_id", Label: m.tr("Scope Pool", "限定代理池"), Kind: components.FieldSelect, Value: "0", Options: poolOpts},
		{Key: "scope_group_id", Label: m.tr("Scope Group", "限定分组"), Kind: components.FieldSelect, Value: "0", Options: grpOpts},
		{Key: "alive_only", Label: m.tr("Alive Only", "仅导出存活"), Kind: components.FieldToggle, BoolValue: true},
		{Key: "utf8_bom", Label: m.tr("UTF-8 BOM (Excel)", "UTF-8 BOM (Excel兼容)"), Kind: components.FieldToggle, BoolValue: true},
		{Key: "export_host", Label: m.tr("Export Host", "导出主机地址"), Kind: components.FieldText, Value: m.settings.ExportHost, Placeholder: m.tr("optional e.g. 192.168.1.10 / host.docker.internal", "可选，如 192.168.1.10 或 host.docker.internal")},
		{Key: "file_path", Label: m.tr("Output File Path", "输出文件路径"), Kind: components.FieldText, Value: defaultPath, Required: true},
		{Key: "save_auto", Label: m.tr("Save Auto-Export", "保存为自动导出"), Kind: components.FieldToggle, BoolValue: false, Hint: m.tr("Auto-rewrite on updates", "变更时自动原子覆写")},
		{Key: "auto_name", Label: m.tr("Auto-Export Name", "自动导出名称"), Kind: components.FieldText, Value: "default-proxies", Placeholder: m.tr("used if Save Auto-Export is ON", "开启自动导出时使用")},
	}

	fm := m.newFormModal(
		"export.visual",
		m.tr("Visual Proxy Export", "可视化代理导出"),
		m.tr("Export local proxy pool to CSV / JSON / TXT / Env and optionally save as an Auto-Export sink", "将本地代理池导出为 CSV / JSON / TXT / Env，并可保存为自动导出目标"),
		fields,
	)
	fm.SubmitLabel = m.tr("Export Now (Ctrl+S)", "立即导出 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) openCopyBindingModal(b model.PortBinding) {
	host := exporter.ResolveHost(b.Listen, "", m.settings.ExportHost)
	scheme := "socks5"
	if strings.EqualFold(b.Protocol, "http") {
		scheme = "http"
	}
	proxyURL := exporter.ProxyURL(scheme, host, b.Port, b.Username, b.Password)
	m.choiceModal = m.newChoiceModal(
		"proxy.copy",
		m.trf("Copy Proxy Entry (:%d)", "复制代理信息 (:%d)", b.Port),
		proxyURL,
		[]components.ChoiceOption{
			{Key: "1", ID: "url", Label: m.tr("Proxy URL", "代理 URL"), Description: proxyURL},
			{Key: "2", ID: "curl", Label: m.tr("curl -x Command", "curl -x 命令"), Description: exporter.CurlCommand(b, m.settings.ExportHost)},
			{Key: "3", ID: "pwsh", Label: m.tr("PowerShell Env Vars", "PowerShell 环境变量"), Description: "$env:HTTP_PROXY / HTTPS_PROXY / ALL_PROXY"},
			{Key: "4", ID: "bash", Label: m.tr("Bash / Zsh Env Vars", "Bash / Zsh 环境变量"), Description: "export HTTP_PROXY / HTTPS_PROXY / ALL_PROXY"},
		},
		b,
	)
}

func (m *AppModel) copyBindingChoice(b model.PortBinding, choiceID string) tea.Cmd {
	host := exporter.ResolveHost(b.Listen, "", m.settings.ExportHost)
	proto := strings.ToLower(strings.TrimSpace(b.Protocol))
	httpURL := exporter.ProxyURL("http", host, b.Port, b.Username, b.Password)
	socksURL := exporter.ProxyURL("socks5", host, b.Port, b.Username, b.Password)
	primaryURL := socksURL
	if proto == "http" {
		primaryURL = httpURL
		socksURL = httpURL
	} else if proto == "socks" {
		httpURL = socksURL
	}

	var label, text string
	switch choiceID {
	case "url":
		label = m.tr("Proxy URL", "代理 URL")
		text = primaryURL
	case "curl":
		label = m.tr("curl command", "curl 命令")
		text = exporter.CurlCommand(b, m.settings.ExportHost)
	case "pwsh":
		label = m.tr("PowerShell env", "PowerShell 环境变量")
		text = fmt.Sprintf("$env:HTTP_PROXY = %q\n$env:HTTPS_PROXY = %q\n$env:ALL_PROXY = %q\n", httpURL, httpURL, socksURL)
	case "bash":
		label = m.tr("Bash env", "Bash 环境变量")
		text = fmt.Sprintf("export HTTP_PROXY=%q\nexport HTTPS_PROXY=%q\nexport ALL_PROXY=%q\n", httpURL, httpURL, socksURL)
	default:
		return nil
	}
	msg, ok := m.copyToClipboard(label, text)
	lvl := components.ToastSuccess
	if !ok {
		lvl = components.ToastWarn
	}
	return m.setToast(lvl, msg)
}

// --- Pool, Binding & Export Commands ---

func (m *AppModel) submitStartRegionalProxiesCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	ctx := m.ctx
	subID, err := fm.Int64("sub_scope", 0)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	startPort, err := fm.Int("start_port", m.nextFreePort(20000))
	if err != nil || startPort <= 0 {
		fm.ErrorMsg = m.tr("Start port must be a positive integer", "起始端口必须为正整数")
		return nil
	}
	maxPerRegion, err := fm.Int("max_per_region", 0)
	if err != nil || maxPerRegion < 0 {
		fm.ErrorMsg = m.tr("Max per region must be >= 0", "每地区最大节点数必须 >= 0")
		return nil
	}
	proto := nonEmpty(fm.String("protocol"), "mixed")
	mode := nonEmpty(fm.String("mode"), "gateway")
	req := model.RegionalLaunchRequest{
		SubscriptionID: subID,
		SyncFirst:      fm.Bool("sync_first"),
		Mode:           mode,
		Protocol:       proto,
		Listen:         nonEmpty(fm.String("listen"), "127.0.0.1"),
		StartPort:      startPort,
		IncludeGlobal:  fm.Bool("include_global"),
		AliveOnly:      fm.Bool("alive_only"),
		MaxPerRegion:   maxPerRegion,
		AuthMode:       nonEmpty(fm.String("auth_mode"), "none"),
		AuthUsername:   fm.String("auth_user"),
		AuthPassword:   fm.RawString("auth_pass"),
		SyncMode:       "dynamic",
		ExportCSVPath:  fm.String("export_csv"),
	}
	m.progress = components.ProgressState{
		Active: true,
		Label:  m.tr("Regional Proxies", "按地区启动代理"),
		Detail: mode + "/" + proto,
	}
	discErr := m.daemonDisconnectedErr()
	return func() tea.Msg {
		if c == nil {
			return regionalLaunchFinishedMsg{protocol: proto, err: discErr}
		}
		res, err := c.StartRegionalProxies(ctx, req)
		return regionalLaunchFinishedMsg{res: res, protocol: proto, err: err}
	}
}

func buildBatchPoolRequest(fm *components.FormModal) (model.ProxyPoolRequest, error) {
	srcID, err := fm.Int64("source_id", 0)
	if err != nil {
		return model.ProxyPoolRequest{}, err
	}
	startPort, err := fm.Int("start_port", 20000)
	if err != nil {
		return model.ProxyPoolRequest{}, err
	}
	maxCount, err := fm.Int("max_count", 0)
	if err != nil {
		return model.ProxyPoolRequest{}, err
	}
	maxLat, err := fm.Int("max_latency_ms", 0)
	if err != nil {
		return model.ProxyPoolRequest{}, err
	}
	en := true
	return model.ProxyPoolRequest{
		Name:         fm.String("name"),
		Kind:         "batch",
		SourceType:   fm.String("source_type"),
		SourceID:     srcID,
		ManualUIDs:   ParseCSVList(fm.String("manual_uids")),
		Protocol:     fm.String("protocol"),
		Listen:       fm.String("listen"),
		StartPort:    startPort,
		MaxCount:     maxCount,
		AliveOnly:    fm.Bool("alive_only"),
		MaxLatencyMS: maxLat,
		DedupExitIP:  fm.Bool("dedup_exit_ip"),
		AuthMode:     fm.String("auth_mode"),
		AuthUsername: fm.String("auth_user"),
		AuthPassword: fm.RawString("auth_pass"),
		SyncMode:     fm.String("sync_mode"),
		Enabled:      &en,
	}, nil
}

func (m *AppModel) previewBatchPoolCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	req, err := buildBatchPoolRequest(fm)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	fm.PreviewLoading = true
	fm.PreviewErr = ""
	formID := fm.ID
	discErr := m.daemonDisconnectedErr()
	return func() tea.Msg {
		if c == nil {
			return poolPreviewResultMsg{formID: formID, err: discErr}
		}
		res, err := c.PreviewPool(req)
		return poolPreviewResultMsg{formID: formID, res: res, err: err}
	}
}

func (m *AppModel) submitBatchPoolCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	req, err := buildBatchPoolRequest(fm)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Created batch pool #%d %q (%d bindings)", "已创建批量代理池 #%d %q（%d 个端口绑定）")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		p, err := c.CreatePool(req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(okFmt, p.ID, p.Name, p.BindingCount),
			reload:    reloadStatus | reloadPools | reloadBindings | reloadNodes | reloadGroups,
			closeForm: true,
		}
	}
}

func (m *AppModel) submitGroupGatewayCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	srcID, err := fm.Int64("source_id", 0)
	if err != nil || srcID <= 0 {
		fm.ErrorMsg = m.tr("Select a valid target group first", "请先选择一个有效的目标分组")
		return nil
	}
	port, err := fm.Int("fixed_port", m.nextFreePort(10808))
	if err != nil || port <= 0 {
		fm.ErrorMsg = m.tr("Enter a valid fixed port", "请输入有效的固定端口号")
		return nil
	}
	en := true
	req := model.ProxyPoolRequest{
		Name:         fm.String("name"),
		Kind:         "group_gateway",
		SourceType:   "group",
		SourceID:     srcID,
		Protocol:     fm.String("protocol"),
		Listen:       fm.String("listen"),
		FixedPort:    port,
		AuthMode:     fm.String("auth_mode"),
		AuthUsername: fm.String("auth_user"),
		AuthPassword: fm.RawString("auth_pass"),
		SyncMode:     "dynamic",
		Enabled:      &en,
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Created Group Gateway #%d %q on :%d", "已创建分组网关 #%d %q（监听 :%d）")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		p, err := c.CreatePool(req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(okFmt, p.ID, p.Name, port),
			reload:    reloadStatus | reloadPools | reloadBindings | reloadGroups,
			closeForm: true,
		}
	}
}

func (m *AppModel) submitPinPortCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	port, err := fm.Int("fixed_port", m.nextFreePort(10888))
	if err != nil || port <= 0 {
		fm.ErrorMsg = m.tr("Enter a valid fixed port", "请输入有效的固定端口号")
		return nil
	}
	en := true
	req := model.ProxyPoolRequest{
		Name:         fm.String("name"),
		Kind:         "pinned",
		SourceType:   "manual",
		NodeUID:      fm.String("node_uid"),
		Protocol:     fm.String("protocol"),
		Listen:       fm.String("listen"),
		FixedPort:    port,
		AuthMode:     fm.String("auth_mode"),
		AuthUsername: fm.String("auth_user"),
		AuthPassword: fm.RawString("auth_pass"),
		SyncMode:     "snapshot",
		Enabled:      &en,
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Pinned node to :%d (pool #%d %q)", "已固定节点到 :%d（代理池 #%d %q）")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		p, err := c.CreatePool(req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(okFmt, port, p.ID, p.Name),
			reload:    reloadStatus | reloadPools | reloadBindings | reloadNodes,
			closeForm: true,
		}
	}
}

func (m *AppModel) submitEditPoolCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	orig, ok := fm.Payload.(model.ProxyPool)
	if !ok {
		return nil
	}
	startPort, err := fm.Int("start_port", orig.StartPort)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	fixedPort, err := fm.Int("fixed_port", orig.FixedPort)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	maxCount, err := fm.Int("max_count", orig.MaxCount)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	maxLat, err := fm.Int("max_latency_ms", orig.MaxLatencyMS)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	en := fm.Bool("enabled")
	req := model.ProxyPoolRequest{
		Name:         fm.String("name"),
		Kind:         orig.Kind,
		SourceType:   orig.SourceType,
		SourceID:     orig.SourceID,
		NodeUID:      orig.NodeUID,
		ManualUIDs:   orig.ManualUIDs,
		Protocol:     fm.String("protocol"),
		Listen:       fm.String("listen"),
		StartPort:    startPort,
		FixedPort:    fixedPort,
		MaxCount:     maxCount,
		AliveOnly:    fm.Bool("alive_only"),
		MaxLatencyMS: maxLat,
		DedupExitIP:  fm.Bool("dedup_exit_ip"),
		AuthMode:     fm.String("auth_mode"),
		AuthUsername: fm.String("auth_user"),
		AuthPassword: fm.RawString("auth_pass"),
		SyncMode:     fm.String("sync_mode"),
		Enabled:      &en,
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Updated pool #%d %q", "已更新代理池 #%d %q")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		p, err := c.UpdatePool(orig.ID, req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(okFmt, p.ID, p.Name),
			reload:    reloadStatus | reloadPools | reloadBindings,
			closeForm: true,
		}
	}
}

func (m *AppModel) submitEditBindingCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	id, _ := fm.Payload.(int64)
	port, err := fm.Int("port", 0)
	if err != nil || port <= 0 {
		fm.ErrorMsg = m.tr("Port must be a positive integer", "端口必须为正整数")
		return nil
	}
	proto := fm.String("protocol")
	listen := fm.String("listen")
	user := fm.String("username")
	pass := fm.RawString("password")
	en := fm.Bool("enabled")
	req := model.PortBindingUpdateRequest{
		Port:     &port,
		Protocol: &proto,
		Listen:   &listen,
		Username: &user,
		Password: &pass,
		Enabled:  &en,
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Updated port binding #%d -> %s:%d", "已更新端口绑定 #%d -> %s:%d")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		b, err := c.UpdateBinding(id, req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(okFmt, b.ID, b.Listen, b.Port),
			reload:    reloadStatus | reloadBindings | reloadPools,
			closeForm: true,
		}
	}
}

func (m *AppModel) rebuildPoolCmd(id int64, name string) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Rebuilt pool %q -> %d binding(s)", "已重建代理池 %q -> %d 个端口绑定")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		bindings, err := c.RebuildPool(id)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  fmt.Sprintf(okFmt, name, len(bindings)),
			reload: reloadStatus | reloadPools | reloadBindings | reloadNodes,
		}
	}
}

func (m *AppModel) deletePoolCmd(id int64) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.trf("Deleted proxy pool #%d", "已删除代理池 #%d", id)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.DeletePool(id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadPools | reloadBindings | reloadNodes | reloadGroups,
		}
	}
}

func (m *AppModel) deleteBindingCmd(id int64) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.trf("Deleted port binding #%d", "已删除端口绑定 #%d", id)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.DeleteBinding(id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadBindings | reloadPools | reloadNodes,
		}
	}
}

func (m *AppModel) submitVisualExportCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	poolID, _ := fm.Int64("scope_pool_id", 0)
	grpID, _ := fm.Int64("scope_group_id", 0)
	req := model.ExportRequest{
		Format:       fm.String("format"),
		Template:     fm.String("template"),
		Scheme:       fm.String("scheme"),
		ScopePoolID:  poolID,
		ScopeGroupID: grpID,
		AliveOnly:    fm.Bool("alive_only"),
		UTF8BOM:      fm.Bool("utf8_bom"),
		ExportHost:   fm.String("export_host"),
		FilePath:     fm.String("file_path"),
	}
	saveAuto := fm.Bool("save_auto")
	autoName := nonEmpty(fm.String("auto_name"), filepath.Base(req.FilePath))
	discErr := m.daemonDisconnectedErr()
	autoErrFmt := m.tr("exported %d rows, but failed saving Auto-Export target: %w", "已导出 %d 条记录，但保存自动导出目标失败: %w")

	return func() tea.Msg {
		if c == nil {
			return exportFinishedMsg{err: discErr}
		}
		resp, err := c.Export(req)
		if err != nil {
			return exportFinishedMsg{err: err}
		}
		savedAuto := false
		if saveAuto {
			target := model.ExportTarget{
				Name:         autoName,
				FilePath:     req.FilePath,
				Format:       req.Format,
				Template:     req.Template,
				Scheme:       req.Scheme,
				ScopePoolID:  req.ScopePoolID,
				ScopeGroupID: req.ScopeGroupID,
				AliveOnly:    req.AliveOnly,
				UTF8BOM:      req.UTF8BOM,
				AutoSync:     true,
			}
			if _, err := c.CreateExportTarget(target); err != nil {
				return exportFinishedMsg{resp: resp, err: fmt.Errorf(autoErrFmt, resp.RowCount, err)}
			}
			savedAuto = true
		}
		return exportFinishedMsg{resp: resp, savedAutoTarget: savedAuto}
	}
}

func formatBindingVerifyCell(b model.PortBinding) string {
	if b.AutoDisabled {
		return styleWarn.Render(PadRight("PAUS", 4))
	}
	if b.VerifyStatus == "error" && b.ConsecutiveFailures > 0 {
		return styleErr.Render(PadRight(fmt.Sprintf("E%d", b.ConsecutiveFailures), 4))
	}
	return FormatVerifyStatus(b.VerifyStatus, 4)
}
