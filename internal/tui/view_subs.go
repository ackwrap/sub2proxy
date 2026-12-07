package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"sub2proxy/internal/model"
	"sub2proxy/internal/tui/components"
)

func (m *AppModel) selectedSub() *model.Subscription {
	if len(m.subs) == 0 || m.subCursor < 0 || m.subCursor >= len(m.subs) {
		return nil
	}
	return &m.subs[m.subCursor]
}

func (m *AppModel) handleSubsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.subCursor > 0 {
			m.subCursor--
		}
	case "down", "j":
		if m.subCursor < len(m.subs)-1 {
			m.subCursor++
		}
	case "home", "g":
		m.subCursor = 0
	case "end", "G":
		m.subCursor = max(0, len(m.subs)-1)
	case "a":
		m.openAddSubModal()
	case "e", "enter":
		if sub := m.selectedSub(); sub != nil {
			m.openEditSubModal(*sub)
		} else {
			m.openAddSubModal()
		}
	case "m":
		m.openManualImportModal()
	case "f":
		if sub := m.selectedSub(); sub != nil {
			m.openSubFilterPreviewModal(*sub)
		} else {
			return m, m.setToast(components.ToastWarn, m.tr("Select a subscription first", "请先选择一个订阅"))
		}
	case "u":
		if sub := m.selectedSub(); sub != nil {
			return m, m.syncSubCmd(sub.ID, sub.Name)
		}
		return m, m.setToast(components.ToastWarn, m.tr("No subscription selected", "未选中任何订阅"))
	case "U":
		return m, m.syncAllSubsCmd()
	case "S":
		var subID int64
		if sub := m.selectedSub(); sub != nil {
			subID = sub.ID
		}
		m.openStartRegionalProxiesModal(subID, true)
	case " ":
		if sub := m.selectedSub(); sub != nil {
			return m, m.toggleSubEnabledCmd(*sub)
		}
	case "h":
		if sub := m.selectedSub(); sub != nil {
			return m, m.loadSyncHistoryCmd(sub.ID, sub.Name)
		}
		return m, m.loadSyncHistoryCmd(0, m.tr("All Subscriptions", "全部订阅"))
	case "d":
		if sub := m.selectedSub(); sub != nil {
			m.confirmModal = m.newConfirmModal(
				"sub.delete",
				m.tr("Delete Subscription?", "删除订阅？"),
				m.trf("Delete subscription #%d %q and all its persisted nodes?\nThis action cannot be undone.", "确认删除订阅 #%d %q 及其所有持久化节点？\n此操作不可恢复。", sub.ID, sub.Name),
				true,
				sub.ID,
			)
		}
	case "r":
		return m, m.loadSubsCmd()
	}
	return m, nil
}

