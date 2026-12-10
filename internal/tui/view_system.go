package tui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"sub2proxy/internal/model"
	"sub2proxy/internal/tui/components"
)

type settingRow struct {
	key   string
	label string
	value string
	hint  string
}

func (m *AppModel) languageDisplayValue() string {
	if m.isZH() {
		return "zh (中文)"
	}
	return "en (English)"
}

func (m *AppModel) settingsRows() []settingRow {
	s := m.settings
	return []settingRow{
		{
			key:   "language",
			label: m.tr("Language", "界面语言"),
			value: m.languageDisplayValue(),
			hint:  m.tr("en / zh — Enter or Space to toggle", "en / zh — 按 Enter 或 Space 立即切换"),
		},
		m.updateSettingRow(),
		{key: "engine_mode", label: m.tr("Engine Mode", "核心模式"), value: nonEmpty(s.EngineMode, "embedded"), hint: m.tr("embedded / external", "embedded (内置) / external (外部)")},
		{key: "external_singbox_bin", label: m.tr("External sing-box Bin", "外部 sing-box 路径"), value: nonEmpty(s.ExternalSingboxBin, m.tr("(unused)", "(未使用)")), hint: m.tr("Path for external mode", "仅 external 模式使用")},
		{key: "log_level", label: m.tr("Log Level", "日志级别"), value: nonEmpty(s.LogLevel, "info"), hint: "debug / info / warn / error"},
		{key: "default_listen", label: m.tr("Default Listen", "默认监听地址"), value: nonEmpty(s.DefaultListen, "127.0.0.1"), hint: m.tr("127.0.0.1 or 0.0.0.0 (auth recommended)", "127.0.0.1 或 0.0.0.0（建议开启认证）")},
		{key: "export_host", label: m.tr("Export Host", "导出主机地址"), value: nonEmpty(s.ExportHost, m.tr("(auto from listen)", "(跟随监听地址)")), hint: m.tr("Host written into CSV/JSON exports", "写入 CSV/JSON 导出文件的主机")},
		{key: "default_protocol", label: m.tr("Default Protocol", "默认代理协议"), value: nonEmpty(s.DefaultProtocol, "mixed"), hint: "mixed / socks / http / dual"},
		{key: "default_auth_mode", label: m.tr("Default Auth Mode", "默认认证方式"), value: nonEmpty(s.DefaultAuthMode, "none"), hint: "none / shared / random"},
		{key: "default_auth_username", label: m.tr("Default Auth User", "默认认证用户名"), value: nonEmpty(s.DefaultAuthUsername, m.tr("(empty)", "(空)")), hint: m.tr("Used for shared auth", "shared 认证时使用")},
		{key: "default_auth_password", label: m.tr("Default Auth Pass", "默认认证密码"), value: m.maskOrEmpty(s.DefaultAuthPassword), hint: m.tr("Used for shared auth", "shared 认证时使用")},
		{key: "probe_test_url", label: m.tr("Probe Test URL", "测速目标 URL"), value: s.ProbeTestURL, hint: m.tr("Primary delay/health URL", "主测速与健康检查目标地址")},
		{key: "probe_fallback_urls", label: m.tr("Probe Fallback URLs", "测活备用 URL"), value: Truncate(nonEmpty(s.ProbeFallbackURLs, m.tr("(none)", "(无)")), 32), hint: m.tr("Comma-separated fallback URLs", "逗号分隔，任一通过即判定存活")},
		{key: "probe_timeout_ms", label: m.tr("Probe Timeout (ms)", "测速超时 (ms)"), value: strconv.Itoa(s.ProbeTimeoutMS), hint: m.tr("Per-node probe timeout", "单节点探测超时毫秒数")},
		{key: "probe_concurrency", label: m.tr("Probe Concurrency", "测速并发数"), value: strconv.Itoa(s.ProbeConcurrency), hint: m.tr("Concurrent probe workers", "并发探测协程数")},
		{key: "exit_ip_url", label: m.tr("Exit IP Geo URL", "出口 IP 归属 API"), value: s.ExitIPURL, hint: m.tr("Exit IP / Country / ASN API", "探测出口 IP / 国家 / ASN 接口")},
		{key: "health_check_interval_sec", label: m.tr("Health Watchdog (s)", "健康巡检周期 (秒)"), value: strconv.Itoa(s.HealthCheckIntervalSec), hint: m.tr("0 = disabled (e.g. 180)", "0 = 关闭自动巡检（建议 180）")},
		{key: "auto_disable_dead_ports", label: m.tr("Auto-Close Dead Ports", "失效自动关闭端口"), value: m.fmtBoolOnOff(s.AutoDisableDeadPorts), hint: m.tr("Close port after consecutive fails", "连续失败达阈值后自动关闭并写日志")},
		{key: "dead_port_fail_threshold", label: m.tr("Dead Fail Threshold", "连续失败关闭阈值"), value: strconv.Itoa(s.DeadPortFailThreshold), hint: m.tr("Consecutive fails before closing", "防误判：连续失败 N 次才关闭端口")},
		{key: "auto_recover_ports", label: m.tr("Auto-Recover Ports", "恢复自动重开端口"), value: m.fmtBoolOnOff(s.AutoRecoverPorts), hint: m.tr("Reopen auto-closed port if alive", "失效节点恢复后自动在原端口重开")},
		{key: "feed_api_enabled", label: m.tr("HTTP Feed API", "本地 HTTP Feed 接口"), value: m.fmtBoolOnOff(s.FeedAPIEnabled), hint: m.tr("Read-only /proxies.csv / .json", "只读 /proxies.csv / .json")},
		{key: "feed_api_listen", label: m.tr("Feed API Listen", "Feed 接口监听"), value: nonEmpty(s.FeedAPIListen, "127.0.0.1:38470"), hint: m.tr("Loopback bind address", "本地回环监听地址")},
		{key: "tui_quit_behavior", label: m.tr("TUI Quit Behavior", "TUI 退出行为"), value: nonEmpty(s.TUIQuitBehavior, "ask"), hint: m.tr("ask / detach / stop", "ask (询问) / detach (分离) / stop (停止)")},
		{key: "bypass_lan", label: m.tr("Bypass LAN", "绕过局域网直连"), value: m.fmtBoolOnOff(s.BypassLAN), hint: m.tr("Direct route for private IPs", "私网地址直连不走代理")},
		{
			key:   "builtin_junk_filter",
			label: m.tr("Built-in Junk Filter", "内置垃圾节点过滤"),
			value: m.fmtBoolOnOff(s.BuiltinJunkFilter),
			hint:  m.tr("Filter quota/expiry/ad nodes automatically", "自动过滤剩余流量/到期/官网/公告等节点"),
		},
		{
			key:   "builtin_junk_regex",
			label: m.tr("Built-in Junk Regex", "内置垃圾过滤正则"),
			value: Truncate(nonEmpty(s.BuiltinJunkRegex, m.tr("(default)", "(默认)")), 24),
			hint:  m.tr("Regex matched against node names", "按节点名称匹配的内置过滤正则"),
		},
		{
			key:   "auto_group_on_sync",
			label: m.tr("Auto-Group on Sync", "同步自动按地区分组"),
			value: m.fmtBoolOnOff(s.AutoGroupOnSync),
			hint:  m.tr("Create regional groups after subscription sync", "订阅同步或导入后自动按地区建组"),
		},
	}
}

