package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"sub2proxy/internal/model"
	"sub2proxy/internal/tui/components"
)

func (m *AppModel) selectedGroup() *model.NodeGroup {
	if len(m.groups) == 0 || m.groupCursor < 0 || m.groupCursor >= len(m.groups) {
		return nil
	}
	return &m.groups[m.groupCursor]
}

func (m *AppModel) handleGroupsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.groupCursor > 0 {
			m.groupCursor--
		}
	case "down", "j":
		if m.groupCursor < len(m.groups)-1 {
			m.groupCursor++
		}
	case "home":
		m.groupCursor = 0
	case "end", "G":
		m.groupCursor = max(0, len(m.groups)-1)
	case "A":
		m.openAutoGroupModal()
	case "S":
		m.openStartRegionalProxiesModal(0, false)
	case "a":
		m.openGroupModal(nil)
	case "e":
		if g := m.selectedGroup(); g != nil {
			m.openGroupModal(g)
		} else {
			m.openGroupModal(nil)
		}
	case "g":
		if g := m.selectedGroup(); g != nil {
			m.openGroupGatewayModal(g.ID, g.Name)
		} else {
			return m, m.setToast(components.ToastWarn, m.tr("Select a group first", "请先选择一个分组"))
		}
	case "b":
		if g := m.selectedGroup(); g != nil {
			m.openBatchPoolWizard("group", g.ID, nil)
		} else {
			m.openBatchPoolWizard("all", 0, nil)
		}
	case "t":
		if g := m.selectedGroup(); g != nil {
			return m, m.runProbeCmd(model.ProbeRequest{Mode: "delay", GroupID: g.ID}, reloadStatus|reloadNodes|reloadGroups)
		}
		return m, m.setToast(components.ToastWarn, m.tr("Select a group to delay test", "请先选择要测速的分组"))
	case "enter":
		if g := m.selectedGroup(); g != nil {
			m.nodeFilter = model.NodeFilter{GroupID: g.ID}
			m.activeTab = TabNodes
			return m, tea.Batch(
				m.loadNodesCmd(),
				m.setToast(components.ToastInfo, m.trf("Viewing nodes in group %q (press [f] to clear filter)", "正在查看分组 %q 的节点（按 [f] 修改/清除筛选）", g.Name)),
			)
		}
	case "d":
		if g := m.selectedGroup(); g != nil {
			m.confirmModal = m.newConfirmModal(
				"group.delete",
				m.tr("Delete Node Group?", "删除节点分组？"),
				m.trf("Delete group #%d %q? Any pools referencing this group may need updating.", "确认删除分组 #%d %q？引用该分组的代理池可能需要更新。", g.ID, g.Name),
				true,
				g.ID,
			)
		}
	case "r":
		return m, m.loadGroupsCmd()
	}
	return m, nil
}