func (m *AppModel) renderSubsView(w, h int) string {
	// Adaptive column widths so 80x24 and 140x40 both align cleanly.
	fixed := 2 + 4 + 7 + 9 + 11 + 10 + 10 // dot, ID, type, nodes, expire, sched, status + spaces
	rem := w - fixed - 14
	if rem < 24 {
		rem = 24
	}
	nameW := rem * 28 / 100
	urlW := rem * 42 / 100
	trafW := rem - nameW - urlW
	if nameW < 10 {
		nameW = 10
	}
	if urlW < 14 {
		urlW = 14
	}
	if trafW < 10 {
		trafW = 10
	}

	hdr := strings.Join([]string{
		"  ",
		PadRight("ID", 4),
		PadRight(m.tr("Name", "名称"), nameW),
		PadRight(m.tr("Type", "类型"), 6),
		PadRight(m.tr("URL / Source", "URL / 来源"), urlW),
		PadLeft(m.tr("Nodes", "节点"), 8),
		PadRight(m.tr("Traffic", "流量"), trafW),
		PadRight(m.tr("Expire", "到期"), 10),
		PadRight(m.tr("Schedule", "定时"), 9),
		PadRight(m.tr("Sync", "同步"), 8),
	}, " ")
	headerLine := styleTableHeader.Width(w).MaxWidth(w).Render(hdr)

	listH := h - 3
	if listH < 3 {
		listH = 3
	}

	lines := []string{headerLine}
	if len(m.subs) == 0 {
		lines = append(lines,
			"",
			styleMuted.Render(m.tr("  No subscriptions yet.", "  暂无订阅源。")),
			styleCyan.Render(m.tr("  Press [a] to add a subscription URL/file, or [m] to paste manual URIs / Base64.", "  按 [a] 添加远程或本地订阅，或按 [m] 手动粘贴节点链接 / Base64。")),
		)
	} else {
		start, end := WindowRange(m.subCursor, len(m.subs), listH)
		for i := start; i < end; i++ {
			s := m.subs[i]
			selected := i == m.subCursor
			dot := FormatEnabledDot(s.Enabled)
			if selected {
				dot = "▸"
			}
			sched := s.SyncMode
			if sched == "" {
				sched = "off"
			}
			if s.CronExpr != "" && sched != "off" {
				sched = s.CronExpr
			}
			nodesCol := fmt.Sprintf("%d/%d", s.AliveCount, s.NodeCount)
			traf := FormatTraffic(s.TrafficUsedBytes, s.TrafficTotalBytes)
			rowText := strings.Join([]string{
				dot + " ",
				PadRight(fmt.Sprintf("%d", s.ID), 4),
				PadRight(s.Name, nameW),
				PadRight(s.SourceType, 6),
				PadRight(RedactURL(s.URL), urlW),
				PadLeft(nodesCol, 8),
				PadRight(traf, trafW),
				PadRight(FormatExpire(s.ExpireAt), 10),
				PadRight(sched, 9),
				FormatSyncStatus(s.LastSyncStatus, 8),
			}, " ")

			if selected {
				// Re-render plain text with unified selection highlight so ANSI doesn't fracture highlight bar.
				plainRow := strings.Join([]string{
					"▸ ",
					PadRight(fmt.Sprintf("%d", s.ID), 4),
					PadRight(s.Name, nameW),
					PadRight(s.SourceType, 6),
					PadRight(RedactURL(s.URL), urlW),
					PadLeft(nodesCol, 8),
					PadRight(traf, trafW),
					PadRight(FormatExpire(s.ExpireAt), 10),
					PadRight(sched, 9),
					PadRight(s.LastSyncStatus, 8),
				}, " ")
				lines = append(lines, styleRowSelected.Width(w).MaxWidth(w).Render(plainRow))
			} else {
				lines = append(lines, styleRowNormal.Width(w).MaxWidth(w).Render(rowText))
			}
		}
	}

	// Compact detail bar for selected subscription (error / filter regex / last sync)
	if sub := m.selectedSub(); sub != nil {
		info := m.trf("Selected #%d %s | Last sync: %s", "当前 #%d %s | 上次同步: %s", sub.ID, sub.Name, FormatTimeShort(sub.LastSyncAt))
		if sub.IncludeRegex != "" {
			info += m.tr(" | Include: /", " | 包含: /") + sub.IncludeRegex + "/"
		}
		if sub.ExcludeRegex != "" {
			info += m.tr(" | Exclude: /", " | 排除: /") + sub.ExcludeRegex + "/"
		}
		if sub.LastSyncError != "" {
			info += m.tr(" | Error: ", " | 错误: ") + sub.LastSyncError
			lines = append(lines, styleErr.Width(w).MaxWidth(w).Render(" "+Truncate(info, w-2)))
		} else {
			lines = append(lines, styleFilterBar.Width(w).MaxWidth(w).Render(Truncate(info, w-2)))
		}
	}

	return strings.Join(lines, "\n")
}

// --- Subscription Modals ---

func (m *AppModel) uaSelectOptions(current string) []components.SelectOption {
	opts := make([]components.SelectOption, 0, len(m.uaOptions)+2)
	seen := map[string]bool{}
	for _, ua := range m.uaOptions {
		label := ua.Label
		if ua.Value != "" && label != ua.Value {
			label = fmt.Sprintf("%s (%s)", ua.Label, ua.Value)
		}
		opts = append(opts, components.SelectOption{Label: label, Value: ua.Value})
		seen[ua.Value] = true
	}
	if len(opts) == 0 {
		defaults := []components.SelectOption{
			{Label: "Default (clash-meta/2.4.0)", Value: "clash-meta/2.4.0"},
			{Label: "sing-box", Value: "sing-box/1.14.0"},
			{Label: "v2rayN", Value: "v2rayN/7.0"},
			{Label: "Shadowrocket", Value: "Shadowrocket/2100"},
			{Label: "curl", Value: "curl/8.0"},
		}
		for _, d := range defaults {
			opts = append(opts, d)
			seen[d.Value] = true
		}
	}
	if current != "" && !seen[current] {
		opts = append([]components.SelectOption{{Label: m.tr("Custom (", "自定义 (") + current + ")", Value: current}}, opts...)
	}
	return opts
}

