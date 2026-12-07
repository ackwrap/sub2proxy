package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"sub2proxy/internal/model"
	"sub2proxy/internal/tui/components"
)

func (m *AppModel) selectedNode() *model.Node {
	if len(m.nodes) == 0 || m.nodeCursor < 0 || m.nodeCursor >= len(m.nodes) {
		return nil
	}
	return &m.nodes[m.nodeCursor]
}

func (m *AppModel) checkedNodeUIDs() []string {
	var uids []string
	for _, n := range m.nodes {
		if m.nodeSelected[n.UID] {
			uids = append(uids, n.UID)
		}
	}
	return uids
}

func (m *AppModel) visibleNodeUIDs() []string {
	uids := make([]string, 0, len(m.nodes))
	for _, n := range m.nodes {
		uids = append(uids, n.UID)
	}
	return uids
}

func (m *AppModel) handleNodeSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.nodeSearchActive = false
		m.nodeSearchInput = m.nodeFilter.Keyword
		return m, nil
	case tea.KeyEnter:
		m.nodeSearchActive = false
		m.nodeFilter.Keyword = strings.TrimSpace(m.nodeSearchInput)
		return m, m.loadNodesCmd()
	case tea.KeyBackspace:
		runes := []rune(m.nodeSearchInput)
		if len(runes) > 0 {
			m.nodeSearchInput = string(runes[:len(runes)-1])
		}
		m.nodeFilter.Keyword = strings.TrimSpace(m.nodeSearchInput)
		return m, m.loadNodesCmd()
	case tea.KeyCtrlU:
		m.nodeSearchInput = ""
		m.nodeFilter.Keyword = ""
		return m, m.loadNodesCmd()
	case tea.KeySpace:
		m.nodeSearchInput += " "
		m.nodeFilter.Keyword = strings.TrimSpace(m.nodeSearchInput)
		return m, m.loadNodesCmd()
	case tea.KeyRunes:
		m.nodeSearchInput += string(msg.Runes)
		m.nodeFilter.Keyword = strings.TrimSpace(m.nodeSearchInput)
		return m, m.loadNodesCmd()
	}
	return m, nil
}