func (m *AppModel) renderGroupsView(w, h int) string {
	fixed := 2 + 4 + 10 + 13 + 8 + 7 // sel, ID, type, matched/alive, pools, spaces
	rem := w - fixed - 6
	if rem < 20 {
		rem = 20
	}
	nameW := rem * 38 / 100
	filtW := rem - nameW
	if nameW < 12 {
		nameW = 12
	}
	if filtW < 12 {
		filtW = 12
	}

	hdr := strings.Join([]string{
		"  ",
		PadRight("ID", 4),
		PadRight(m.tr("Group Name", "分组名称"), nameW),
		PadRight(m.tr("Type", "类型"), 10),
		PadLeft(m.tr("Alive/Match", "存活/匹配"), 12),
		PadLeft(m.tr("Pools", "代理池"), 6),
		PadRight(m.tr("4D Filters Summary", "四维过滤规则"), filtW),
	}, " ")
	headerLine := styleTableHeader.Width(w).MaxWidth(w).Render(hdr)

	listH := h - 3
	if listH < 3 {
		listH = 3
	}

	lines := []string{headerLine}
	if len(m.groups) == 0 {
		lines = append(lines,
			"",
			styleMuted.Render(m.tr("  No node groups yet.", "  暂无节点分组。")),
			styleCyan.Render(m.tr("  Press [A] for one-click AutoGroup Wizard (30+ regions), or [a] to create a custom group.", "  按 [A] 打开一键智能分组向导（30+ 全球地区），或按 [a] 新建自定义分组。")),
		)
	} else {
		start, end := WindowRange(m.groupCursor, len(m.groups), listH)
		for i := start; i < end; i++ {
			g := m.groups[i]
			selected := i == m.groupCursor
			summary := m.summarizeGroupFilters(g)
			counts := fmt.Sprintf("%d/%d", g.AliveCount, g.MatchedCount)
			poolsCol := fmt.Sprintf("%d", g.BoundPoolCount)

			if selected {
				row := strings.Join([]string{
					"▸ ",
					PadRight(fmt.Sprintf("%d", g.ID), 4),
					PadRight(g.Name, nameW),
					PadRight(g.Type, 10),
					PadLeft(counts, 12),
					PadLeft(poolsCol, 6),
					PadRight(summary, filtW),
				}, " ")
				lines = append(lines, styleRowSelected.Width(w).MaxWidth(w).Render(row))
			} else {
				typeStyled := styleIndigo.Render(PadRight(g.Type, 10))
				if g.Type == "urltest" {
					typeStyled = styleCyan.Render(PadRight(g.Type, 10))
				}
				row := strings.Join([]string{
					FormatEnabledDot(g.Enabled) + " ",
					PadRight(fmt.Sprintf("%d", g.ID), 4),
					PadRight(g.Name, nameW),
					typeStyled,
					PadLeft(counts, 12),
					PadLeft(poolsCol, 6),
					styleMuted.Render(PadRight(summary, filtW)),
				}, " ")
				lines = append(lines, styleRowNormal.Width(w).MaxWidth(w).Render(row))
			}
		}
	}

	if g := m.selectedGroup(); g != nil {
		info := m.trf(
			"Group #%d %s [%s] | TestURL: %s | Interval: %ds | Tolerance: %dms | Pinned: %d Excluded: %d",
			"分组 #%d %s [%s] | 测速URL: %s | 间隔: %ds | 容差: %dms | 固定: %d 排除: %d",
			g.ID, g.Name, g.Type, nonEmpty(g.TestURL, m.tr("default", "默认")), g.TestIntervalSec, g.ToleranceMS, len(g.PinnedNodeUIDs), len(g.ExcludedNodeUIDs),
		)
		lines = append(lines, styleFilterBar.Width(w).MaxWidth(w).Render(Truncate(info, w-2)))
	}

	return strings.Join(lines, "\n")
}

func (m *AppModel) summarizeGroupFilters(g model.NodeGroup) string {
	var parts []string
	if g.FilterSubscriptions != "" {
		parts = append(parts, m.tr("subs:", "订阅:")+g.FilterSubscriptions)
	}
	if g.FilterProtocols != "" {
		parts = append(parts, m.tr("proto:", "协议:")+g.FilterProtocols)
	}
	if g.FilterInclude != "" {
		parts = append(parts, m.tr("inc:/", "包含:/")+g.FilterInclude+"/")
	}
	if g.FilterExclude != "" {
		parts = append(parts, m.tr("exc:/", "排除:/")+g.FilterExclude+"/")
	}
	if len(g.PinnedNodeUIDs) > 0 {
		parts = append(parts, m.trf("+%d pin", "+%d 固定", len(g.PinnedNodeUIDs)))
	}
	if len(g.ExcludedNodeUIDs) > 0 {
		parts = append(parts, m.trf("-%d exc", "-%d 排除", len(g.ExcludedNodeUIDs)))
	}
	if len(parts) == 0 {
		return m.tr("all nodes", "全部节点")
	}
	return strings.Join(parts, " · ")
}

// --- Group Modals ---

func (m *AppModel) openAutoGroupModal() {
	subHint := m.tr("optional CSV subscription IDs (leave empty for all)", "可选逗号分隔订阅 ID（留空表示全部）")
	if len(m.subs) > 0 {
		var ids []string
		for _, s := range m.subs {
			ids = append(ids, fmt.Sprintf("%d=%s", s.ID, s.Name))
		}
		subHint = m.tr("Subs: ", "订阅: ") + strings.Join(ids, ", ")
	}
	fields := []*components.FormField{
		{Key: "filter_subscriptions", Label: m.tr("Subscriptions", "限定订阅"), Kind: components.FieldText, Placeholder: subHint},
		{Key: "filter_protocols", Label: m.tr("Protocols", "限定协议"), Kind: components.FieldText, Placeholder: m.tr("optional e.g. vless,trojan,hysteria2", "可选，如 vless,trojan,hysteria2")},
	}
	fm := m.newFormModal(
		"group.auto",
		m.tr("AutoGroup Wizard (30+ Global Regions)", "一键智能分组向导（30+ 全球地区）"),
		m.tr("Press F2 to dry-run preview which region groups will be created, then Ctrl+S to create", "按 F2 预演将生成的地区分组，确认后按 Ctrl+S 创建"),
		fields,
	)
	fm.HasPreview = true
	fm.PreviewLabel = m.tr("Dry-Run Preview (F2)", "预演预览 (F2)")
	fm.PreviewTitle = m.tr("AutoGroup Dry-Run Preview", "智能分组预演结果")
	fm.SubmitLabel = m.tr("Create Groups (Ctrl+S)", "创建分组 (Ctrl+S)")
	m.applyFormPreviewHelp(fm)
	m.formModal = fm
}