func (m *AppModel) openAddSubModal() {
	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Name", "订阅名称"), Kind: components.FieldText, Placeholder: m.tr("e.g. main-airport", "如: 主力机场"), Required: true},
		{Key: "url", Label: m.tr("URL / File Path", "URL / 文件路径"), Kind: components.FieldText, Placeholder: m.tr("https://example.com/sub or /path/to/file.yaml", "https://example.com/sub 或 本地文件路径"), Required: true},
		{Key: "source_type", Label: m.tr("Source Type", "来源类型"), Kind: components.FieldSelect, Value: "http", Options: []components.SelectOption{
			{Label: m.tr("http (Remote URL)", "http (远程订阅链接)"), Value: "http"},
			{Label: m.tr("file (Local File)", "file (本地文件)"), Value: "file"},
		}},
		{Key: "user_agent", Label: "User-Agent", Kind: components.FieldSelect, Options: m.uaSelectOptions("")},
		{Key: "use_proxy", Label: m.tr("Use Local Proxy", "经本地代理拉取"), Kind: components.FieldToggle, BoolValue: false, Hint: m.tr("Requires an active local proxy", "没有可用的本地代理时同步失败")},
		{Key: "sync_mode", Label: m.tr("Sync Schedule", "定时同步"), Kind: components.FieldSelect, Value: "off", Options: []components.SelectOption{
			{Label: m.tr("off (Manual only)", "off (仅手动同步)"), Value: "off"},
			{Label: m.tr("interval (e.g. 6h)", "interval (定时间隔，如 6h)"), Value: "interval"},
			{Label: m.tr("cron (Cron expression)", "cron (Cron 表达式)"), Value: "cron"},
		}},
		{Key: "cron_expr", Label: m.tr("Cron / Interval", "Cron / 间隔"), Kind: components.FieldText, Placeholder: m.tr("e.g. 6h or 0 */6 * * *", "如: 6h 或 0 */6 * * *")},
		{Key: "include_regex", Label: m.tr("Include Regex", "包含正则"), Kind: components.FieldText, Placeholder: m.tr("optional e.g. HK|JP|SG", "可选，如 HK|JP|SG")},
		{Key: "exclude_regex", Label: m.tr("Exclude Regex", "排除正则"), Kind: components.FieldText, Placeholder: m.tr("optional e.g. 剩余|到期|官网", "可选，如 剩余|到期|官网")},
	}
	fm := m.newFormModal("sub.add", m.tr("Add Subscription", "添加订阅"), m.tr("Create a remote HTTP or local file subscription source", "创建远程 HTTP 订阅或本地文件订阅源"), fields)
	fm.SubmitLabel = m.tr("Create (Ctrl+S)", "创建 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) openEditSubModal(sub model.Subscription) {
	srcType := sub.SourceType
	if srcType == "" {
		srcType = "http"
	}
	syncMode := sub.SyncMode
	if syncMode == "" {
		syncMode = "off"
	}
	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Name", "订阅名称"), Kind: components.FieldText, Value: sub.Name, Required: true},
		{Key: "url", Label: m.tr("URL / File Path", "URL / 文件路径"), Kind: components.FieldText, Value: sub.URL, Required: srcType != "manual"},
		{Key: "source_type", Label: m.tr("Source Type", "来源类型"), Kind: components.FieldSelect, Value: srcType, Options: []components.SelectOption{
			{Label: m.tr("http (Remote URL)", "http (远程订阅链接)"), Value: "http"},
			{Label: m.tr("file (Local File)", "file (本地文件)"), Value: "file"},
			{Label: m.tr("manual (Manual Import)", "manual (手动导入)"), Value: "manual"},
		}},
		{Key: "user_agent", Label: "User-Agent", Kind: components.FieldSelect, Value: sub.UserAgent, Options: m.uaSelectOptions(sub.UserAgent)},
		{Key: "use_proxy", Label: m.tr("Use Local Proxy", "经本地代理拉取"), Kind: components.FieldToggle, BoolValue: sub.UseProxy, Hint: m.tr("Requires an active local proxy", "没有可用的本地代理时同步失败")},
		{Key: "sync_mode", Label: m.tr("Sync Schedule", "定时同步"), Kind: components.FieldSelect, Value: syncMode, Options: []components.SelectOption{
			{Label: m.tr("off (Manual only)", "off (仅手动同步)"), Value: "off"},
			{Label: m.tr("interval", "interval (定时间隔)"), Value: "interval"},
			{Label: m.tr("cron", "cron (Cron 表达式)"), Value: "cron"},
		}},
		{Key: "cron_expr", Label: m.tr("Cron / Interval", "Cron / 间隔"), Kind: components.FieldText, Value: sub.CronExpr},
		{Key: "include_regex", Label: m.tr("Include Regex", "包含正则"), Kind: components.FieldText, Value: sub.IncludeRegex},
		{Key: "exclude_regex", Label: m.tr("Exclude Regex", "排除正则"), Kind: components.FieldText, Value: sub.ExcludeRegex},
		{Key: "enabled", Label: m.tr("Enabled", "启用"), Kind: components.FieldToggle, BoolValue: sub.Enabled},
	}
	fm := m.newFormModal("sub.edit", m.trf("Edit Subscription #%d", "编辑订阅 #%d", sub.ID), m.tr("Press F2 to preview Include/Exclude regex matches", "按 F2 可实时预览包含/排除正则的匹配效果"), fields)
	fm.HasPreview = true
	fm.PreviewLabel = m.tr("Preview Filter (F2)", "预览过滤 (F2)")
	fm.PreviewTitle = m.tr("Filter Match Preview", "过滤匹配预览")
	m.applyFormPreviewHelp(fm)
	fm.Payload = sub.ID
	m.formModal = fm
}