func (m *AppModel) handleNodesKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.nodeCursor > 0 {
			m.nodeCursor--
		}
	case "down", "j":
		if m.nodeCursor < len(m.nodes)-1 {
			m.nodeCursor++
		}
	case "pgup":
		m.nodeCursor = max(0, m.nodeCursor-10)
	case "pgdown":
		m.nodeCursor = ClampCursor(m.nodeCursor+10, len(m.nodes))
	case "home":
		m.nodeCursor = 0
	case "end", "G":
		m.nodeCursor = max(0, len(m.nodes)-1)
	case "/":
		m.nodeSearchActive = true
		m.nodeSearchInput = m.nodeFilter.Keyword
	case "f":
		m.openNodeFilterModal()
	case "s":
		order := []string{"default", "latency", "name", "type"}
		cur := m.nodeFilter.SortBy
		if cur == "" {
			cur = "default"
		}
		next := order[0]
		for i, o := range order {
			if o == cur {
				next = order[(i+1)%len(order)]
				break
			}
		}
		m.nodeFilter.SortBy = next
		return m, tea.Batch(
			m.loadNodesCmd(),
			m.setToast(components.ToastInfo, m.tr("Sorted nodes by: ", "节点排序方式: ")+next),
		)
	case " ":
		if n := m.selectedNode(); n != nil {
			if m.nodeSelected[n.UID] {
				delete(m.nodeSelected, n.UID)
			} else {
				m.nodeSelected[n.UID] = true
			}
		}
	case "ctrl+a":
		if len(m.nodes) > 0 {
			allSelected := true
			for _, n := range m.nodes {
				if !m.nodeSelected[n.UID] {
					allSelected = false
					break
				}
			}
			if allSelected {
				for _, n := range m.nodes {
					delete(m.nodeSelected, n.UID)
				}
			} else {
				for _, n := range m.nodes {
					m.nodeSelected[n.UID] = true
				}
			}
		}
	case "enter", "D":
		m.nodeDetailOpen = !m.nodeDetailOpen
	case "y":
		if n := m.selectedNode(); n != nil {
			return m, m.encodeNodeURICmd(n.UID, n.DisplayName())
		}
	case "t":
		uids := m.checkedNodeUIDs()
		if len(uids) == 0 {
			if n := m.selectedNode(); n != nil {
				uids = []string{n.UID}
			}
		}
		if len(uids) == 0 {
			return m, m.setToast(components.ToastWarn, m.tr("No node selected for delay test", "未选中用于延迟测速的节点"))
		}
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "delay", NodeUIDs: uids}, reloadStatus|reloadNodes|reloadGroups)
	case "T":
		uids := m.visibleNodeUIDs()
		if len(uids) == 0 {
			return m, m.setToast(components.ToastWarn, m.tr("No visible nodes to test", "当前列表没有可测速的节点"))
		}
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "delay", NodeUIDs: uids}, reloadStatus|reloadNodes|reloadGroups)
	case "P":
		uids := m.checkedNodeUIDs()
		if len(uids) == 0 {
			uids = m.visibleNodeUIDs()
		}
		if len(uids) == 0 {
			return m, m.setToast(components.ToastWarn, m.tr("No nodes available for TCP ping", "没有可用于 TCP Ping 的节点"))
		}
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "tcping", NodeUIDs: uids}, reloadStatus|reloadNodes)
	case "i":
		uids := m.checkedNodeUIDs()
		if len(uids) == 0 {
			if n := m.selectedNode(); n != nil {
				uids = []string{n.UID}
			}
		}
		if len(uids) == 0 {
			return m, m.setToast(components.ToastWarn, m.tr("No node selected for Exit IP probe", "未选中用于探测出口 IP 的节点"))
		}
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "exit_ip", NodeUIDs: uids}, reloadStatus|reloadNodes|reloadBindings)
	case "p":
		if n := m.selectedNode(); n != nil {
			m.openPinPortModal(n.UID, n.DisplayName())
		} else {
			return m, m.setToast(components.ToastWarn, m.tr("Select a node to pin", "请先选择要固定端口的节点"))
		}
	case "b":
		uids := m.checkedNodeUIDs()
		if len(uids) == 0 {
			if n := m.selectedNode(); n != nil {
				uids = []string{n.UID}
			}
		}
		m.openBatchPoolWizard("manual", 0, uids)
	case "r":
		if n := m.selectedNode(); n != nil {
			m.openRenameNodeModal(*n)
		}
	case "*":
		if n := m.selectedNode(); n != nil {
			return m, m.toggleNodeFavoriteCmd(*n)
		}
	case "x":
		if n := m.selectedNode(); n != nil {
			return m, m.toggleNodeEnabledCmd(*n)
		}
	case "d":
		if n := m.selectedNode(); n != nil {
			m.confirmModal = m.newConfirmModal(
				"node.delete",
				m.tr("Delete Node?", "删除节点？"),
				m.trf("Delete node %q (%s)?", "确认删除节点 %q (%s)？", n.DisplayName(), n.UID),
				true,
				n.UID,
			)
		}
	}
	return m, nil
}

func (m *AppModel) renderNodesView(w, h int) string {
	filterBar := m.renderNodeFilterBar(w)
	contentH := h - 1
	if contentH < 5 {
		contentH = 5
	}

	drawerW := 0
	tableW := w
	if m.nodeDetailOpen && w >= 78 {
		drawerW = w * 34 / 100
		if drawerW < 30 {
			drawerW = 30
		}
		if drawerW > 46 {
			drawerW = 46
		}
		tableW = w - drawerW - 1
	}

	tableStr := m.renderNodesTable(tableW, contentH)
	if drawerW > 0 {
		drawerStr := m.renderNodeDetailDrawer(drawerW, contentH)
		body := lipgloss.JoinHorizontal(lipgloss.Top, tableStr, " ", drawerStr)
		return filterBar + "\n" + body
	}
	return filterBar + "\n" + tableStr
}