func (m *AppModel) maskOrEmpty(s string) string {
	if s == "" {
		return m.tr("(empty)", "(空)")
	}
	return "******"
}

func (m *AppModel) fmtBoolOnOff(v bool) string {
	if v {
		return m.tr("ON", "开启")
	}
	return m.tr("OFF", "关闭")
}

func (m *AppModel) handleLogSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.logSearchActive = false
		m.logSearchInput = m.logKeyword
		return m, nil
	case tea.KeyEnter:
		m.logSearchActive = false
		m.logKeyword = strings.TrimSpace(m.logSearchInput)
		return m, m.loadLogsCmd()
	case tea.KeyBackspace:
		runes := []rune(m.logSearchInput)
		if len(runes) > 0 {
			m.logSearchInput = string(runes[:len(runes)-1])
		}
		return m, nil
	case tea.KeyCtrlU:
		m.logSearchInput = ""
		m.logKeyword = ""
		return m, m.loadLogsCmd()
	case tea.KeySpace:
		m.logSearchInput += " "
		return m, nil
	case tea.KeyRunes:
		m.logSearchInput += string(msg.Runes)
		return m, nil
	}
	return m, nil
}

func (m *AppModel) handleLogsSubViewKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.logScroll > 0 {
			m.logScroll--
			m.logPaused = true
		}
	case "down", "j":
		if m.logScroll < len(m.logs)-1 {
			m.logScroll++
		}
	case "pgup":
		m.logScroll = max(0, m.logScroll-10)
		m.logPaused = true
	case "pgdown":
		m.logScroll = ClampCursor(m.logScroll+10, len(m.logs))
	case "G", "end":
		m.logScroll = max(0, len(m.logs)-1)
		m.logPaused = false
	case "l":
		levels := []string{"", "debug", "info", "warn", "error"}
		next := levels[0]
		for i, lv := range levels {
			if lv == m.logLevelFilter {
				next = levels[(i+1)%len(levels)]
				break
			}
		}
		m.logLevelFilter = next
		label := nonEmpty(next, m.tr("all", "全部"))
		return m, tea.Batch(
			m.loadLogsCmd(),
			m.setToast(components.ToastInfo, m.tr("Log level filter: ", "日志级别过滤: ")+label),
		)
	case "/":
		m.logSearchActive = true
		m.logSearchInput = m.logKeyword
	case " ":
		m.logPaused = !m.logPaused
		if !m.logPaused {
			m.logScroll = max(0, len(m.logs)-1)
		}
	case "C":
		return m, m.clearLogsCmd()
	case "r":
		return m, m.loadLogsCmd()
	}
	return m, nil
}

func (m *AppModel) handleConnsSubViewKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if msg.String() == "k" {
			// Spec: `k` closes selected connection in Connections sub-view!
			if len(m.conns) > 0 && m.connCursor >= 0 && m.connCursor < len(m.conns) {
				return m, m.closeConnCmd(m.conns[m.connCursor].ID)
			}
			return m, m.setToast(components.ToastWarn, m.tr("No active connection selected", "未选中任何活跃连接"))
		}
		if m.connCursor > 0 {
			m.connCursor--
		}
	case "down", "j":
		if m.connCursor < len(m.conns)-1 {
			m.connCursor++
		}
	case "K":
		return m, m.closeAllConnsCmd()
	case "r":
		return m, m.loadConnsCmd()
	}
	return m, nil
}

func (m *AppModel) handleSettingsSubViewKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	rows := m.settingsRows()
	switch msg.String() {
	case "w", "h", "l", "left", "right":
		m.settingsFocusPane = 1 - m.settingsFocusPane
	case "up", "k":
		if m.settingsFocusPane == 0 {
			if m.settingCursor > 0 {
				m.settingCursor--
			}
		} else {
			if m.exportTargetCursor > 0 {
				m.exportTargetCursor--
			}
		}
	case "down", "j":
		if m.settingsFocusPane == 0 {
			if m.settingCursor < len(rows)-1 {
				m.settingCursor++
			}
		} else {
			if m.exportTargetCursor < len(m.exportTargets)-1 {
				m.exportTargetCursor++
			}
		}
	case "e":
		m.openSettingsFormModal()
	case "u":
		return m, m.updateCmd(model.UpdateRequest{Action: model.UpdateCheck})
	case "U":
		m.confirmModal = m.newConfirmModal(
			"update.install",
			m.tr("Install the latest stable sub2proxy?", "安装最新稳定版 sub2proxy？"),
			m.tr("The background daemon may restart and briefly interrupt existing proxy connections.", "后台守护进程可能重启，现有代理连接会短暂中断。"),
			true,
			nil,
		)
	case "enter", " ":
		if m.settingsFocusPane == 0 {
			if m.settingCursor >= 0 && m.settingCursor < len(rows) {
				return m.quickEditSetting(rows[m.settingCursor].key)
			}
		} else if len(m.exportTargets) > 0 && m.exportTargetCursor < len(m.exportTargets) {
			t := m.exportTargets[m.exportTargetCursor]
			return m, m.runExportTargetCmd(t.ID, t.Name)
		}
	case "a":
		m.openAddExportTargetModal()
	case "X":
		if len(m.exportTargets) > 0 && m.exportTargetCursor < len(m.exportTargets) {
			t := m.exportTargets[m.exportTargetCursor]
			return m, m.runExportTargetCmd(t.ID, t.Name)
		}
		return m, m.setToast(components.ToastWarn, m.tr("No auto-export target selected", "未选中自动导出目标"))
	case "d":
		if m.settingsFocusPane == 1 && len(m.exportTargets) > 0 && m.exportTargetCursor < len(m.exportTargets) {
			t := m.exportTargets[m.exportTargetCursor]
			m.confirmModal = m.newConfirmModal(
				"export_target.delete",
				m.tr("Delete Auto-Export Target?", "删除自动导出目标？"),
				m.trf("Remove auto-export target #%d %q (%s)?", "确认移除自动导出目标 #%d %q (%s)？", t.ID, t.Name, t.FilePath),
				true,
				t.ID,
			)
		}
	case "r":
		return m, m.reloadCoreCmd()
	case "B":
		m.openBackupModal()
	case "S":
		m.confirmModal = m.newConfirmModal(
			"daemon.stop",
			m.tr("Stop sub2proxy Daemon?", "停止 sub2proxy 守护进程？"),
			m.tr("Shut down the background daemon, sing-box core, and all local proxy listeners?", "确认关闭后台守护进程、sing-box 核心及所有本地代理端口？"),
			true,
			nil,
		)
	}
	return m, nil
}