func (m *AppModel) openManualImportModal() {
	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Source Name", "来源名称"), Kind: components.FieldText, Value: "manual", Placeholder: m.tr("e.g. local-nodes", "如: 自建节点"), Required: true},
		{Key: "content", Label: m.tr("URIs / Base64 / YAML", "节点链接 / Base64 / YAML"), Kind: components.FieldTextarea, Rows: 5, Placeholder: m.tr("Paste vless://, vmess://, trojan://, ss://, hy2://, Base64 or Clash YAML...", "粘贴 vless://, vmess://, trojan://, ss://, hy2://, Base64 或 Clash YAML..."), Hint: m.tr("Enter inserts newline; Tab moves next", "Enter 换行；Tab 切换下一项")},
		{Key: "file_path", Label: m.tr("OR Local File Path", "或 本地文件路径"), Kind: components.FieldText, Placeholder: m.tr("optional e.g. C:\\proxies\\nodes.txt", "可选，如 C:\\proxies\\nodes.txt")},
		{Key: "include_regex", Label: m.tr("Include Regex", "包含正则"), Kind: components.FieldText, Placeholder: m.tr("optional include regex", "可选包含正则")},
		{Key: "exclude_regex", Label: m.tr("Exclude Regex", "排除正则"), Kind: components.FieldText, Placeholder: m.tr("optional exclude regex", "可选排除正则")},
	}
	fm := m.newFormModal("sub.import", m.tr("Manual / File Import", "手动 / 本地文件导入"), m.tr("Paste multi-line share URIs / Base64 / YAML, or specify a local file path", "粘贴多行节点分享链接 / Base64 / YAML，或指定本地文件路径"), fields)
	fm.SubmitLabel = m.tr("Import (Ctrl+S)", "导入 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) openSubFilterPreviewModal(sub model.Subscription) {
	fields := []*components.FormField{
		{Key: "include_regex", Label: m.tr("Include Regex", "包含正则"), Kind: components.FieldText, Value: sub.IncludeRegex, Placeholder: m.tr("e.g. HK|JP|US|SG", "如: HK|JP|US|SG")},
		{Key: "exclude_regex", Label: m.tr("Exclude Regex", "排除正则"), Kind: components.FieldText, Value: sub.ExcludeRegex, Placeholder: m.tr("e.g. 过期|流量|官网|倍率", "如: 过期|流量|官网|倍率")},
	}
	junkState := m.tr("OFF", "关闭")
	if m.settings.BuiltinJunkFilter {
		junkState = m.tr("ON", "开启")
	}
	fm := m.newFormModal(
		"sub.filter",
		m.trf("Filter Preview — %s (#%d)", "过滤预览 — %s (#%d)", sub.Name, sub.ID),
		m.trf(
			"Built-in Junk Filter: %s | Press F2 (or Ctrl+P) to preview matched/excluded nodes, Ctrl+S to save regex",
			"内置垃圾过滤: %s | 按 F2（或 Ctrl+P）预览匹配/排除结果，按 Ctrl+S 保存过滤规则到订阅",
			junkState,
		),
		fields,
	)
	fm.HasPreview = true
	fm.PreviewLabel = m.tr("Preview Matches (F2)", "预览匹配 (F2)")
	fm.PreviewTitle = m.tr("Regex Filter Preview", "正则过滤预览")
	fm.SubmitLabel = m.tr("Save Regex (Ctrl+S)", "保存正则 (Ctrl+S)")
	m.applyFormPreviewHelp(fm)
	fm.Payload = sub
	m.formModal = fm
}