func (m *AppModel) renderNodeFilterBar(w int) string {
	if m.nodeSearchActive {
		prompt := styleCyan.Render(m.tr("Search (/): ", "搜索 (/): ")) + m.nodeSearchInput + "█" + styleMuted.Render(m.tr("   (Enter confirm, Esc cancel, Ctrl+U clear)", "   (Enter 确认, Esc 取消, Ctrl+U 清空)"))
		return styleFilterBar.Width(w).MaxWidth(w).Render(prompt)
	}
	var parts []string
	if m.nodeFilter.Keyword != "" {
		parts = append(parts, m.tr("Search:", "搜索:")+m.nodeFilter.Keyword)
	}
	if m.nodeFilter.SubscriptionID > 0 {
		parts = append(parts, m.trf("Sub:#%d", "订阅:#%d", m.nodeFilter.SubscriptionID))
	}
	if m.nodeFilter.GroupID > 0 {
		gName := fmt.Sprintf("#%d", m.nodeFilter.GroupID)
		for _, g := range m.groups {
			if g.ID == m.nodeFilter.GroupID {
				gName = g.Name
				break
			}
		}
		parts = append(parts, m.tr("Group:", "分组:")+gName)
	}
	if m.nodeFilter.Protocol != "" {
		parts = append(parts, m.tr("Proto:", "协议:")+m.nodeFilter.Protocol)
	}
	if m.nodeFilter.Status != "" {
		parts = append(parts, m.tr("Status:", "状态:")+m.nodeFilter.Status)
	}
	if m.nodeFilter.EnabledOnly {
		parts = append(parts, m.tr("EnabledOnly", "仅启用"))
	}
	if m.nodeFilter.FavoriteOnly {
		parts = append(parts, m.tr("FavOnly", "仅收藏"))
	}
	sortBy := nonEmpty(m.nodeFilter.SortBy, "default")
	parts = append(parts, m.tr("Sort:", "排序:")+sortBy)
	selCount := len(m.checkedNodeUIDs())
	parts = append(parts, m.trf("Selected:%d/%d", "已选:%d/%d", selCount, len(m.nodes)))
	if m.nodeDetailOpen {
		parts = append(parts, m.tr("Drawer:ON", "详情:开"))
	}
	return styleFilterBar.Width(w).MaxWidth(w).Render(Truncate(strings.Join(parts, "  │  "), w-2))
}