func (m *AppModel) renderLogsSubView(w, h int) string {
	var bar string
	if m.logSearchActive {
		bar = styleCyan.Render(m.tr("Log Filter (/): ", "日志搜索 (/): ")) + m.logSearchInput + "█" + styleMuted.Render(m.tr("  (Enter apply, Esc cancel)", "  (Enter 应用, Esc 取消)"))
	} else {
		lv := nonEmpty(m.logLevelFilter, m.tr("all", "全部"))
		kw := nonEmpty(m.logKeyword, "-")
		scrollState := m.tr("LIVE", "实时滚动")
		if m.logPaused {
			scrollState = m.tr("PAUSED", "已暂停")
		}
		bar = m.trf(
			"Level: %s ([l])  │  Keyword: %s ([/])  │  Auto-scroll: %s ([Space])  │  [C] Clear",
			"级别: %s ([l])  │  关键字: %s ([/])  │  自动滚动: %s ([Space])  │  [C] 清空",
			lv, kw, scrollState,
		)
	}
	lines := []string{styleFilterBar.Width(w).MaxWidth(w).Render(Truncate(bar, w-2))}

	listH := h - 1
	if listH < 3 {
		listH = 3
	}
	if len(m.logs) == 0 {
		lines = append(lines, "", styleMuted.Render(m.tr("  No runtime log entries yet.", "  暂无运行日志。")))
		return strings.Join(lines, "\n")
	}

	m.logScroll = ClampCursor(m.logScroll, len(m.logs))
	start, end := WindowRange(m.logScroll, len(m.logs), listH)
	msgW := w - 28
	if msgW < 16 {
		msgW = 16
	}
	for i := start; i < end; i++ {
		e := m.logs[i]
		ts := FormatTimeShort(e.Time)
		lv := strings.ToUpper(nonEmpty(e.Level, "INFO"))
		lvStyled := styleHeaderDim.Render(PadRight(lv, 5))
		switch strings.ToLower(e.Level) {
		case "error":
			lvStyled = styleErr.Render(PadRight(lv, 5))
		case "warn":
			lvStyled = styleWarn.Render(PadRight(lv, 5))
		case "info":
			lvStyled = styleCyan.Render(PadRight(lv, 5))
		}
		mod := nonEmpty(e.Module, e.Source)
		row := styleMuted.Render(PadRight(ts, 8)) + " " + lvStyled + " " +
			styleIndigo.Render(PadRight(mod, 10)) + " " + Truncate(e.Message, msgW)
		lines = append(lines, row)
	}
	return strings.Join(lines, "\n")
}

func (m *AppModel) renderConnsSubView(w, h int) string {
	fixed := 2 + 12 + 12 + 14 + 14 + 16
	rem := w - fixed
	if rem < 20 {
		rem = 20
	}
	dstW := rem * 55 / 100
	chainW := rem - dstW
	if dstW < 10 {
		dstW = 10
	}
	if chainW < 10 {
		chainW = 10
	}

	hdr := strings.Join([]string{
		"  ",
		PadRight(m.tr("Inbound", "入站"), 12),
		PadRight(m.tr("Network", "网络"), 7),
		PadRight(m.tr("Source", "来源"), 14),
		PadRight(m.tr("Destination", "目标"), dstW),
		PadRight(m.tr("Chains", "链路"), chainW),
		PadLeft(m.tr("↑Up", "↑上传"), 8),
		PadLeft(m.tr("↓Down", "↓下载"), 8),
	}, " ")
	lines := []string{styleTableHeader.Width(w).MaxWidth(w).Render(hdr)}

	listH := h - 1
	if listH < 3 {
		listH = 3
	}
	if len(m.conns) == 0 {
		lines = append(lines, "", styleMuted.Render(m.tr("  No active proxy connections (press [r] to refresh).", "  暂无活跃代理连接（按 [r] 刷新）。")))
		return strings.Join(lines, "\n")
	}

	start, end := WindowRange(m.connCursor, len(m.conns), listH)
	for i := start; i < end; i++ {
		c := m.conns[i]
		chains := strings.Join(c.Chains, " -> ")
		row := strings.Join([]string{
			"  ",
			PadRight(c.Inbound, 12),
			PadRight(c.Network, 7),
			PadRight(c.Source, 14),
			PadRight(c.Destination, dstW),
			PadRight(chains, chainW),
			PadLeft(FormatBytes(c.Upload), 8),
			PadLeft(FormatBytes(c.Download), 8),
		}, " ")
		if i == m.connCursor {
			row = "▸ " + row[2:]
			lines = append(lines, styleRowSelected.Width(w).MaxWidth(w).Render(row))
		} else {
			lines = append(lines, styleRowNormal.Width(w).MaxWidth(w).Render(row))
		}
	}
	return strings.Join(lines, "\n")
}