func (m *AppModel) openGroupModal(existing *model.NodeGroup) {
	isEdit := existing != nil
	g := model.NodeGroup{
		Type:            "urltest",
		TestIntervalSec: 300,
		ToleranceMS:     50,
		Enabled:         true,
	}
	if isEdit {
		g = *existing
	}

	fields := []*components.FormField{
		{Key: "name", Label: m.tr("Group Name", "分组名称"), Kind: components.FieldText, Value: g.Name, Placeholder: m.tr("e.g. JP-Fast", "如: 日本优选"), Required: true},
		{Key: "type", Label: m.tr("Schedule Type", "调度模式"), Kind: components.FieldSelect, Value: nonEmpty(g.Type, "urltest"), Options: []components.SelectOption{
			{Label: m.tr("urltest (Auto lowest latency)", "urltest (自动选最低延迟)"), Value: "urltest"},
			{Label: m.tr("selector (Manual pick)", "selector (手动指定节点)"), Value: "selector"},
			{Label: m.tr("fallback (Ordered failover)", "fallback (顺序故障转移)"), Value: "fallback"},
		}},
		{Key: "filter_subscriptions", Label: m.tr("Filter Subs (IDs)", "筛选订阅 ID"), Kind: components.FieldText, Value: g.FilterSubscriptions, Placeholder: m.tr("e.g. 1,2 (empty = all)", "如 1,2（留空=全部）")},
		{Key: "filter_protocols", Label: m.tr("Filter Protocols", "筛选协议"), Kind: components.FieldText, Value: g.FilterProtocols, Placeholder: m.tr("e.g. vless,vmess,hy2", "如 vless,vmess,hy2")},
		{Key: "filter_include", Label: m.tr("Include Regex", "包含正则"), Kind: components.FieldText, Value: g.FilterInclude, Placeholder: m.tr("e.g. JP|Tokyo", "如 JP|日本|Tokyo")},
		{Key: "filter_exclude", Label: m.tr("Exclude Regex", "排除正则"), Kind: components.FieldText, Value: g.FilterExclude, Placeholder: m.tr("e.g. expire|info", "如 过期|倍率")},
		{Key: "test_url", Label: m.tr("Test URL", "测速 URL"), Kind: components.FieldText, Value: g.TestURL, Placeholder: m.tr("default: gstatic generate_204", "默认: gstatic generate_204")},
		{Key: "interval_sec", Label: m.tr("Interval (sec)", "测速间隔 (秒)"), Kind: components.FieldText, Value: strconv.Itoa(g.TestIntervalSec)},
		{Key: "tolerance_ms", Label: m.tr("Tolerance (ms)", "切换容差 (ms)"), Kind: components.FieldText, Value: strconv.Itoa(g.ToleranceMS)},
		{Key: "pinned_uids", Label: m.tr("Pinned Node UIDs", "固定节点 UID"), Kind: components.FieldText, Value: strings.Join(g.PinnedNodeUIDs, ","), Placeholder: m.tr("comma-separated UIDs", "逗号分隔节点 UID")},
		{Key: "excluded_uids", Label: m.tr("Excluded UIDs", "排除节点 UID"), Kind: components.FieldText, Value: strings.Join(g.ExcludedNodeUIDs, ","), Placeholder: m.tr("comma-separated UIDs", "逗号分隔节点 UID")},
		{Key: "enabled", Label: m.tr("Enabled", "启用"), Kind: components.FieldToggle, BoolValue: g.Enabled},
	}

	id := "group.add"
	title := m.tr("Create Custom Group", "新建自定义分组")
	if isEdit {
		id = "group.edit"
		title = m.trf("Edit Group #%d — %s", "编辑分组 #%d — %s", g.ID, g.Name)
	}
	fm := m.newFormModal(id, title, m.tr("Press F2 to live-preview matching nodes before saving", "按 F2 可在保存前实时预览匹配的节点"), fields)
	fm.HasPreview = true
	fm.PreviewLabel = m.tr("Preview Nodes (F2)", "预览节点 (F2)")
	fm.PreviewTitle = m.tr("Matched Nodes Preview", "匹配节点预览")
	m.applyFormPreviewHelp(fm)
	if isEdit {
		fm.Payload = g.ID
	}
	m.formModal = fm
}