func (m *AppModel) renderNodesTable(w, h int) string {
	// Columns: Sel(3) Star(1) Dot(1) Name(flex) Proto(9) Latency(7) Exit(flex) Ports(11)
	fixed := 3 + 1 + 1 + 9 + 7 + 11 + 8
	rem := w - fixed
	if rem < 18 {
		rem = 18
	}
	nameW := rem * 62 / 100
	exitW := rem - nameW
	if nameW < 10 {
		nameW = 10
	}
	if exitW < 8 {
		exitW = 8
	}

	hdr := strings.Join([]string{
		PadRight(m.tr("Sel", "选"), 3),
		"★",
		"S",
		PadRight(m.tr("Node Name", "节点名称"), nameW),
		PadRight(m.tr("Proto", "协议"), 9),
		PadLeft(m.tr("Latency", "延迟"), 7),
		PadRight(m.tr("Exit / Geo", "出口地区"), exitW),
		PadRight(m.tr("Ports", "端口"), 11),
	}, " ")
	lines := []string{styleTableHeader.Width(w).MaxWidth(w).Render(hdr)}

	listH := h - 1
	if listH < 3 {
		listH = 3
	}

	if len(m.nodes) == 0 {
		lines = append(lines,
			"",
			styleMuted.Render(m.tr("  No nodes match current filter.", "  没有符合当前筛选条件的节点。")),
			styleCyan.Render(m.tr("  Add/sync a subscription in [1] Subs or press [f] to clear filters.", "  请在 [1] 订阅中添加/同步订阅，或按 [f] 清除筛选条件。")),
		)
		return strings.Join(lines, "\n")
	}

	start, end := WindowRange(m.nodeCursor, len(m.nodes), listH)
	for i := start; i < end; i++ {
		n := m.nodes[i]
		selected := i == m.nodeCursor
		check := "[ ]"
		if m.nodeSelected[n.UID] {
			check = "[x]"
		}
		star := " "
		if n.Favorite {
			star = "★"
		}
		exitInfo := "-"
		if n.ExitCountry != "" && n.ExitIP != "" {
			exitInfo = n.ExitCountry + " " + n.ExitIP
		} else if n.ExitCountry != "" {
			exitInfo = n.ExitCountry
		} else if n.ExitIP != "" {
			exitInfo = n.ExitIP
		}
		portsStr := FormatBoundPorts(n.BoundPorts)
		dispName := n.DisplayName()

		if selected {
			statusPlain := "○"
			if n.UnsupportedReason != "" {
				statusPlain = "⊘"
			} else if n.Status == "alive" {
				statusPlain = "●"
			} else if n.Status == "dead" {
				statusPlain = "✕"
			}
			latPlain := "-"
			if n.Status == "dead" {
				latPlain = "DEAD"
			} else if n.LatencyMS > 0 {
				latPlain = fmt.Sprintf("%dms", n.LatencyMS)
			}
			row := strings.Join([]string{
				check,
				star,
				statusPlain,
				PadRight(dispName, nameW),
				PadRight(n.Type, 9),
				PadLeft(latPlain, 7),
				PadRight(exitInfo, exitW),
				PadRight(portsStr, 11),
			}, " ")
			lines = append(lines, styleRowSelected.Width(w).MaxWidth(w).Render(row))
		} else {
			starStyled := " "
			if n.Favorite {
				starStyled = styleWarn.Render("★")
			}
			nameCell := PadRight(dispName, nameW)
			if !n.Enabled || n.UnsupportedReason != "" {
				nameCell = styleMuted.Render(nameCell)
			}
			row := strings.Join([]string{
				check,
				starStyled,
				FormatNodeStatusDot(n.Status, n.Enabled, n.UnsupportedReason),
				nameCell,
				styleIndigo.Render(PadRight(n.Type, 9)),
				FormatLatency(n.LatencyMS, n.Status, 7),
				styleSubtleText(PadRight(exitInfo, exitW)),
				styleCyan.Render(PadRight(portsStr, 11)),
			}, " ")
			lines = append(lines, styleRowNormal.Width(w).MaxWidth(w).Render(row))
		}
	}

	return strings.Join(lines, "\n")
}

func styleSubtleText(s string) string {
	return lipgloss.NewStyle().Foreground(ColorSubtle).Render(s)
}

func (m *AppModel) renderNodeDetailDrawer(w, h int) string {
	innerW := w - 4
	if innerW < 18 {
		innerW = 18
	}
	n := m.selectedNode()
	var lines []string
	lines = append(lines, styleCyan.Render(m.tr("Node Detail", "节点详情")))
	lines = append(lines, styleMuted.Render(strings.Repeat("─", innerW)))

	if n == nil {
		lines = append(lines, styleMuted.Render(m.tr("No node selected", "未选中节点")))
	} else {
		kv := func(k, v string) string {
			return styleHeaderDim.Render(k+": ") + Truncate(v, max(6, innerW-DisplayWidth(k)-2))
		}
		lines = append(lines,
			kv(m.tr("Name", "名称"), n.DisplayName()),
			kv(m.tr("RawName", "原始名"), n.Name),
			kv("UID", n.UID),
			kv(m.tr("Protocol", "协议"), n.Type),
			kv(m.tr("Server", "服务器"), fmt.Sprintf("%s:%d", n.Server, n.ServerPort)),
			kv(m.tr("Sub", "订阅"), nonEmpty(n.SubscriptionName, fmt.Sprintf("#%d", n.SubscriptionID))),
			kv(m.tr("Enabled", "启用"), m.trf("%v   Fav: %v", "%v   收藏: %v", n.Enabled, n.Favorite)),
			kv(m.tr("Status", "状态"), fmt.Sprintf("%s (%dms)", nonEmpty(n.Status, "unknown"), n.LatencyMS)),
			kv(m.tr("TestedAt", "测速时间"), FormatTimeShort(n.LastTestedAt)),
			kv(m.tr("Exit IP", "出口 IP"), nonEmpty(n.ExitIP, "-")),
			kv(m.tr("Country", "国家地区"), nonEmpty(n.ExitCountry, "-")),
			kv("ASN", nonEmpty(n.ExitASN, "-")),
			kv(m.tr("Ports", "绑定端口"), FormatBoundPorts(n.BoundPorts)),
		)
		if n.UnsupportedReason != "" {
			lines = append(lines, styleWarn.Render(m.tr("Unsupported: ", "不支持: ")+Truncate(n.UnsupportedReason, max(6, innerW-13))))
		}
		lines = append(lines,
			"",
			styleMuted.Render(strings.Repeat("─", innerW)),
			styleCyan.Render(m.tr("[y] Copy Share URI", "[y] 复制节点分享链接")),
			styleMuted.Render(m.tr("[p] Pin Port  [r] Rename  [*] Fav", "[p] 固定端口  [r] 重命名  [*] 收藏")),
			styleMuted.Render(m.tr("[Enter/D] Close Drawer", "[Enter/D] 关闭详情抽屉")),
		)
	}

	return stylePanelFocused.Width(w - 2).Height(h - 2).MaxHeight(h).Render(strings.Join(lines, "\n"))
}