func (m *AppModel) renderSettingsSubView(w, h int) string {
	// Split vertically: Top = Settings list (~58%), Bottom = Auto-Export Targets & Daemon Actions
	topH := h * 58 / 100
	if topH < 6 {
		topH = 6
	}
	botH := h - topH
	if botH < 5 {
		botH = 5
	}

	// --- Top: Settings ---
	sFocused := m.settingsFocusPane == 0
	sTitle := m.tr(" Settings [e] Edit  [Enter] Quick Edit  [u] Check Update  [U] Install ", " 设置 [e] 完整表单  [Enter] 快捷修改  [u] 检查更新  [U] 安装 ")
	if sFocused {
		sTitle = styleCyan.Render("▸" + sTitle + m.tr("[FOCUSED]", "[当前焦点]"))
	} else {
		sTitle = styleMuted.Render(" " + sTitle)
	}

	innerW := w - 2
	if innerW < 40 {
		innerW = 40
	}
	rows := m.settingsRows()
	m.settingCursor = ClampCursor(m.settingCursor, len(rows))
	sListH := topH - 3
	if sListH < 2 {
		sListH = 2
	}
	start, end := WindowRange(m.settingCursor, len(rows), sListH)

	lblW := 24
	valW := 26
	hintW := innerW - lblW - valW - 6
	if hintW < 8 {
		valW = max(14, innerW-lblW-14)
		hintW = max(0, innerW-lblW-valW-6)
	}

	sLines := []string{sTitle}
	for i := start; i < end; i++ {
		r := rows[i]
		sel := sFocused && i == m.settingCursor
		prefix := "  "
		if sel {
			prefix = "▸ "
		}
		line := prefix + PadRight(r.label, lblW) + " " + PadRight(r.value, valW)
		if hintW > 4 {
			line += " " + PadRight(r.hint, hintW)
		}
		if sel {
			sLines = append(sLines, styleRowSelected.Width(innerW).MaxWidth(innerW).Render(line))
		} else {
			styledLine := prefix + styleHeaderDim.Render(PadRight(r.label, lblW)) + " " +
				styleHeaderValue.Render(PadRight(r.value, valW))
			if hintW > 4 {
				styledLine += " " + styleMuted.Render(PadRight(r.hint, hintW))
			}
			sLines = append(sLines, styledLine)
		}
	}
	sBox := stylePanelBorder
	if sFocused {
		sBox = stylePanelFocused
	}
	topPane := sBox.Width(w - 2).Height(topH - 2).MaxHeight(topH).Render(strings.Join(sLines, "\n"))

	// --- Bottom: Auto-Export Targets & Daemon Controls ---
	eFocused := m.settingsFocusPane == 1
	eTitle := m.trf(
		" Auto-Export Targets (%d)  [a]Add  [X]Run Now  [d]Delete  │  Daemon: [r]Reload  [B]Backup DB  [S]Stop ",
		" 自动导出目标 (%d)  [a]添加  [X]立即执行  [d]删除  │  守护进程: [r]重载  [B]备份库  [S]停止 ",
		len(m.exportTargets),
	)
	if eFocused {
		eTitle = styleCyan.Render("▸" + eTitle)
	} else {
		eTitle = styleMuted.Render(" " + eTitle)
	}

	eLines := []string{eTitle}
	eListH := botH - 3
	if eListH < 1 {
		eListH = 1
	}
	if len(m.exportTargets) == 0 {
		eLines = append(eLines, styleMuted.Render(m.tr("  No auto-export targets configured. Press [a] to add one (auto-rewrites CSV/JSON/TXT on updates).", "  尚未配置自动导出目标。按 [a] 添加（代理池或探测变更时自动原子覆写 CSV/JSON/TXT）。")))
	} else {
		eStart, eEnd := WindowRange(m.exportTargetCursor, len(m.exportTargets), eListH)
		pathW := max(14, innerW-48)
		for i := eStart; i < eEnd; i++ {
			t := m.exportTargets[i]
			sel := eFocused && i == m.exportTargetCursor
			prefix := "  "
			if sel {
				prefix = "▸ "
			}
			row := fmt.Sprintf("%s#%d %s [%s/%s] %s  %s:%d  %s:%s",
				prefix, t.ID, PadRight(t.Name, 12), t.Format, t.Template,
				PadRight(t.FilePath, pathW),
				m.tr("rows", "条数"), t.LastRowCount,
				m.tr("last", "上次"), FormatTimeShort(t.LastExportedAt))
			if sel {
				eLines = append(eLines, styleRowSelected.Width(innerW).MaxWidth(innerW).Render(row))
			} else {
				eLines = append(eLines, styleRowNormal.Width(innerW).MaxWidth(innerW).Render(row))
			}
		}
	}
	eBox := stylePanelBorder
	if eFocused {
		eBox = stylePanelFocused
	}
	botPane := eBox.Width(w - 2).Height(botH - 2).MaxHeight(botH).Render(strings.Join(eLines, "\n"))

	return topPane + "\n" + botPane
}

// --- Settings, Auto-Export & Daemon Modals / Commands ---

func (m *AppModel) toggleLanguageCmd() tea.Cmd {
	s := m.settings
	if m.isZH() {
		s.Language = "en"
	} else {
		s.Language = "zh"
	}
	// Apply immediately so the whole TUI switches language right away.
	m.settings.Language = s.Language
	c := m.client
	discErr := m.daemonDisconnectedErr()
	toast := "Language switched to English"
	if s.Language == "zh" {
		toast = "界面语言已切换为中文"
	}
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		saved, err := c.SaveSettings(s)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:           toast,
			reload:          reloadSettings,
			updatedSettings: &saved,
		}
	}
}