// --- Subscription Commands ---

func (m *AppModel) submitSubFormCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	req := model.SubscriptionRequest{
		Name:         fm.String("name"),
		URL:          fm.String("url"),
		SourceType:   fm.String("source_type"),
		UserAgent:    fm.String("user_agent"),
		UseProxy:     fm.Bool("use_proxy"),
		SyncMode:     fm.String("sync_mode"),
		CronExpr:     fm.String("cron_expr"),
		IncludeRegex: fm.String("include_regex"),
		ExcludeRegex: fm.String("exclude_regex"),
	}
	if req.SyncMode == "interval" && req.CronExpr == "" {
		req.CronExpr = "6h"
	}
	isEdit := fm.ID == "sub.edit"
	var editID int64
	if isEdit {
		editID, _ = fm.Payload.(int64)
		en := fm.Bool("enabled")
		req.Enabled = &en
	}

	discErr := m.daemonDisconnectedErr()
	updatedFmt := m.tr("Updated subscription #%d %q", "已更新订阅 #%d %q")
	addedFmt := m.tr("Added subscription #%d %q (press [u] to sync)", "已添加订阅 #%d %q（按 [u] 同步）")

	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if isEdit {
			sub, err := c.UpdateSubscription(editID, req)
			if err != nil {
				return actionResultMsg{err: err}
			}
			return actionResultMsg{
				toast:     fmt.Sprintf(updatedFmt, sub.ID, sub.Name),
				reload:    reloadStatus | reloadSubs,
				closeForm: true,
			}
		}
		sub, err := c.CreateSubscription(req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(addedFmt, sub.ID, sub.Name),
			reload:    reloadStatus | reloadSubs,
			closeForm: true,
		}
	}
}

func (m *AppModel) submitManualImportCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	req := model.ManualImportRequest{
		Name:         fm.String("name"),
		Content:      strings.TrimSpace(fm.RawString("content")),
		FilePath:     fm.String("file_path"),
		IncludeRegex: fm.String("include_regex"),
		ExcludeRegex: fm.String("exclude_regex"),
	}
	if req.Content == "" && req.FilePath == "" {
		fm.ErrorMsg = m.tr("Paste URIs/content OR provide a local file path", "请粘贴节点链接/内容，或填写本地文件路径")
		return nil
	}
	discErr := m.daemonDisconnectedErr()
	importFmt := m.tr("Imported %d nodes (skipped %d) into sub #%d", "已导入 %d 个节点（跳过 %d）到订阅 #%d")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		resp, err := c.ImportManual(req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		msg := fmt.Sprintf(importFmt, resp.Imported, resp.Skipped, resp.SubscriptionID)
		if resp.Warning != "" {
			msg += " — " + resp.Warning
		}
		return actionResultMsg{
			toast:     msg,
			reload:    reloadStatus | reloadSubs | reloadNodes | reloadGroups,
			closeForm: true,
		}
	}
}