// --- Group Commands ---

func buildGroupRequestFromForm(fm *components.FormModal) (model.NodeGroupRequest, error) {
	interval, err := fm.Int("interval_sec", 300)
	if err != nil {
		return model.NodeGroupRequest{}, err
	}
	tol, err := fm.Int("tolerance_ms", 50)
	if err != nil {
		return model.NodeGroupRequest{}, err
	}
	en := fm.Bool("enabled")
	return model.NodeGroupRequest{
		Name:                fm.String("name"),
		Type:                fm.String("type"),
		FilterSubscriptions: fm.String("filter_subscriptions"),
		FilterProtocols:     fm.String("filter_protocols"),
		FilterInclude:       fm.String("filter_include"),
		FilterExclude:       fm.String("filter_exclude"),
		PinnedNodeUIDs:      ParseCSVList(fm.String("pinned_uids")),
		ExcludedNodeUIDs:    ParseCSVList(fm.String("excluded_uids")),
		TestURL:             fm.String("test_url"),
		TestIntervalSec:     interval,
		ToleranceMS:         tol,
		Enabled:             &en,
	}, nil
}

func (m *AppModel) previewAutoGroupCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	fm.PreviewLoading = true
	fm.PreviewErr = ""
	req := model.AutoGroupRequest{
		FilterSubscriptions: fm.String("filter_subscriptions"),
		FilterProtocols:     fm.String("filter_protocols"),
		DryRun:              true,
	}
	formID := fm.ID
	discErr := m.daemonDisconnectedErr()
	return func() tea.Msg {
		if c == nil {
			return autoGroupPreviewResultMsg{formID: formID, err: discErr}
		}
		res, err := c.AutoGroup(req)
		return autoGroupPreviewResultMsg{formID: formID, res: res, err: err}
	}
}

func (m *AppModel) submitAutoGroupCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	req := model.AutoGroupRequest{
		FilterSubscriptions: fm.String("filter_subscriptions"),
		FilterProtocols:     fm.String("filter_protocols"),
		DryRun:              false,
	}
	discErr := m.daemonDisconnectedErr()
	okFmt := m.tr("AutoGroup created %d group(s) (skipped %d existing)", "一键分组已创建 %d 个分组（跳过 %d 个已存在）")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		res, err := c.AutoGroup(req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(okFmt, res.Created, res.Skipped),
			reload:    reloadStatus | reloadGroups,
			closeForm: true,
		}
	}
}

func (m *AppModel) previewGroupCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	req, err := buildGroupRequestFromForm(fm)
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
			return groupPreviewResultMsg{formID: formID, err: discErr}
		}
		nodes, err := c.PreviewGroup(req)
		return groupPreviewResultMsg{formID: formID, nodes: nodes, err: err}
	}
}

func (m *AppModel) submitGroupFormCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	req, err := buildGroupRequestFromForm(fm)
	if err != nil {
		fm.ErrorMsg = err.Error()
		return nil
	}
	isEdit := fm.ID == "group.edit"
	editID, _ := fm.Payload.(int64)
	discErr := m.daemonDisconnectedErr()
	updatedFmt := m.tr("Updated group #%d %q", "已更新分组 #%d %q")
	createdFmt := m.tr("Created group #%d %q (%d matched)", "已创建分组 #%d %q（匹配 %d 个节点）")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if isEdit {
			g, err := c.UpdateGroup(editID, req)
			if err != nil {
				return actionResultMsg{err: err}
			}
			return actionResultMsg{
				toast:     fmt.Sprintf(updatedFmt, g.ID, g.Name),
				reload:    reloadStatus | reloadGroups,
				closeForm: true,
			}
		}
		g, err := c.CreateGroup(req)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     fmt.Sprintf(createdFmt, g.ID, g.Name, g.MatchedCount),
			reload:    reloadStatus | reloadGroups,
			closeForm: true,
		}
	}
}

func (m *AppModel) deleteGroupCmd(id int64) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.trf("Deleted group #%d", "已删除分组 #%d", id)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.DeleteGroup(id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadGroups | reloadPools | reloadBindings,
		}
	}
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