func (m *AppModel) quickEditSetting(key string) (tea.Model, tea.Cmd) {
	s := m.settings
	switch key {
	case "language":
		return m, m.toggleLanguageCmd()
	case "update_mode":
		m.openUpdateModeModal()
		return m, nil
	case "feed_api_enabled":
		s.FeedAPIEnabled = !s.FeedAPIEnabled
		return m, m.saveSettingsCmd(s, false)
	case "bypass_lan":
		s.BypassLAN = !s.BypassLAN
		return m, m.saveSettingsCmd(s, false)
	case "builtin_junk_filter":
		s.BuiltinJunkFilter = !s.BuiltinJunkFilter
		return m, m.saveSettingsCmd(s, false)
	case "auto_group_on_sync":
		s.AutoGroupOnSync = !s.AutoGroupOnSync
		return m, m.saveSettingsCmd(s, false)
	case "auto_disable_dead_ports":
		s.AutoDisableDeadPorts = !s.AutoDisableDeadPorts
		return m, m.saveSettingsCmd(s, false)
	case "auto_recover_ports":
		s.AutoRecoverPorts = !s.AutoRecoverPorts
		return m, m.saveSettingsCmd(s, false)
	case "engine_mode":
		if s.EngineMode == "external" {
			s.EngineMode = "embedded"
		} else {
			s.EngineMode = "external"
		}
		return m, m.saveSettingsCmd(s, false)
	case "log_level":
		order := []string{"debug", "info", "warn", "error"}
		s.LogLevel = nextInCycle(s.LogLevel, order)
		return m, m.saveSettingsCmd(s, false)
	case "default_protocol":
		order := []string{"mixed", "socks", "http", "dual"}
		s.DefaultProtocol = nextInCycle(s.DefaultProtocol, order)
		return m, m.saveSettingsCmd(s, false)
	case "default_auth_mode":
		order := []string{"none", "shared", "random"}
		s.DefaultAuthMode = nextInCycle(s.DefaultAuthMode, order)
		return m, m.saveSettingsCmd(s, false)
	case "tui_quit_behavior":
		order := []string{"ask", "detach", "stop"}
		s.TUIQuitBehavior = nextInCycle(s.TUIQuitBehavior, order)
		return m, m.saveSettingsCmd(s, false)
	default:
		// Open single-field edit modal for text/numeric setting
		curVal := ""
		label := key
		for _, r := range m.settingsRows() {
			if r.key == key {
				label = r.label
				break
			}
		}
		switch key {
		case "external_singbox_bin":
			curVal = s.ExternalSingboxBin
		case "default_listen":
			curVal = s.DefaultListen
		case "export_host":
			curVal = s.ExportHost
		case "default_auth_username":
			curVal = s.DefaultAuthUsername
		case "default_auth_password":
			curVal = s.DefaultAuthPassword
		case "probe_test_url":
			curVal = s.ProbeTestURL
		case "probe_fallback_urls":
			curVal = s.ProbeFallbackURLs
		case "probe_timeout_ms":
			curVal = strconv.Itoa(s.ProbeTimeoutMS)
		case "probe_concurrency":
			curVal = strconv.Itoa(s.ProbeConcurrency)
		case "exit_ip_url":
			curVal = s.ExitIPURL
		case "health_check_interval_sec":
			curVal = strconv.Itoa(s.HealthCheckIntervalSec)
		case "dead_port_fail_threshold":
			curVal = strconv.Itoa(s.DeadPortFailThreshold)
		case "feed_api_listen":
			curVal = s.FeedAPIListen
		case "builtin_junk_regex":
			curVal = s.BuiltinJunkRegex
		}
		placeholder := ""
		subtitle := m.tr("Press Ctrl+S or Enter on Save to apply", "按 Ctrl+S 或在保存按钮上按 Enter 应用")
		if key == "builtin_junk_regex" {
			placeholder = m.tr("Leave empty to reset to built-in default regex", "留空保存将恢复默认内置正则")
			subtitle = m.tr("Customize Go regexp matched against node names (leave empty to reset to default)", "自定义按节点名称匹配的正则（留空保存恢复默认正则）")
		}
		fields := []*components.FormField{
			{Key: "value", Label: label, Kind: components.FieldText, Value: curVal, Placeholder: placeholder},
		}
		fm := m.newFormModal("settings.single", m.tr("Edit Setting: ", "编辑设置: ")+label, subtitle, fields)
		fm.Payload = key
		m.formModal = fm
		return m, nil
	}
}

func nextInCycle(cur string, order []string) string {
	for i, v := range order {
		if v == cur {
			return order[(i+1)%len(order)]
		}
	}
	return order[0]
}