// --- Node Modals & Commands ---

func (m *AppModel) openNodeFilterModal() {
	subOpts := []components.SelectOption{{Label: m.tr("All Subscriptions", "全部订阅"), Value: "0"}}
	for _, s := range m.subs {
		subOpts = append(subOpts, components.SelectOption{
			Label: fmt.Sprintf("#%d %s", s.ID, s.Name),
			Value: strconv.FormatInt(s.ID, 10),
		})
	}
	grpOpts := []components.SelectOption{{Label: m.tr("All Groups", "全部分组"), Value: "0"}}
	for _, g := range m.groups {
		grpOpts = append(grpOpts, components.SelectOption{
			Label: fmt.Sprintf("#%d %s", g.ID, g.Name),
			Value: strconv.FormatInt(g.ID, 10),
		})
	}
	fields := []*components.FormField{
		{Key: "subscription_id", Label: m.tr("Subscription", "所属订阅"), Kind: components.FieldSelect, Value: strconv.FormatInt(m.nodeFilter.SubscriptionID, 10), Options: subOpts},
		{Key: "group_id", Label: m.tr("Node Group", "节点分组"), Kind: components.FieldSelect, Value: strconv.FormatInt(m.nodeFilter.GroupID, 10), Options: grpOpts},
		{Key: "protocol", Label: m.tr("Protocol", "协议类型"), Kind: components.FieldText, Value: m.nodeFilter.Protocol, Placeholder: m.tr("empty = all (e.g. vless, trojan, hysteria2)", "留空=全部（如 vless, trojan, hysteria2）")},
		{Key: "status", Label: m.tr("Status", "健康状态"), Kind: components.FieldSelect, Value: m.nodeFilter.Status, Options: []components.SelectOption{
			{Label: m.tr("Any Status", "全部状态"), Value: ""},
			{Label: m.tr("alive", "alive (存活)"), Value: "alive"},
			{Label: m.tr("dead", "dead (不可用)"), Value: "dead"},
			{Label: m.tr("unknown", "unknown (未测)"), Value: "unknown"},
		}},
		{Key: "keyword", Label: m.tr("Keyword", "关键字"), Kind: components.FieldText, Value: m.nodeFilter.Keyword, Placeholder: m.tr("name / server / exit IP", "名称 / 服务器 / 出口 IP")},
		{Key: "enabled_only", Label: m.tr("Enabled Only", "仅已启用"), Kind: components.FieldToggle, BoolValue: m.nodeFilter.EnabledOnly},
		{Key: "favorite_only", Label: m.tr("Favorites Only", "仅已收藏"), Kind: components.FieldToggle, BoolValue: m.nodeFilter.FavoriteOnly},
	}
	fm := m.newFormModal("node.filter", m.tr("Filter Nodes", "筛选节点"), m.tr("Filter visible nodes across subscriptions, groups, protocol, and health status", "按订阅、分组、协议和健康状态筛选节点列表"), fields)
	fm.SubmitLabel = m.tr("Apply Filter (Ctrl+S)", "应用筛选 (Ctrl+S)")
	m.formModal = fm
}