func (m *AppModel) previewSubFilterCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	fm.PreviewLoading = true
	fm.PreviewErr = ""
	var subID int64
	switch v := fm.Payload.(type) {
	case model.Subscription:
		subID = v.ID
	case int64:
		subID = v
	}
	req := model.FilterPreviewRequest{
		SubscriptionID: subID,
		IncludeRegex:   fm.String("include_regex"),
		ExcludeRegex:   fm.String("exclude_regex"),
	}
	formID := fm.ID
	discErr := m.daemonDisconnectedErr()
	return func() tea.Msg {
		if c == nil {
			return filterPreviewResultMsg{formID: formID, err: discErr}
		}
		resp, err := c.PreviewFilter(req)
		return filterPreviewResultMsg{formID: formID, resp: resp, err: err}
	}
}

func (m *AppModel) submitSubFilterCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	sub, ok := fm.Payload.(model.Subscription)
	if !ok {
		return nil
	}
	en := sub.Enabled
	req := model.SubscriptionRequest{
		Name:         sub.Name,
		URL:          sub.URL,
		SourceType:   sub.SourceType,
		UserAgent:    sub.UserAgent,
		UseProxy:     sub.UseProxy,
		CronExpr:     sub.CronExpr,
		SyncMode:     sub.SyncMode,
		IncludeRegex: fm.String("include_regex"),
		ExcludeRegex: fm.String("exclude_regex"),
		Enabled:      &en,
	}
	discErr := m.daemonDisconnectedErr()
	savedToast := m.trf("Saved filter regex for %q (press [u] to re-sync)", "已保存 %q 的过滤正则（按 [u] 重新同步）", sub.Name)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if _, err := c.UpdateSubscription(sub.ID, req); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     savedToast,
			reload:    reloadSubs,
			closeForm: true,
		}
	}
}

func (m *AppModel) syncSubCmd(id int64, name string) tea.Cmd {
	c := m.client
	m.progress = components.ProgressState{
		Active: true,
		Label:  m.tr("Syncing", "正在同步"),
		Detail: name,
	}
	discErr := m.daemonDisconnectedErr()
	okToast := m.trf("Synced subscription %q", "订阅 %q 同步完成", name)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.SyncSubscription(id); err != nil {
			return actionResultMsg{err: err, reload: reloadSubs}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadSubs | reloadNodes | reloadGroups | reloadPools | reloadBindings,
		}
	}
}

func (m *AppModel) syncAllSubsCmd() tea.Cmd {
	c := m.client
	m.progress = components.ProgressState{
		Active: true,
		Label:  m.tr("Syncing All", "同步全部"),
		Detail: m.trf("%d subscription(s)", "%d 个订阅", len(m.subs)),
	}
	discErr := m.daemonDisconnectedErr()
	okToast := m.tr("Synced all enabled subscriptions", "已同步全部启用的订阅")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.SyncAllSubscriptions(); err != nil {
			return actionResultMsg{err: err, reload: reloadSubs}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadSubs | reloadNodes | reloadGroups | reloadPools | reloadBindings,
		}
	}
}

func (m *AppModel) toggleSubEnabledCmd(sub model.Subscription) tea.Cmd {
	c := m.client
	next := !sub.Enabled
	req := model.SubscriptionRequest{
		Name:         sub.Name,
		URL:          sub.URL,
		SourceType:   sub.SourceType,
		UserAgent:    sub.UserAgent,
		UseProxy:     sub.UseProxy,
		CronExpr:     sub.CronExpr,
		SyncMode:     sub.SyncMode,
		IncludeRegex: sub.IncludeRegex,
		ExcludeRegex: sub.ExcludeRegex,
		Enabled:      &next,
	}
	discErr := m.daemonDisconnectedErr()
	state := m.tr("disabled", "已禁用")
	if next {
		state = m.tr("enabled", "已启用")
	}
	okToast := m.trf("Subscription %q %s", "订阅 %q %s", sub.Name, state)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if _, err := c.UpdateSubscription(sub.ID, req); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadSubs | reloadStatus,
		}
	}
}

func (m *AppModel) deleteSubCmd(id int64) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.trf("Deleted subscription #%d", "已删除订阅 #%d", id)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.DeleteSubscription(id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadSubs | reloadNodes | reloadGroups | reloadPools | reloadBindings,
		}
	}
}

func (m *AppModel) loadSyncHistoryCmd(subID int64, name string) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	return func() tea.Msg {
		if c == nil {
			return syncHistoryLoadedMsg{subName: name, err: discErr}
		}
		items, err := c.ListSyncHistory(subID, 50)
		return syncHistoryLoadedMsg{subName: name, items: items, err: err}
	}
}