func (m *AppModel) openSettingsFormModal() {
	s := m.settings
	fields := []*components.FormField{
		{Key: "language", Label: m.tr("Language", "界面语言"), Kind: components.FieldSelect, Value: nonEmpty(s.Language, "en"), Options: []components.SelectOption{
			{Label: "en (English)", Value: "en"},
			{Label: "zh (中文)", Value: "zh"},
		}},
		{Key: "engine_mode", Label: m.tr("Engine Mode", "核心模式"), Kind: components.FieldSelect, Value: nonEmpty(s.EngineMode, "embedded"), Options: []components.SelectOption{
			{Label: m.tr("embedded (Built-in sing-box)", "embedded (内置 sing-box)"), Value: "embedded"},
			{Label: m.tr("external (External sing-box binary)", "external (外部 sing-box 可执行文件)"), Value: "external"},
		}},
		{Key: "external_singbox_bin", Label: m.tr("External Bin Path", "外部程序路径"), Kind: components.FieldText, Value: s.ExternalSingboxBin, Placeholder: m.tr("optional path to sing-box executable", "可选，外部 sing-box 路径")},
		{Key: "log_level", Label: m.tr("Log Level", "日志级别"), Kind: components.FieldSelect, Value: nonEmpty(s.LogLevel, "info"), Options: []components.SelectOption{
			{Label: "debug", Value: "debug"},
			{Label: "info", Value: "info"},
			{Label: "warn", Value: "warn"},
			{Label: "error", Value: "error"},
		}},
		{Key: "default_listen", Label: m.tr("Default Listen", "默认监听地址"), Kind: components.FieldText, Value: nonEmpty(s.DefaultListen, "127.0.0.1"), Placeholder: m.tr("127.0.0.1 or 0.0.0.0", "127.0.0.1 或 0.0.0.0")},
		{Key: "export_host", Label: m.tr("Export Host", "导出主机地址"), Kind: components.FieldText, Value: s.ExportHost, Placeholder: m.tr("e.g. 192.168.1.10 or host.docker.internal", "如 192.168.1.10 或 host.docker.internal")},
		{Key: "default_protocol", Label: m.tr("Default Protocol", "默认代理协议"), Kind: components.FieldSelect, Value: nonEmpty(s.DefaultProtocol, "mixed"), Options: []components.SelectOption{
			{Label: "mixed", Value: "mixed"},
			{Label: "socks", Value: "socks"},
			{Label: "http", Value: "http"},
			{Label: "dual", Value: "dual"},
		}},
		{Key: "default_auth_mode", Label: m.tr("Default Auth Mode", "默认认证方式"), Kind: components.FieldSelect, Value: nonEmpty(s.DefaultAuthMode, "none"), Options: []components.SelectOption{
			{Label: "none", Value: "none"},
			{Label: "shared", Value: "shared"},
			{Label: "random", Value: "random"},
		}},
		{Key: "default_auth_username", Label: m.tr("Default Auth User", "默认认证用户名"), Kind: components.FieldText, Value: s.DefaultAuthUsername},
		{Key: "default_auth_password", Label: m.tr("Default Auth Pass", "默认认证密码"), Kind: components.FieldText, Value: s.DefaultAuthPassword},
		{Key: "probe_test_url", Label: m.tr("Probe Test URL", "测速目标 URL"), Kind: components.FieldText, Value: s.ProbeTestURL},
		{Key: "probe_fallback_urls", Label: m.tr("Probe Fallback URLs", "测活备用 URL"), Kind: components.FieldText, Value: s.ProbeFallbackURLs},
		{Key: "probe_timeout_ms", Label: m.tr("Probe Timeout (ms)", "测速超时 (ms)"), Kind: components.FieldText, Value: strconv.Itoa(s.ProbeTimeoutMS)},
		{Key: "probe_concurrency", Label: m.tr("Probe Concurrency", "测速并发数"), Kind: components.FieldText, Value: strconv.Itoa(s.ProbeConcurrency)},
		{Key: "exit_ip_url", Label: m.tr("Exit IP Geo URL", "出口 IP 归属 API"), Kind: components.FieldText, Value: s.ExitIPURL},
		{Key: "health_check_interval_sec", Label: m.tr("Health Watchdog (s)", "健康巡检周期 (秒)"), Kind: components.FieldText, Value: strconv.Itoa(s.HealthCheckIntervalSec)},
		{Key: "auto_disable_dead_ports", Label: m.tr("Auto-Close Dead Ports", "失效自动关闭端口"), Kind: components.FieldToggle, BoolValue: s.AutoDisableDeadPorts},
		{Key: "dead_port_fail_threshold", Label: m.tr("Dead Fail Threshold", "连续失败关闭阈值"), Kind: components.FieldText, Value: strconv.Itoa(s.DeadPortFailThreshold)},
		{Key: "auto_recover_ports", Label: m.tr("Auto-Recover Ports", "恢复自动重开端口"), Kind: components.FieldToggle, BoolValue: s.AutoRecoverPorts},
		{Key: "feed_api_enabled", Label: m.tr("Enable Feed API", "启用 Feed 接口"), Kind: components.FieldToggle, BoolValue: s.FeedAPIEnabled},
		{Key: "feed_api_listen", Label: m.tr("Feed API Listen", "Feed 接口监听"), Kind: components.FieldText, Value: nonEmpty(s.FeedAPIListen, "127.0.0.1:38470")},
		{Key: "tui_quit_behavior", Label: m.tr("TUI Quit Behavior", "TUI 退出行为"), Kind: components.FieldSelect, Value: nonEmpty(s.TUIQuitBehavior, "ask"), Options: []components.SelectOption{
			{Label: m.tr("ask (Show Detach/Stop modal)", "ask (弹出分离/停止确认框)"), Value: "ask"},
			{Label: m.tr("detach (Detach immediately)", "detach (直接分离保持后台运行)"), Value: "detach"},
			{Label: m.tr("stop (Stop daemon on quit)", "stop (退出时停止守护进程)"), Value: "stop"},
		}},
		{Key: "bypass_lan", Label: m.tr("Bypass LAN", "绕过局域网直连"), Kind: components.FieldToggle, BoolValue: s.BypassLAN},
		{Key: "builtin_junk_filter", Label: m.tr("Built-in Junk Filter", "内置垃圾节点过滤"), Kind: components.FieldToggle, BoolValue: s.BuiltinJunkFilter, Hint: m.tr("Filter quota/expiry/ad nodes automatically", "自动过滤剩余流量/到期/官网/公告等节点")},
		{Key: "builtin_junk_regex", Label: m.tr("Built-in Junk Regex", "内置垃圾过滤正则"), Kind: components.FieldText, Value: s.BuiltinJunkRegex, Placeholder: m.tr("Leave empty to reset to built-in default regex", "留空保存将恢复默认内置正则")},
		{Key: "auto_group_on_sync", Label: m.tr("Auto-Group on Sync", "同步自动按地区分组"), Kind: components.FieldToggle, BoolValue: s.AutoGroupOnSync, Hint: m.tr("Create regional groups after subscription sync", "订阅同步或导入后自动按地区建组")},
	}
	fm := m.newFormModal("settings.edit", m.tr("Global Settings Editor", "全局设置编辑器"), m.tr("All changes persist to SQLite and take effect immediately on the daemon", "所有修改将持久化到 SQLite 并立即生效"), fields)
	m.formModal = fm
}