func (m *AppModel) applyNodeFilterForm(fm *components.FormModal) (tea.Model, tea.Cmd) {
	subID, _ := fm.Int64("subscription_id", 0)
	grpID, _ := fm.Int64("group_id", 0)
	m.nodeFilter.SubscriptionID = subID
	m.nodeFilter.GroupID = grpID
	m.nodeFilter.Protocol = fm.String("protocol")
	m.nodeFilter.Status = fm.String("status")
	m.nodeFilter.Keyword = fm.String("keyword")
	m.nodeFilter.EnabledOnly = fm.Bool("enabled_only")
	m.nodeFilter.FavoriteOnly = fm.Bool("favorite_only")
	m.nodeCursor = 0
	m.formModal = nil
	return m, tea.Batch(
		m.loadNodesCmd(),
		m.setToast(components.ToastInfo, m.tr("Applied node filters", "已应用节点筛选条件")),
	)
}

func (m *AppModel) openRenameNodeModal(n model.Node) {
	fields := []*components.FormField{
		{Key: "custom_name", Label: m.tr("Custom Name", "自定义名称"), Kind: components.FieldText, Value: n.DisplayName(), Placeholder: m.tr("Leave empty to restore original name", "留空则恢复原始名称")},
	}
	fm := m.newFormModal("node.rename", m.tr("Rename Node", "重命名节点"), m.trf("Original: %s (%s)", "原始名称: %s (%s)", n.Name, n.UID), fields)
	fm.Payload = n.UID
	m.formModal = fm
}

func (m *AppModel) submitNodeRenameCmd(fm *components.FormModal) tea.Cmd {
	c := m.client
	uid, _ := fm.Payload.(string)
	name := fm.String("custom_name")
	discErr := m.daemonDisconnectedErr()
	okToast := m.tr("Updated node name", "已更新节点名称")
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if _, err := c.UpdateNode(uid, model.NodeUpdateRequest{CustomName: &name}); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:     okToast,
			reload:    reloadNodes | reloadBindings,
			closeForm: true,
		}
	}
}

func (m *AppModel) toggleNodeFavoriteCmd(n model.Node) tea.Cmd {
	c := m.client
	next := !n.Favorite
	discErr := m.daemonDisconnectedErr()
	state := m.tr("removed from favorites", "已取消收藏")
	if next {
		state = m.tr("starred ★", "已收藏 ★")
	}
	okToast := fmt.Sprintf("%s %s", n.DisplayName(), state)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if _, err := c.UpdateNode(n.UID, model.NodeUpdateRequest{Favorite: &next}); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadNodes,
		}
	}
}

func (m *AppModel) toggleNodeEnabledCmd(n model.Node) tea.Cmd {
	c := m.client
	next := !n.Enabled
	discErr := m.daemonDisconnectedErr()
	state := m.tr("disabled", "已禁用")
	if next {
		state = m.tr("enabled", "已启用")
	}
	okToast := fmt.Sprintf("%s %s", n.DisplayName(), state)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if _, err := c.UpdateNode(n.UID, model.NodeUpdateRequest{Enabled: &next}); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadNodes | reloadGroups | reloadPools | reloadBindings,
		}
	}
}

func (m *AppModel) deleteNodeCmd(uid string) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	okToast := m.trf("Deleted node %s", "已删除节点 %s", uid)
	return func() tea.Msg {
		if c == nil {
			return actionResultMsg{err: discErr}
		}
		if err := c.DeleteNode(uid); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			toast:  okToast,
			reload: reloadStatus | reloadNodes | reloadGroups | reloadPools | reloadBindings,
		}
	}
}

func (m *AppModel) encodeNodeURICmd(uid, name string) tea.Cmd {
	c := m.client
	discErr := m.daemonDisconnectedErr()
	return func() tea.Msg {
		if c == nil {
			return nodeURICopiedMsg{nodeName: name, err: discErr}
		}
		uri, err := c.EncodeNodeURI(uid)
		return nodeURICopiedMsg{nodeName: name, uri: uri, err: err}
	}
}