func (m *AppModel) submitSettingsForm(fm *components.FormModal) (tea.Model, tea.Cmd) {
	timeoutMS, err := fm.Int("probe_timeout_ms", m.settings.ProbeTimeoutMS)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return m, nil
	}
	conc, err := fm.Int("probe_concurrency", m.settings.ProbeConcurrency)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return m, nil
	}
	hcSec, err := fm.Int("health_check_interval_sec", m.settings.HealthCheckIntervalSec)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return m, nil
	}
	failThresh, err := fm.Int("dead_port_fail_threshold", m.settings.DeadPortFailThreshold)
	if err != nil || failThresh <= 0 {
		fm.ErrorMsg = m.tr("Dead fail threshold must be >= 1", "连续失败关闭阈值必须 >= 1")
		return m, nil
	}
	junkRegex := fm.String("builtin_junk_regex")
	if junkRegex == "" {
		junkRegex = model.DefaultBuiltinJunkRegex
	}
	s := model.Settings{
		Language:               nonEmpty(fm.String("language"), "en"),
		EngineMode:             fm.String("engine_mode"),
		ExternalSingboxBin:     fm.String("external_singbox_bin"),
		LogLevel:               fm.String("log_level"),
		DefaultListen:          nonEmpty(fm.String("default_listen"), "127.0.0.1"),
		ExportHost:             fm.String("export_host"),
		DefaultProtocol:        fm.String("default_protocol"),
		DefaultAuthMode:        fm.String("default_auth_mode"),
		DefaultAuthUsername:    fm.String("default_auth_username"),
		DefaultAuthPassword:    fm.RawString("default_auth_password"),
		ProbeTestURL:           fm.String("probe_test_url"),
		ProbeFallbackURLs:      fm.String("probe_fallback_urls"),
		ProbeTimeoutMS:         timeoutMS,
		ProbeConcurrency:       conc,
		ExitIPURL:              fm.String("exit_ip_url"),
		HealthCheckIntervalSec: hcSec,
		AutoDisableDeadPorts:   fm.Bool("auto_disable_dead_ports"),
		DeadPortFailThreshold:  failThresh,
		AutoRecoverPorts:       fm.Bool("auto_recover_ports"),
		FeedAPIEnabled:         fm.Bool("feed_api_enabled"),
		FeedAPIListen:          fm.String("feed_api_listen"),
		TUIQuitBehavior:        fm.String("tui_quit_behavior"),
		BypassLAN:              fm.Bool("bypass_lan"),
		BuiltinJunkFilter:      fm.Bool("builtin_junk_filter"),
		BuiltinJunkRegex:       junkRegex,
		AutoGroupOnSync:        fm.Bool("auto_group_on_sync"),
	}
	return m.validateAndSaveSettings(s)
}

func (m *AppModel) submitSingleSettingForm(fm *components.FormModal) (tea.Model, tea.Cmd) {
	key, _ := fm.Payload.(string)
	val := fm.String("value")
	s := m.settings
	switch key {
	case "external_singbox_bin":
		s.ExternalSingboxBin = val
	case "default_listen":
		s.DefaultListen = nonEmpty(val, "127.0.0.1")
	case "export_host":
		s.ExportHost = val
	case "default_auth_username":
		s.DefaultAuthUsername = val
	case "default_auth_password":
		s.DefaultAuthPassword = fm.RawString("value")
	case "probe_test_url":
		s.ProbeTestURL = val
	case "probe_fallback_urls":
		s.ProbeFallbackURLs = val
	case "probe_timeout_ms":
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 {
			fm.ErrorMsg = m.tr("Timeout must be a positive integer (ms)", "超时时间必须为正整数（毫秒）")
			return m, nil
		}
		s.ProbeTimeoutMS = n
	case "probe_concurrency":
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 {
			fm.ErrorMsg = m.tr("Concurrency must be a positive integer", "并发数必须为正整数")
			return m, nil
		}
		s.ProbeConcurrency = n
	case "exit_ip_url":
		s.ExitIPURL = val
	case "health_check_interval_sec":
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 {
			fm.ErrorMsg = m.tr("Health watchdog interval must be >= 0", "健康巡检周期必须 >= 0")
			return m, nil
		}
		s.HealthCheckIntervalSec = n
	case "dead_port_fail_threshold":
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 {
			fm.ErrorMsg = m.tr("Dead fail threshold must be >= 1", "连续失败关闭阈值必须 >= 1")
			return m, nil
		}
		s.DeadPortFailThreshold = n
	case "feed_api_listen":
		s.FeedAPIListen = val
	case "builtin_junk_regex":
		if val == "" {
			s.BuiltinJunkRegex = model.DefaultBuiltinJunkRegex
		} else {
			s.BuiltinJunkRegex = val
		}
	}
	return m.validateAndSaveSettings(s)
}

func (m *AppModel) validateAndSaveSettings(s model.Settings) (tea.Model, tea.Cmd) {
	// Security warning when exposing 0.0.0.0 / :: without default authentication
	listen := strings.TrimSpace(s.DefaultListen)
	if (listen == "0.0.0.0" || listen == "::") && (s.DefaultAuthMode == "" || s.DefaultAuthMode == "none") {
		m.formModal = nil
		m.confirmModal = m.newConfirmModal(
			"settings.listen_warn",
			m.tr("Security Warning: 0.0.0.0 Without Auth", "安全警告：0.0.0.0 未开启认证"),
			m.trf(
				"You are setting DefaultListen to %q while DefaultAuthMode is %q.\nAny host on your LAN could access unauthenticated proxy ports.\nRecommend enabling 'shared' or 'random' auth. Save anyway?",
				"您正将默认监听设为 %q 且认证方式为 %q。\n局域网内任何设备都可能无密码访问本地代理端口。\n建议开启 shared 或 random 认证，仍要保存吗？",
				listen, nonEmpty(s.DefaultAuthMode, "none"),
			),
			true,
			s,
		)
		return m, nil
	}
	return m, m.saveSettingsCmd(s, true)
}

func (m *AppModel) saveSettingsCmd(s model.Settings, closeForm bool) tea.Cmd {
	c := m.client
	// Immediately reflect language selection on UI.
	if s.Language != "" {
		m.settings.Language = s.Language
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Saved settings (listen=%s, feed=%v)", "已保存设置 (listen=%s, feed=%v)")
	if strings.EqualFold(s.Language, "zh") {
		okFmt = "已保存设置 (listen=%s, feed=%v)"
	} else if strings.EqualFold(s.Language, "en") {
		okFmt = "Saved settings (listen=%s, feed=%v)"
	}
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		saved, err := c.SaveSettings(s)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:           fmt.Sprintf(okFmt, saved.DefaultListen, saved.FeedAPIEnabled),
			reload:          reloadStatus | reloadSettings,
			closeForm:       closeForm,
			updatedSettings: &saved,
		}
	}
}

func (m *AppModel) toggleFeedAPICmd() tea.Cmd {
	s := m.settings
	s.FeedAPIEnabled = !s.FeedAPIEnabled
	return m.saveSettingsCmd(s, false)
}

func (m *AppModel) openAddExportTargetModal() {
	poolOpts := []components.SelectOption{{Label: m.tr("All Pools", "全部代理池"), Value: "0"}}
	for _, p := range m.pools {
		poolOpts = append(poolOpts, components.SelectOption{
			Label: fmt.Sprintf("#%d %s", p.ID, p.Name),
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
		{Key: "name", Label: m.tr("Target Name", "目标名称"), Kind: components.FieldText, Value: "auto-csv", Required: true},
		{Key: "file_path", Label: m.tr("Output File Path", "输出文件路径"), Kind: components.FieldText, Value: defaultPath, Required: true},
		{Key: "format", Label: m.tr("Format", "导出格式"), Kind: components.FieldSelect, Value: "csv", Options: []components.SelectOption{
			{Label: "csv", Value: "csv"},
			{Label: "json", Value: "json"},
			{Label: "txt", Value: "txt"},
			{Label: "env", Value: "env"},
		}},
		{Key: "template", Label: m.tr("Template", "导出模板"), Kind: components.FieldSelect, Value: "standard", Options: []components.SelectOption{
			{Label: "standard", Value: "standard"},
			{Label: "simple", Value: "simple"},
			{Label: "url", Value: "url"},
			{Label: "hostport", Value: "hostport"},
			{Label: "pwsh", Value: "pwsh"},
			{Label: "bash", Value: "bash"},
			{Label: "cmd", Value: "cmd"},
			{Label: "dotenv", Value: "dotenv"},
		}},
		{Key: "scheme", Label: m.tr("Scheme", "协议前缀"), Kind: components.FieldSelect, Value: "socks5", Options: []components.SelectOption{
			{Label: "socks5", Value: "socks5"},
			{Label: "http", Value: "http"},
		}},
		{Key: "scope_pool_id", Label: m.tr("Scope Pool", "限定代理池"), Kind: components.FieldSelect, Value: "0", Options: poolOpts},
		{Key: "scope_group_id", Label: m.tr("Scope Group", "限定分组"), Kind: components.FieldSelect, Value: "0", Options: grpOpts},
		{Key: "alive_only", Label: m.tr("Alive Only", "仅导出存活"), Kind: components.FieldToggle, BoolValue: true},
		{Key: "utf8_bom", Label: "UTF-8 BOM", Kind: components.FieldToggle, BoolValue: true},
		{Key: "auto_sync", Label: m.tr("Auto-Sync On Change", "变更时自动同步"), Kind: components.FieldToggle, BoolValue: true},
	}
	fm := m.newFormModal("export_target.add", m.tr("Add Auto-Export Target", "添加自动导出目标"), m.tr("Automatically atomically rewrites this file whenever pools/subs/probes update", "当代理池/订阅/测速更新时自动原子覆写此文件"), fields)
	m.formModal = fm
}

func (m *AppModel) submitExportTargetCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	poolID, _ := fm.Int64("scope_pool_id", 0)
	grpID, _ := fm.Int64("scope_group_id", 0)
	t := model.ExportTarget{
		Name:         fm.String("name"),
		FilePath:     fm.String("file_path"),
		Format:       fm.String("format"),
		Template:     fm.String("template"),
		Scheme:       fm.String("scheme"),
		ScopePoolID:  poolID,
		ScopeGroupID: grpID,
		AliveOnly:    fm.Bool("alive_only"),
		UTF8BOM:      fm.Bool("utf8_bom"),
		AutoSync:     fm.Bool("auto_sync"),
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Added auto-export target #%d %q -> %s", "已添加自动导出目标 #%d %q -> %s")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		created, err := c.CreateExportTarget(t)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(okFmt, created.ID, created.Name, created.FilePath),
			reload:    reloadExportTargets | reloadStatus,
			closeForm: true,
		}
	}
}

func (m *AppModel) runExportTargetCmd(id int64, name string) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("Ran auto-export %q: %d rows -> %s", "已执行自动导出 %q: %d 条记录 -> %s")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		resp, err := c.RunExportTarget(id)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  fmt.Sprintf(okFmt, name, resp.RowCount, resp.FilePath),
			reload: reloadExportTargets | reloadStatus,
		}
	}
}

func (m *AppModel) deleteExportTargetCmd(id int64) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.trf("Deleted auto-export target #%d", "已删除自动导出目标 #%d", id)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.DeleteExportTarget(id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadExportTargets | reloadStatus,
		}
	}
}

func (m *AppModel) openBackupModal() {
	defPath := fmt.Sprintf("sub2proxy-backup-%s.db", time.Now().Format("20060102-150405"))
	if m.opts.DataDir != "" {
		defPath = filepath.Join(m.opts.DataDir, "backups", defPath)
	}
	fields := []*components.FormField{
		{Key: "dest_path", Label: m.tr("Backup File Path", "备份文件路径"), Kind: components.FieldText, Value: defPath, Placeholder: m.tr("Leave empty for daemon default path", "留空则使用守护进程默认备份路径")},
	}
	fm := m.newFormModal("daemon.backup", m.tr("Backup SQLite Database", "备份 SQLite 数据库"), m.tr("Creates a consistent WAL-safe snapshot of sub2proxy.db", "创建一致性的 WAL 安全 sub2proxy.db 快照"), fields)
	fm.SubmitLabel = m.tr("Backup Now (Ctrl+S)", "立即备份 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) submitBackupDBCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	dest := fm.String("dest_path")
	discErr := m.daemonDisconnectedErr()
	prefix := m.tr("SQLite backup saved: ", "SQLite 备份已保存: ")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		outPath, err := c.BackupDB(dest)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     prefix + outPath,
			closeForm: true,
		}
	}
}

func (m *AppModel) reloadCoreCmd() tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.tr("sing-box core reloaded successfully", "sing-box 核心热重载成功")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.Reload(); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadPools | reloadBindings,
		}
	}
}

func (m *AppModel) clearLogsCmd() tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.tr("Cleared runtime logs", "已清空运行日志")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.ClearLogs(); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadLogs,
		}
	}
}

func (m *AppModel) closeConnCmd(id string) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.tr("Closed connection ", "已断开连接 ") + id
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.CloseConnection(id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadConns | reloadStatus,
		}
	}
}

func (m *AppModel) closeAllConnsCmd() tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.tr("Closed all active connections", "已断开全部活跃连接")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.CloseAllConnections(); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadConns | reloadStatus,
		}
	}
}
