package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
	"sub2proxy/internal/tui/components"
)

// Options configures the interactive Bubble Tea TUI session.
type Options struct {
	Client  *control.Client
	Runtime *model.RuntimeInfo
	DataDir string
}

// TabID identifies one of the 5 primary TUI tabs.
type TabID int

const (
	TabSubs TabID = iota
	TabGroups
	TabNodes
	TabProxies
	TabLogs
	TabConns
	TabSettings
)

const tabCount = 7

type tabRegion struct {
	tab   TabID
	start int
	end   int
}

// Run launches the full-screen interactive TUI attached to the daemon control client.
func Run(opts Options) error {
	m := NewModel(opts)
	defer m.Close()
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	return err
}

// AppModel is the root Bubble Tea model for sub2proxy.
// Exported so unit tests can drive Init/Update/View directly.
type AppModel struct {
	opts   Options
	client *control.Client
	ctx    context.Context
	cancel context.CancelFunc

	wsEvents    <-chan model.Event
	wsErrs      <-chan error
	wsConnected bool

	width  int
	height int

	activeTab  TabID
	tabRegions []tabRegion

	// Live data snapshots from daemon
	status        model.DaemonStatus
	subs          []model.Subscription
	uaOptions     []model.UserAgentOption
	groups        []model.NodeGroup
	nodes         []model.Node
	pools         []model.ProxyPool
	bindings      []model.PortBinding
	logs          []model.LogEntry
	conns         []model.ConnectionInfo
	settings      model.Settings
	updateStatus  model.UpdateStatus
	exportTargets []model.ExportTarget

	// Per-view state
	subCursor int

	groupCursor int

	nodeCursor       int
	nodeFilter       model.NodeFilter
	nodeSelected     map[string]bool
	nodeDetailOpen   bool
	nodeSearchActive bool
	nodeSearchInput  string

	proxyFocusPane     int // 0 = pools, 1 = bindings
	poolCursor         int
	bindingCursor      int
	proxyScopeSelected bool // false = All Pools (default), true = Selected Pool Only
	showAuthPlain      bool

	logLevelFilter     string
	logKeyword         string
	logSearchActive    bool
	logSearchInput     string
	logPaused          bool
	logScroll          int
	connCursor         int
	settingsFocusPane  int // 0 = settings, 1 = auto-exports
	settingCursor      int
	exportTargetCursor int

	// Global overlays & modals
	formModal    *components.FormModal
	confirmModal *components.ConfirmModal
	choiceModal  *components.ChoiceModal
	viewerModal  *components.TextViewerModal
	paletteModal *components.PaletteModal

	// Transient indicators
	toast    components.Toast
	progress components.ProgressState
	quitting bool
}

// NewModel constructs an initialized root AppModel ready for Bubble Tea or direct testing.
func NewModel(opts Options) *AppModel {
	ctx, cancel := context.WithCancel(context.Background())
	return &AppModel{
		opts:         opts,
		client:       opts.Client,
		ctx:          ctx,
		cancel:       cancel,
		width:        120,
		height:       36,
		activeTab:    TabSubs,
		settings:     model.DefaultSettings(),
		nodeSelected: make(map[string]bool),
	}
}

// Close cancels background WebSocket subscriptions owned by AppModel.
func (m *AppModel) Close() {
	if m.cancel != nil {
		m.cancel()
	}
}

// ActiveTab returns the currently selected primary tab.
func (m *AppModel) ActiveTab() TabID {
	return m.activeTab
}

// HasActiveModal reports whether any overlay modal is currently open.
func (m *AppModel) HasActiveModal() bool {
	return m.formModal != nil ||
		m.confirmModal != nil ||
		m.choiceModal != nil ||
		m.viewerModal != nil ||
		m.paletteModal != nil
}

// Init kicks off initial data loads and connects to the live WebSocket event stream.
func (m *AppModel) Init() tea.Cmd {
	if m.client == nil {
		return nil
	}
	return tea.Batch(
		m.connectWSCmd(),
		m.loadStatusCmd(),
		m.loadSubsCmd(),
		m.loadUAOptionsCmd(),
		m.loadGroupsCmd(),
		m.loadNodesCmd(),
		m.loadPoolsCmd(),
		m.loadBindingsCmd(),
		m.loadSettingsCmd(),
		m.updateCmd(model.UpdateRequest{Action: "status"}),
		m.loadExportTargetsCmd(),
		m.loadLogsCmd(),
		m.loadConnsCmd(),
	)
}

// Update handles all Bubble Tea messages (keys, mouse, resize, API results, WebSocket events).
func (m *AppModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		return m, nil

	case toastTickMsg:
		if !m.toast.Active(time.Now()) {
			m.toast = components.Toast{}
		}
		return m, nil

	case wsConnectedMsg:
		m.wsEvents = msg.events
		m.wsErrs = msg.errs
		m.wsConnected = true
		return m, m.waitForEventCmd()

	case wsEventMsg:
		cmd := m.handleWSEvent(msg.event)
		return m, tea.Batch(cmd, m.waitForEventCmd())

	case wsClosedMsg:
		m.wsConnected = false
		m.wsEvents = nil
		m.wsErrs = nil
		if m.opts.DataDir != "" && !m.quitting {
			m.client = nil
			return m, m.reconnectDaemonCmd()
		}
		return m, nil

	case daemonReconnectedMsg:
		if m.quitting {
			return m, nil
		}
		if msg.client == nil {
			return m, m.reconnectDaemonCmd()
		}
		m.client = msg.client
		m.opts.Runtime = msg.runtime
		return m, m.Init()

	// --- Data load responses ---
	case statusLoadedMsg:
		if msg.err == nil {
			m.status = msg.status
		}
		return m, nil

	case updateResultMsg:
		return m, m.handleUpdateResult(msg)

	case subsLoadedMsg:
		if msg.err == nil {
			m.subs = msg.subs
			m.subCursor = ClampCursor(m.subCursor, len(m.subs))
		} else {
			return m, m.setToast(components.ToastError, m.tr("Load subscriptions failed: ", "加载订阅失败: ")+msg.err.Error())
		}
		return m, nil

	case uaOptionsLoadedMsg:
		if msg.err == nil {
			m.uaOptions = msg.opts
		}
		return m, nil

	case groupsLoadedMsg:
		if msg.err == nil {
			m.groups = msg.groups
			m.groupCursor = ClampCursor(m.groupCursor, len(m.groups))
		}
		return m, nil

	case nodesLoadedMsg:
		if msg.err == nil {
			m.nodes = msg.nodes
			m.nodeCursor = ClampCursor(m.nodeCursor, len(m.nodes))
		}
		return m, nil

	case poolsLoadedMsg:
		if msg.err == nil {
			m.pools = msg.pools
			m.poolCursor = ClampCursor(m.poolCursor, len(m.pools))
		}
		return m, nil

	case bindingsLoadedMsg:
		if msg.err == nil {
			m.bindings = msg.bindings
			m.bindingCursor = ClampCursor(m.bindingCursor, len(m.visibleBindings()))
		}
		return m, nil

	case logsLoadedMsg:
		if msg.err == nil {
			m.logs = msg.logs
			if !m.logPaused {
				m.logScroll = max(0, len(m.logs)-1)
			}
		}
		return m, nil

	case connsLoadedMsg:
		if msg.err == nil {
			m.conns = msg.conns
			m.connCursor = ClampCursor(m.connCursor, len(m.conns))
		}
		return m, nil

	case settingsLoadedMsg:
		if msg.err == nil {
			m.settings = msg.settings
		}
		return m, nil

	case exportTargetsLoadedMsg:
		if msg.err == nil {
			m.exportTargets = msg.targets
			m.exportTargetCursor = ClampCursor(m.exportTargetCursor, len(m.exportTargets))
		}
		return m, nil

	// --- Action / preview / probe results ---
	case actionResultMsg:
		var cmds []tea.Cmd
		if msg.err != nil {
			if m.formModal != nil {
				m.formModal.ErrorMsg = msg.err.Error()
			}
			cmds = append(cmds, m.setToast(components.ToastError, msg.err.Error()))
		} else {
			if msg.updatedSettings != nil {
				m.settings = *msg.updatedSettings
			}
			if msg.closeForm {
				m.formModal = nil
			}
			if msg.toast != "" {
				lvl := msg.toastLevel
				if lvl == components.ToastInfo {
					lvl = components.ToastSuccess
				}
				cmds = append(cmds, m.setToast(lvl, msg.toast))
			}
		}
		if msg.reload != reloadNone {
			cmds = append(cmds, m.reloadCmd(msg.reload))
		}
		return m, tea.Batch(cmds...)

	case filterPreviewResultMsg:
		if m.formModal != nil && m.formModal.ID == msg.formID {
			m.formModal.PreviewLoading = false
			if msg.err != nil {
				m.formModal.PreviewErr = msg.err.Error()
				m.formModal.PreviewLines = nil
			} else if msg.resp != nil {
				m.formModal.PreviewErr = ""
				lines := []string{
					m.trf("Total: %d   Matched: %d   Excluded: %d", "总计: %d   匹配: %d   排除: %d", msg.resp.Total, msg.resp.Matched, msg.resp.Excluded),
				}
				for _, item := range msg.resp.Items {
					lines = append(lines, fmt.Sprintf("• [%s] %s (%s:%d)", item.Type, item.Name, item.Server, item.ServerPort))
				}
				m.formModal.PreviewLines = lines
			}
		}
		return m, nil

	case groupPreviewResultMsg:
		if m.formModal != nil && m.formModal.ID == msg.formID {
			m.formModal.PreviewLoading = false
			if msg.err != nil {
				m.formModal.PreviewErr = msg.err.Error()
				m.formModal.PreviewLines = nil
			} else {
				m.formModal.PreviewErr = ""
				lines := []string{m.trf("Matched %d nodes:", "匹配 %d 个节点:", len(msg.nodes))}
				for _, n := range msg.nodes {
					lat := "-"
					if n.LatencyMS > 0 {
						lat = fmt.Sprintf("%dms", n.LatencyMS)
					}
					lines = append(lines, fmt.Sprintf("• [%s] %s (%s)", n.Type, n.DisplayName(), lat))
				}
				m.formModal.PreviewLines = lines
			}
		}
		return m, nil

	case autoGroupPreviewResultMsg:
		if m.formModal != nil && m.formModal.ID == msg.formID {
			m.formModal.PreviewLoading = false
			if msg.err != nil {
				m.formModal.PreviewErr = msg.err.Error()
				m.formModal.PreviewLines = nil
			} else if msg.res != nil {
				m.formModal.PreviewErr = ""
				lines := []string{m.trf("Dry-run: would create %d groups (skip %d existing):", "预演: 将创建 %d 个分组 (跳过 %d 个已存在):", msg.res.Created, msg.res.Skipped)}
				for _, g := range msg.res.Groups {
					lines = append(lines, m.trf("• %s [%s] (%d matched)", "• %s [%s] (%d 匹配)", g.Name, g.Type, g.MatchedCount))
				}
				m.formModal.PreviewLines = lines
			}
		}
		return m, nil

	case poolPreviewResultMsg:
		if m.formModal != nil && m.formModal.ID == msg.formID {
			m.formModal.PreviewLoading = false
			if msg.err != nil {
				m.formModal.PreviewErr = msg.err.Error()
				m.formModal.PreviewLines = nil
			} else if msg.res != nil {
				m.formModal.PreviewErr = ""
				lines := []string{m.trf("Planned Bindings: %d", "计划生成端口绑定: %d", msg.res.PlannedCount)}
				if len(msg.res.SkippedPorts) > 0 {
					lines = append(lines, m.trf("Skipped busy ports: %v", "跳过已占用端口: %v", msg.res.SkippedPorts))
				}
				for _, w := range msg.res.Warnings {
					lines = append(lines, "⚠ "+w)
				}
				for _, b := range msg.res.Bindings {
					lines = append(lines, fmt.Sprintf("• %s:%d [%s] -> %s", b.Listen, b.Port, b.Protocol, b.TargetName))
				}
				m.formModal.PreviewLines = lines
			}
		}
		return m, nil

	case syncHistoryLoadedMsg:
		if msg.err != nil {
			return m, m.setToast(components.ToastError, m.tr("Load sync history failed: ", "加载同步历史失败: ")+msg.err.Error())
		}
		lines := make([]string, 0, len(msg.items)+2)
		lines = append(lines, styleTableHeader.Render(
			PadRight(m.tr("Time", "时间"), 15)+" "+
				PadRight(m.tr("Status", "状态"), 8)+" "+
				PadLeft(m.tr("Parsed", "解析"), 7)+" "+
				PadLeft(m.tr("Filt", "过滤"), 6)+" "+
				PadLeft(m.tr("+Add", "+增"), 6)+" "+
				PadLeft(m.tr("-Rem", "-删"), 6)+" "+
				PadRight(m.tr("Error", "错误"), 36),
		))
		for _, h := range msg.items {
			ts := FormatTimeShort(h.StartedAt)
			errText := h.ErrorMessage
			if errText == "" {
				errText = "-"
			}
			row := PadRight(ts, 15) + " " +
				FormatSyncStatus(h.Status, 8) + " " +
				PadLeft(fmt.Sprintf("%d", h.ParsedCount), 7) + " " +
				PadLeft(fmt.Sprintf("%d", h.FilteredCount), 6) + " " +
				PadLeft(fmt.Sprintf("+%d", h.AddedCount), 6) + " " +
				PadLeft(fmt.Sprintf("-%d", h.RemovedCount), 6) + " " +
				PadRight(errText, 36)
			lines = append(lines, row)
		}
		if len(msg.items) == 0 {
			lines = append(lines, styleMuted.Render(m.tr("No sync history recorded yet.", "暂无同步历史记录。")))
		}
		m.viewerModal = m.newTextViewerModal(
			m.tr("Subscription Sync History", "订阅同步历史"),
			msg.subName,
			lines,
		)
		return m, nil

	case nodeURICopiedMsg:
		if msg.err != nil {
			return m, m.setToast(components.ToastError, m.tr("Encode URI failed: ", "生成节点链接失败: ")+msg.err.Error())
		}
		clipMsg, ok := m.copyToClipboard(m.trf("node URI (%s)", "节点链接 (%s)", msg.nodeName), msg.uri)
		lvl := components.ToastSuccess
		if !ok {
			lvl = components.ToastWarn
		}
		return m, m.setToast(lvl, clipMsg)

	case probeFinishedMsg:
		m.progress.Active = false
		if msg.err != nil {
			return m, tea.Batch(
				m.setToast(components.ToastError, m.tr("Probe failed: ", "探测失败: ")+msg.err.Error()),
				m.reloadCmd(msg.reload),
			)
		}
		summary := ""
		if msg.summary != nil {
			summary = m.trf("Probe (%s) done: %d/%d succeeded (%d failed)", "探测 (%s) 完成: 成功 %d/%d (失败 %d)",
				msg.summary.Mode, msg.summary.Succeeded, msg.summary.Total, msg.summary.Failed)
		} else {
			summary = m.tr("Probe finished", "探测完成")
		}
		return m, tea.Batch(
			m.setToast(components.ToastSuccess, summary),
			m.reloadCmd(msg.reload),
		)

	case exportFinishedMsg:
		if msg.err != nil {
			if m.formModal != nil {
				m.formModal.ErrorMsg = msg.err.Error()
			}
			return m, m.setToast(components.ToastError, m.tr("Export failed: ", "导出失败: ")+msg.err.Error())
		}
		m.formModal = nil
		dest := m.tr("in-memory", "内存中")
		if msg.resp != nil && msg.resp.FilePath != "" {
			dest = msg.resp.FilePath
		}
		rows := 0
		if msg.resp != nil {
			rows = msg.resp.RowCount
		}
		note := m.trf("Exported %d rows -> %s", "已导出 %d 条记录 -> %s", rows, dest)
		if msg.savedAutoTarget {
			note += m.tr(" (saved as Auto-Export target)", "（已保存为自动导出目标）")
		}
		return m, tea.Batch(
			m.setToast(components.ToastSuccess, note),
			m.reloadCmd(reloadStatus|reloadExportTargets),
		)

	case regionalLaunchFinishedMsg:
		m.progress.Active = false
		if msg.err != nil {
			if m.formModal != nil && m.formModal.ID == "pool.start_regions" {
				m.formModal.ErrorMsg = msg.err.Error()
			}
			return m, tea.Batch(
				m.setToast(components.ToastError, m.tr("Start regional proxies failed: ", "按地区启动代理失败: ")+msg.err.Error()),
				m.reloadCmd(reloadStatus|reloadSubs|reloadGroups|reloadNodes|reloadPools|reloadBindings),
			)
		}
		m.formModal = nil
		m.activeTab = TabProxies
		proto := nonEmpty(msg.protocol, "mixed")
		var note string
		level := components.ToastSuccess
		if msg.res != nil {
			note = m.trf(
				"Regional %s ready: %d group(s) matched, %d pool(s) created / %d updated, %d active %s port(s)",
				"按地区 %s 代理已就绪: 匹配 %d 个分组，新建 %d / 更新 %d 个代理池，共 %d 个活跃 %s 端口",
				proto, msg.res.GroupsMatched, msg.res.PoolsCreated, msg.res.PoolsUpdated, msg.res.TotalBindings, proto,
			)
			if msg.res.ExportedPath != "" {
				note += m.trf(" | CSV: %s", " | 已导出 CSV: %s", msg.res.ExportedPath)
			}
			if len(msg.res.Warnings) > 0 {
				level = components.ToastWarn
				note += m.trf(" | %d warning(s): %s", " | %d 项警告：%s", len(msg.res.Warnings), msg.res.Warnings[0])
			}
		} else {
			note = m.tr("Regional proxies started", "按地区代理已启动")
		}
		return m, tea.Batch(
			m.setToast(level, note),
			m.reloadCmd(reloadStatus|reloadSubs|reloadGroups|reloadNodes|reloadPools|reloadBindings),
		)

	case stopDaemonDoneMsg:
		m.quitting = true
		m.Close()
		return m, tea.Quit

	// --- Mouse input (Tab switching & wheel scroll) ---
	case tea.MouseMsg:
		if m.HasActiveModal() {
			return m, nil
		}
		return m.handleMouse(msg)

	// --- Keyboard input ---
	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	return m, nil
}

func (m *AppModel) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
		// Tab bar sits on Y == 2 (below the 2-line header)
		if msg.Y == 2 {
			for _, r := range m.tabRegions {
				if msg.X >= r.start && msg.X <= r.end {
					return m.switchTab(r.tab)
				}
			}
		}
	}
	return m, nil
}

func (m *AppModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// 1. Active overlays consume keys exclusively.
	if m.paletteModal != nil {
		res := m.paletteModal.Update(msg)
		if res.Done {
			m.paletteModal = nil
			if !res.Canceled && res.OptionID != "" {
				return m.executeCommand(res.OptionID)
			}
		}
		return m, nil
	}
	if m.viewerModal != nil {
		if m.viewerModal.Update(msg, m.height-10) {
			m.viewerModal = nil
		}
		return m, nil
	}
	if m.choiceModal != nil {
		res := m.choiceModal.Update(msg)
		if res.Done {
			cm := m.choiceModal
			m.choiceModal = nil
			if !res.Canceled {
				return m.handleChoiceResult(cm, res.OptionID)
			}
		}
		return m, nil
	}
	if m.confirmModal != nil {
		res := m.confirmModal.Update(msg)
		switch res {
		case components.ConfirmAccepted:
			cm := m.confirmModal
			m.confirmModal = nil
			return m.handleConfirmAccepted(cm)
		case components.ConfirmCanceled:
			m.confirmModal = nil
		}
		return m, nil
	}
	if m.formModal != nil {
		action := m.formModal.Update(msg)
		switch action {
		case components.FormActionCancel:
			m.formModal = nil
			return m, nil
		case components.FormActionPreview:
			return m.handleFormPreview(m.formModal)
		case components.FormActionSubmit:
			return m.handleFormSubmit(m.formModal)
		}
		return m, nil
	}

	// 2. Inline search inputs in Nodes or Logs views take precedence over global shortcuts.
	if m.activeTab == TabNodes && m.nodeSearchActive {
		return m.handleNodeSearchKey(msg)
	}
	if m.activeTab == TabLogs && m.logSearchActive {
		return m.handleLogSearchKey(msg)
	}

	// 3. Global shortcuts.
	switch msg.String() {
	case "ctrl+p":
		m.openCommandPalette()
		return m, nil
	case "?":
		m.openHelpModal()
		return m, nil
	case "q", "ctrl+c":
		return m.triggerQuit()
	case "1":
		return m.switchTab(TabSubs)
	case "2":
		return m.switchTab(TabGroups)
	case "3":
		return m.switchTab(TabNodes)
	case "4":
		return m.switchTab(TabProxies)
	case "5":
		return m.switchTab(TabLogs)
	case "6":
		return m.switchTab(TabConns)
	case "7":
		return m.switchTab(TabSettings)
	case "tab":
		return m.switchTab(TabID((int(m.activeTab) + 1) % tabCount))
	case "shift+tab":
		return m.switchTab(TabID((int(m.activeTab) + tabCount - 1) % tabCount))
	case "F5":
		return m, m.reloadCmd(reloadAll)
	}

	// 4. Delegate to active tab view.
	switch m.activeTab {
	case TabSubs:
		return m.handleSubsKey(msg)
	case TabGroups:
		return m.handleGroupsKey(msg)
	case TabNodes:
		return m.handleNodesKey(msg)
	case TabProxies:
		return m.handleProxiesKey(msg)
	case TabLogs:
		return m.handleLogsSubViewKey(msg)
	case TabConns:
		return m.handleConnsSubViewKey(msg)
	case TabSettings:
		return m.handleSettingsSubViewKey(msg)
	}
	return m, nil
}

func (m *AppModel) switchTab(tab TabID) (tea.Model, tea.Cmd) {
	m.activeTab = tab
	if m.client == nil {
		return m, nil
	}
	switch tab {
	case TabSubs:
		return m, m.loadSubsCmd()
	case TabGroups:
		return m, m.loadGroupsCmd()
	case TabNodes:
		return m, m.loadNodesCmd()
	case TabProxies:
		return m, tea.Batch(m.loadPoolsCmd(), m.loadBindingsCmd())
	case TabLogs:
		return m, m.loadLogsCmd()
	case TabConns:
		return m, m.loadConnsCmd()
	case TabSettings:
		return m, tea.Batch(m.loadSettingsCmd(), m.loadExportTargetsCmd())
	}
	return m, nil
}

// View renders the complete full-screen terminal interface.
func (m *AppModel) View() string {
	if m.quitting {
		return ""
	}
	w := m.width
	if w < 60 {
		w = 60
	}
	h := m.height
	if h < 18 {
		h = 18
	}

	header := m.renderHeader(w)
	tabBar := m.renderTabBar(w)
	footer := m.renderFooter(w)

	toastLine := ""
	toastLines := 0
	if m.toast.Active(time.Now()) {
		toastLine = components.RenderToast(m.toast, w)
		toastLines = 1
	}

	// Calculate body height: total - header(2) - tabBar(1) - toast(0|1) - footer(1)
	bodyH := h - 4 - toastLines
	if bodyH < 8 {
		bodyH = 8
	}

	var body string
	switch m.activeTab {
	case TabSubs:
		body = m.renderSubsView(w, bodyH)
	case TabGroups:
		body = m.renderGroupsView(w, bodyH)
	case TabNodes:
		body = m.renderNodesView(w, bodyH)
	case TabProxies:
		body = m.renderProxiesView(w, bodyH)
	case TabLogs:
		body = m.renderLogsSubView(w, bodyH)
	case TabConns:
		body = m.renderConnsSubView(w, bodyH)
	case TabSettings:
		body = m.renderSettingsSubView(w, bodyH)
	}

	// Ensure body occupies exact height so footer stays pinned at the bottom.
	body = lipgloss.NewStyle().Width(w).Height(bodyH).MaxHeight(bodyH).Render(body)

	// If an overlay modal is open, render it centered over the body viewport.
	var modalStr string
	switch {
	case m.paletteModal != nil:
		modalStr = m.paletteModal.View(w, h)
	case m.viewerModal != nil:
		modalStr = m.viewerModal.View(w, h)
	case m.choiceModal != nil:
		modalStr = m.choiceModal.View(w)
	case m.confirmModal != nil:
		modalStr = m.confirmModal.View(w)
	case m.formModal != nil:
		modalStr = m.formModal.View(w, h)
	}

	if modalStr != "" {
		body = lipgloss.Place(w, bodyH, lipgloss.Center, lipgloss.Center, modalStr)
	}

	parts := []string{header, tabBar, body}
	if toastLine != "" {
		parts = append(parts, toastLine)
	}
	parts = append(parts, footer)
	return strings.Join(parts, "\n")
}

// renderHeader renders the compact 2-line global status header.
func (m *AppModel) renderHeader(w int) string {
	// Line 1: sub2proxy | CORE status + version | PORTS alive/total | Speed ↑/↓ | CONNS
	corePrefix := styleHeaderDim.Render(m.tr("CORE: ", "核心: "))
	coreBadge := corePrefix + styleStopped.Render(m.tr("○ STOPPED", "○ 已停止"))
	if m.status.CoreRunning {
		ver := m.status.CoreVersion
		if ver != "" {
			coreBadge = corePrefix + styleRunning.Render(m.tr("● RUNNING", "● 运行中")) + " " + styleHeaderDim.Render(ver)
		} else {
			coreBadge = corePrefix + styleRunning.Render(m.tr("● RUNNING", "● 运行中"))
		}
	}
	if m.status.CoreError != "" && !m.status.CoreRunning {
		coreBadge += " " + styleErr.Render("("+Truncate(m.status.CoreError, 24)+")")
	}

	portsStr := styleHeaderDim.Render(m.tr("PORTS: ", "端口: ")) +
		styleHeaderValue.Render(fmt.Sprintf("%d/%d", m.status.AliveBindingCount, m.status.BindingCount))
	speedStr := styleHeaderDim.Render(m.tr("SPEED: ", "速率: ")) +
		styleOK.Render("↑"+FormatSpeed(m.status.UploadRate)) + " " +
		styleCyan.Render("↓"+FormatSpeed(m.status.DownloadRate))
	connsStr := styleHeaderDim.Render(m.tr("CONNS: ", "连接: ")) +
		styleHeaderValue.Render(fmt.Sprintf("%d", m.status.ActiveConnections))

	wsTag := styleMuted.Render("WS:○")
	if m.wsConnected {
		wsTag = styleOK.Render("WS:●")
	}

	line1 := styleBrand.Render("sub2proxy") + "  " + coreBadge + "  │  " + portsStr + "  │  " + speedStr + "  │  " + connsStr + "  " + wsTag

	// Line 2: AUTO-EXPORT status | FEED status | Active progress indicator
	expPrefix := styleHeaderDim.Render(m.tr("AUTO-EXPORT: ", "自动导出: "))
	expStr := expPrefix + styleMuted.Render(m.tr("none", "无"))
	if m.status.LastExportPath != "" {
		expStr = expPrefix +
			styleHeaderValue.Render(Truncate(m.status.LastExportPath, 28)) +
			styleHeaderDim.Render(" ("+FormatTimeShort(m.status.LastExportAt)+")")
	} else if len(m.exportTargets) > 0 {
		expStr = expPrefix +
			styleOK.Render(m.trf("%d target(s)", "%d 个目标", len(m.exportTargets)))
	}

	feedPrefix := styleHeaderDim.Render(m.tr("FEED: ", "Feed 接口: "))
	feedStr := feedPrefix + styleMuted.Render(m.tr("OFF", "关闭"))
	if m.status.FeedAPIEnabled || m.settings.FeedAPIEnabled {
		listen := m.status.FeedAPIListen
		if listen == "" {
			listen = m.settings.FeedAPIListen
		}
		feedStr = feedPrefix + styleOK.Render(m.tr("ON ", "开启 ")+listen)
	}

	progStr := ""
	if m.progress.Active {
		progStr = "  │  " + components.RenderProgressBar(m.progress, 12)
	}

	line2 := " " + expStr + "  │  " + feedStr + progStr

	l1 := styleHeaderBg.Width(w).MaxWidth(w).Render(line1)
	l2 := styleHeaderBg.Width(w).MaxWidth(w).Render(line2)
	return l1 + "\n" + l2
}

// renderTabBar renders the clickable 7-tab flat navigation bar and records exact horizontal click hitboxes.
func (m *AppModel) renderTabBar(w int) string {
	type tabItem struct {
		id    TabID
		label string
	}
	var tabs []tabItem
	compact := w < 102
	if compact {
		tabs = []tabItem{
			{TabSubs, m.tr("[1]Subs", "[1]订阅")},
			{TabGroups, m.tr("[2]Grps", "[2]分组")},
			{TabNodes, m.tr("[3]Nodes", "[3]节点")},
			{TabProxies, m.tr("[4]Proxy", "[4]代理池")},
			{TabLogs, m.tr("[5]Logs", "[5]日志")},
			{TabConns, m.tr("[6]Conn", "[6]连接")},
			{TabSettings, m.tr("[7]Set", "[7]设置")},
		}
	} else {
		tabs = []tabItem{
			{TabSubs, m.trf("[1] Subs (%d)", "[1] 订阅 (%d)", len(m.subs))},
			{TabGroups, m.trf("[2] Groups (%d)", "[2] 分组 (%d)", len(m.groups))},
			{TabNodes, m.trf("[3] Nodes (%d)", "[3] 节点 (%d)", len(m.nodes))},
			{TabProxies, m.trf("[4] Proxies (%d)", "[4] 代理池 (%d)", len(m.bindings))},
			{TabLogs, m.trf("[5] Logs (%d)", "[5] 日志 (%d)", len(m.logs))},
			{TabConns, m.trf("[6] Conns (%d)", "[6] 连接 (%d)", len(m.conns))},
			{TabSettings, m.tr("[7] Settings", "[7] 设置")},
		}
	}

	m.tabRegions = m.tabRegions[:0]
	x := 0
	var rendered []string
	activeStyle := styleTabActive
	inactiveStyle := styleTabInactive
	if compact {
		activeStyle = activeStyle.Padding(0, 0)
		inactiveStyle = inactiveStyle.Padding(0, 0)
	}
	for _, t := range tabs {
		var seg string
		if t.id == m.activeTab {
			seg = activeStyle.Render(t.label)
		} else {
			seg = inactiveStyle.Render(t.label)
		}
		segW := lipgloss.Width(seg)
		m.tabRegions = append(m.tabRegions, tabRegion{tab: t.id, start: x, end: x + segW - 1})
		rendered = append(rendered, seg)
		x += segW + 1
	}

	row := strings.Join(rendered, " ")
	return lipgloss.NewStyle().Background(ColorBgDark).Width(w).MaxWidth(w).Render(row)
}

func (m *AppModel) renderFooter(w int) string {
	var hints string
	switch m.activeTab {
	case TabSubs:
		hints = m.tr(
			"[S]Start Regions [a]Add [e]Edit [m]Import [f]Filter [u/U]Sync/All [Space]Toggle [h]History [d]Del",
			"[S]按地区启动 [a]添加 [e]编辑 [m]导入 [f]过滤 [u/U]同步/全部 [Space]启停 [h]历史 [d]删除",
		)
	case TabGroups:
		hints = m.tr(
			"[S]Start Regions [A]AutoGroup [a]Add [e]Edit [g]Gateway [b]BatchPool [t]Test [Enter]Nodes [d]Del",
			"[S]按地区启动 [A]一键分组 [a]新建 [e]编辑 [g]网关 [b]批量池 [t]测速 [Enter]看节点 [d]删除",
		)
	case TabNodes:
		hints = m.tr(
			"[/]Search [f]Filter [s]Sort [Space/Ctrl+A]Sel [t/T]Delay [P]Ping [i]IP [p]Pin [b]Pool [Enter]Detail",
			"[/]搜索 [f]筛选 [s]排序 [Space/Ctrl+A]选 [t/T]测速 [P]Ping [i]出口 [p]固定端口 [b]建池 [Enter]详情",
		)
	case TabProxies:
		hints = m.tr(
			"[S]Start Regions [w]Pane [f]Scope [b]Batch [g]Gateway [a]Pin [e]Edit [R]Rebuild [v]Verify [x]Export [c]Copy [s]Auth [d]Del",
			"[S]按地区启动 [w]切窗 [f]范围 [b]批量池 [g]网关 [a]固定端口 [e]编辑 [R]重建 [v]验证 [x]导出 [c]复制 [s]密码 [d]删除",
		)
	case TabLogs:
		hints = m.tr(
			"[l]Level [/]Keyword [Space]Pause [C]Clear [r]Refresh",
			"[l]级别 [/]关键字 [Space]暂停 [C]清空 [r]刷新",
		)
	case TabConns:
		hints = m.tr(
			"[k]CloseConn [K]CloseAll [r]Refresh",
			"[k]断开连接 [K]全部断开 [r]刷新",
		)
	case TabSettings:
		hints = m.tr(
			"[w]Pane [e/Enter]Edit [a]AddExport [X]RunExport [r]Reload [B]Backup [S]StopDaemon",
			"[w]切窗 [e/Enter]编辑 [a]增导出 [X]执行导出 [r]重载 [B]备份 [S]停守护",
		)
	}

	global := m.tr("[Ctrl+P]Commands [?]Help [q]Quit", "[Ctrl+P]命令面板 [?]帮助 [q]退出")
	avail := w - DisplayWidth(global) - 4
	if avail < 10 {
		avail = 10
	}
	left := Truncate(hints, avail)
	pad := w - DisplayWidth(left) - DisplayWidth(global) - 2
	if pad < 1 {
		pad = 1
	}
	line := left + strings.Repeat(" ", pad) + styleFooterKey.Render(global)
	return styleFooter.Width(w).MaxWidth(w).Render(line)
}

// --- WebSocket event handling ---

func (m *AppModel) connectWSCmd() tea.Cmd {
	client := m.client
	ctx := m.ctx
	return func() tea.Msg {
		if client == nil {
			return wsClosedMsg{}
		}
		ev, errs := client.SubscribeEvents(ctx)
		return wsConnectedMsg{events: ev, errs: errs}
	}
}

func (m *AppModel) waitForEventCmd() tea.Cmd {
	evCh := m.wsEvents
	errCh := m.wsErrs
	if evCh == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case evt, ok := <-evCh:
			if !ok {
				var err error
				if errCh != nil {
					err = <-errCh
				}
				return wsClosedMsg{err: err}
			}
			return wsEventMsg{event: evt}
		case err, ok := <-errCh:
			if !ok {
				return wsClosedMsg{}
			}
			return wsClosedMsg{err: err}
		}
	}
}

func (m *AppModel) handleWSEvent(evt model.Event) tea.Cmd {
	dataMap := eventDataMap(evt.Data)
	switch evt.Type {
	case "update.state":
		return m.updateCmd(model.UpdateRequest{Action: "status"})
	case "traffic.tick":
		if v, ok := asInt64(dataMap["upload_rate"]); ok {
			m.status.UploadRate = v
		}
		if v, ok := asInt64(dataMap["download_rate"]); ok {
			m.status.DownloadRate = v
		}
		if v, ok := asInt64(dataMap["up"]); ok {
			m.status.UploadRate = v
		}
		if v, ok := asInt64(dataMap["down"]); ok {
			m.status.DownloadRate = v
		}
		if v, ok := asInt(dataMap["active_connections"]); ok {
			m.status.ActiveConnections = v
		}
		return nil

	case "core.state":
		if v, ok := dataMap["running"].(bool); ok {
			m.status.CoreRunning = v
		}
		if v, ok := dataMap["core_running"].(bool); ok {
			m.status.CoreRunning = v
		}
		if v, ok := dataMap["version"].(string); ok && v != "" {
			m.status.CoreVersion = v
		}
		if v, ok := dataMap["error"].(string); ok {
			m.status.CoreError = v
		}
		return m.reloadCmd(reloadStatus)

	case "subscription.sync":
		st, _ := dataMap["status"].(string)
		name, _ := dataMap["name"].(string)
		switch st {
		case "syncing":
			m.progress = components.ProgressState{
				Active: true,
				Label:  m.tr("Syncing", "正在同步"),
				Detail: name,
			}
			return m.reloadCmd(reloadSubs)
		case "ok":
			m.progress.Active = false
			return tea.Batch(
				m.setToast(components.ToastSuccess, m.trf("Subscription %q synced", "订阅 %q 同步完成", name)),
				m.reloadCmd(reloadStatus|reloadSubs|reloadNodes|reloadGroups),
			)
		case "error":
			m.progress.Active = false
			errStr, _ := dataMap["error"].(string)
			return tea.Batch(
				m.setToast(components.ToastError, m.trf("Sync %q failed: %s", "同步 %q 失败: %s", name, errStr)),
				m.reloadCmd(reloadSubs),
			)
		default:
			return m.reloadCmd(reloadSubs | reloadNodes | reloadStatus)
		}

	case "probe.progress":
		mode, _ := dataMap["mode"].(string)
		if mode == "" {
			mode = "probe"
		}
		completed, _ := asInt(dataMap["completed"])
		if completed == 0 {
			completed, _ = asInt(dataMap["done"])
		}
		total, _ := asInt(dataMap["total"])
		succeeded, _ := asInt(dataMap["succeeded"])
		failed, _ := asInt(dataMap["failed"])
		current, _ := dataMap["current"].(string)

		m.progress = components.ProgressState{
			Active:    total == 0 || completed < total,
			Label:     m.tr("Probe ", "探测 ") + mode,
			Completed: completed,
			Total:     total,
			Succeeded: succeeded,
			Failed:    failed,
			Detail:    current,
		}
		if total > 0 && completed >= total {
			return m.reloadCmd(reloadStatus | reloadNodes | reloadBindings | reloadGroups)
		}
		return nil

	case "pool.updated":
		return m.reloadCmd(reloadStatus | reloadPools | reloadBindings | reloadNodes)

	case "group.updated":
		return m.reloadCmd(reloadStatus | reloadGroups)

	case "node.updated":
		return m.reloadCmd(reloadStatus | reloadNodes | reloadGroups)

	case "export.done":
		if p, ok := dataMap["file_path"].(string); ok && p != "" {
			m.status.LastExportPath = p
		}
		if ts, ok := asInt64(dataMap["generated_at"]); ok && ts > 0 {
			m.status.LastExportAt = ts
		} else {
			m.status.LastExportAt = evt.Time
		}
		return tea.Batch(
			m.setToast(components.ToastSuccess, m.tr("Auto-export refreshed: ", "自动导出已刷新: ")+m.status.LastExportPath),
			m.reloadCmd(reloadStatus|reloadExportTargets),
		)

	case "log.entry":
		var entry model.LogEntry
		if raw, err := json.Marshal(evt.Data); err == nil {
			_ = json.Unmarshal(raw, &entry)
		}
		if entry.Time == 0 {
			entry.Time = evt.Time
		}
		if entry.Message != "" {
			m.logs = append(m.logs, entry)
			if len(m.logs) > 500 {
				m.logs = m.logs[len(m.logs)-500:]
			}
			if !m.logPaused {
				m.logScroll = max(0, len(m.logs)-1)
			}
		}
		return nil
	}
	return nil
}

func eventDataMap(v any) map[string]any {
	if v == nil {
		return nil
	}
	if mp, ok := v.(map[string]any); ok {
		return mp
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	default:
		return 0, false
	}
}

// --- Toast helper ---

func (m *AppModel) setToast(level components.ToastLevel, msg string) tea.Cmd {
	m.toast = components.Toast{
		Level:     level,
		Message:   msg,
		ExpiresAt: time.Now().Add(5 * time.Second),
	}
	return tea.Tick(5200*time.Millisecond, func(time.Time) tea.Msg {
		return toastTickMsg{}
	})
}

// --- Global Quit, Help & Command Palette ---

func (m *AppModel) triggerQuit() (tea.Model, tea.Cmd) {
	switch strings.ToLower(strings.TrimSpace(m.settings.TUIQuitBehavior)) {
	case "detach":
		m.quitting = true
		m.Close()
		return m, tea.Quit
	case "stop":
		if m.client != nil {
			client := m.client
			return m, func() tea.Msg {
				return stopDaemonDoneMsg{err: client.StopDaemon()}
			}
		}
		m.quitting = true
		m.Close()
		return m, tea.Quit
	default:
		m.choiceModal = m.newChoiceModal(
			"app.quit",
			m.tr("Quit sub2proxy TUI", "退出 sub2proxy TUI"),
			m.tr("Daemon proxy ports can stay running in the background after you detach.", "分离退出后，后台守护进程与本地代理端口可继续运行。"),
			[]components.ChoiceOption{
				{
					Key:         "d",
					ID:          "detach",
					Label:       m.tr("Detach (keep background proxies running)", "分离退出（保持后台代理运行）"),
					Description: m.tr("Recommended — keep daemon & local proxy ports alive", "推荐 — 保持守护进程和所有本地代理端口在线"),
				},
				{
					Key:         "s",
					ID:          "stop",
					Label:       m.tr("Stop Daemon & Quit", "停止守护进程并退出"),
					Description: m.tr("Shut down sing-box core and close all local proxy ports", "关闭 sing-box 核心并释放所有本地代理端口"),
					Danger:      true,
				},
				{
					Key:         "c",
					ID:          "cancel",
					Label:       m.tr("Cancel", "取消"),
					Description: m.tr("Stay in TUI", "留在 TUI 界面"),
				},
			},
			nil,
		)
		return m, nil
	}
}

func (m *AppModel) openHelpModal() {
	var lines []string
	if m.isZH() {
		lines = []string{
			styleCyan.Render("全局导航与弹窗"),
			"  1..7 / Tab / Shift+Tab / 鼠标点击  切换一级菜单（订阅 / 分组 / 节点 / 代理池 / 日志 / 连接 / 设置）",
			"  Ctrl+P                           打开模糊搜索命令面板（含中英文切换与全部操作）",
			"  ?                                打开 / 关闭此快捷键帮助",
			"  q / Ctrl+C                       退出确认（分离后台运行 vs 停止守护进程）",
			"  F5                               强制刷新全部视图数据",
			"",
			styleCyan.Render("[1] 订阅管理"),
			"  S                                一键按地区启动混合代理（自动过滤垃圾节点、地区建组并启动端口）",
			"  a / e                            添加 / 编辑订阅（URL/本地文件、UA 预设、定时同步、正则过滤）",
			"  m                                手动粘贴 / 本地文件导入（多行 URI / Base64 / Clash YAML）",
			"  f                                过滤预览弹窗（实时预览正则匹配与排除结果并保存）",
			"  u / U                            同步选中订阅 / 同步全部启用订阅",
			"  Space / h / d                    启用/禁用订阅 / 查看同步历史 / 删除订阅",
			"",
			styleCyan.Render("[2] 节点分组"),
			"  S                                一键按地区启动混合代理（按地区启动网关或批量端口池）",
			"  A                                一键智能分组向导（30+ 全球地区，支持 F2 预演）",
			"  a / e                            新建 / 编辑自定义四维过滤分组（支持 F2 实时预览节点）",
			"  g / b                            从选中分组创建网关端口 / 批量代理池向导",
			"  t / Enter / d                    分组延迟测速 / 跳转查看组内节点 / 删除分组",
			"",
			styleCyan.Render("[3] 节点工作台"),
			"  /  /  f  /  s                    实时搜索 / 多维筛选弹窗 / 切换排序方式",
			"  Space / Ctrl+A                   勾选当前节点 / 全选或取消全选当前列表",
			"  t / T / P / i                    延迟测速（选中/全部）/ TCP Ping / 出口 IP 探测",
			"  p / b                            固定单节点端口 / 从勾选节点创建批量代理池",
			"  Enter 或 D（再按 y）              展开/收起节点详情抽屉 / 复制节点分享链接",
			"  r / * / x / d                    重命名 / 收藏星标 / 启用或禁用 / 删除节点",
			"",
			styleCyan.Render("[4] 代理池与导出中心（支持多池共存）"),
			"  S                                一键按地区启动混合代理向导（gateway / batch 模式）",
			"  w / h / l                        在代理池列表与端口绑定列表之间切换焦点",
			"  f                                切换端口绑定显示范围（全部代理池 vs 仅当前选中池）",
			"  b / g / a                        批量代理池向导（F2 预览）/ 分组网关 / 固定单端口（自动避让冲突端口）",
			"  e / R / d                        编辑当前代理池或端口绑定 / 重建代理池 / 删除",
			"  v / i                            端到端端口可用性验证 / 出口 IP 与地区探测",
			"  x                                可视化导出（CSV / JSON / TXT / Env + 保存自动导出）",
			"  c / s                            复制代理地址、curl、PowerShell/Bash 环境变量 / 显隐密码",
			"",
			styleCyan.Render("[5] 日志 / [6] 连接 / [7] 设置"),
			"  [5] 日志: l / / / Space / C      切换日志级别 / 关键字过滤 / 暂停滚动 / 清空日志",
			"  [6] 连接: k / K / r              断开选中连接 / 断开全部连接 / 刷新连接列表",
			"  [7] 设置: w / e / Enter          切换窗格 / 打开完整设置表单 / 快捷切换（首行支持切换中英文）",
			"  自动导出与守护进程: a / X / d     添加导出目标 / 立即执行 / 删除；r=重载核心, B=备份库, S=停止守护",
		}
	} else {
		lines = []string{
			styleCyan.Render("GLOBAL NAVIGATION & OVERLAYS"),
			"  1..7 / Tab / Shift+Tab / Click   Switch tabs (Subs, Groups, Nodes, Proxies, Logs, Conns, Settings)",
			"  Ctrl+P                           Open fuzzy Command Palette (all actions + Switch Language)",
			"  ?                                Toggle this Help overlay",
			"  q / Ctrl+C                       Quit dialog (Detach vs Stop Daemon)",
			"  F5                               Force refresh all views",
			"",
			styleCyan.Render("[1] SUBSCRIPTIONS"),
			"  S                                Start Regional Mixed Proxies wizard (filter junk, group & launch)",
			"  a / e                            Add / Edit subscription (URL/File, UA presets, Cron, Regex)",
			"  m                                Manual / Local File import (paste multi-line URIs/Base64)",
			"  f                                Filter Preview modal (live regex match preview & save)",
			"  u / U                            Sync selected / Sync all subscriptions",
			"  Space / h / d                    Toggle enabled / View sync history / Delete",
			"",
			styleCyan.Render("[2] NODE GROUPS"),
			"  S                                Start Regional Mixed Proxies wizard (gateway or batch mode)",
			"  A                                AutoGroup Wizard (30+ global regions with dry-run preview)",
			"  a / e                            Create / Edit custom 4D-filter group (with live node preview)",
			"  g / b                            Create Group Gateway / Batch Pool Wizard from selected group",
			"  t / Enter / d                    Delay test group / Jump to group's nodes / Delete",
			"",
			styleCyan.Render("[3] NODES WORKBENCH"),
			"  /  /  f  /  s                    Live search / Filter modal / Cycle sort",
			"  Space / Ctrl+A                   Toggle select / Select or deselect all visible",
			"  t / T / P / i                    Delay test (selected / all) / TCP Ping / Exit IP probe",
			"  p / b                            Pin node to fixed port / Batch Pool Wizard from selection",
			"  Enter or D (then y)              Toggle Detail Drawer / Copy share URI",
			"  r / * / x / d                    Rename / Toggle favorite / Toggle enabled / Delete",
			"",
			styleCyan.Render("[4] PROXIES & EXPORT CENTER (MULTI-POOL)"),
			"  S                                Start Regional Mixed Proxies wizard (gateway / batch)",
			"  w / h / l                        Switch focus between Pools pane and Port Bindings pane",
			"  f                                Toggle Port Bindings scope (All Pools vs Selected Pool Only)",
			"  b / g / a                        Batch Pool Wizard (live preview) / Group Gateway / Pinned Port",
			"  e / R / d                        Edit focused pool or binding / Rebuild pool / Delete",
			"  v / i                            End-to-end verify ports / Probe Exit IP",
			"  x                                Visual Export modal (CSV/JSON/TXT/Env + Save Auto-Export)",
			"  c / s                            Copy URL/curl/PowerShell/Bash env / Toggle auth masking",
			"",
			styleCyan.Render("[5] LOGS / [6] CONNS / [7] SETTINGS"),
			"  [5] Logs: l / / / Space / C      Cycle level / Keyword search / Pause scroll / Clear logs",
			"  [6] Conns: k / K / r             Close selected / Close all / Refresh connections",
			"  [7] Settings: w / e / Enter      Switch pane / Full editor / Quick toggle (row 1: Language)",
			"  Auto-Export & Daemon: a / X / d  Add target / Run now / Delete; r=Reload, B=Backup, S=Stop",
		}
	}
	m.viewerModal = m.newTextViewerModal(
		m.tr("sub2proxy Keyboard Shortcuts & Guide", "sub2proxy 快捷键与使用指南"),
		m.tr("100% interactive TUI — every workflow runs directly via modals and wizards", "全交互式 TUI — 所有流程均可通过弹窗和向导完成"),
		lines,
	)
}

func (m *AppModel) openCommandPalette() {
	items := []components.CommandItem{
		{
			ID:       "system.toggle_language",
			Category: m.tr("System", "系统"),
			Title:    m.tr("Switch Language (EN / 中文)", "切换界面语言 / Switch Language (EN / 中文)"),
			Hint:     m.tr("Toggle English / Chinese immediately", "立即切换英文 / 中文界面"),
			Shortcut: "5 -> Enter",
		},
		{
			ID:       "pools.start_regions",
			Category: m.tr("Proxies", "代理池"),
			Title:    m.tr("Start Regional Mixed Proxies (Auto-Group & Launch)", "一键按地区分组并启动混合代理"),
			Hint:     m.tr("Filter junk, auto-group regions & start local mixed ports", "自动过滤垃圾节点、按地区分组并启动本地混合端口"),
			Shortcut: "1/2/4 -> S",
		},
		{ID: "sub.add", Category: m.tr("Subs", "订阅"), Title: m.tr("Add Subscription", "添加订阅"), Hint: m.tr("Create HTTP or file subscription", "添加远程 HTTP 或本地文件订阅"), Shortcut: "1 -> a"},
		{ID: "sub.import", Category: m.tr("Subs", "订阅"), Title: m.tr("Import Manual / File Nodes", "手动 / 文件导入节点"), Hint: m.tr("Paste URIs/Base64 or import local file", "粘贴节点链接/Base64 或导入本地文件"), Shortcut: "1 -> m"},
		{ID: "sub.sync_all", Category: m.tr("Subs", "订阅"), Title: m.tr("Sync All Subscriptions", "同步全部订阅"), Hint: m.tr("Fetch & update all enabled subscriptions", "拉取并更新所有已启用的订阅"), Shortcut: "1 -> U"},
		{ID: "group.auto", Category: m.tr("Groups", "分组"), Title: m.tr("AutoGroup Wizard", "一键智能分组向导"), Hint: m.tr("One-click region groups with dry-run preview", "按 30+ 地区自动分组，支持预演"), Shortcut: "2 -> A"},
		{ID: "group.add", Category: m.tr("Groups", "分组"), Title: m.tr("Create Custom Group", "新建自定义分组"), Hint: m.tr("4D filters + urltest/selector/fallback", "四维过滤 + urltest/selector/fallback"), Shortcut: "2 -> a"},
		{ID: "pool.batch", Category: m.tr("Proxies", "代理池"), Title: m.tr("Batch Pool Wizard", "批量代理池向导"), Hint: m.tr("Expand group/sub/nodes to local ports with preview", "将分组/订阅/节点展开为本地多端口"), Shortcut: "4 -> b"},
		{ID: "pool.gateway", Category: m.tr("Proxies", "代理池"), Title: m.tr("Create Group Gateway", "创建分组网关端口"), Hint: m.tr("Single HA port backed by a node group", "为节点分组暴露单一高可用本地端口"), Shortcut: "4 -> g"},
		{ID: "pool.pin", Category: m.tr("Proxies", "代理池"), Title: m.tr("Pin Node to Fixed Port", "固定节点到独立端口"), Hint: m.tr("Bind one node to a dedicated local port", "将单个节点永久绑定到指定本地端口"), Shortcut: "4 -> a"},
		{ID: "export.visual", Category: m.tr("Export", "导出"), Title: m.tr("Visual Export (CSV/JSON/TXT/Env)", "可视化导出代理列表"), Hint: m.tr("Export proxies & optionally save Auto-Export", "导出代理列表并可选保存自动导出目标"), Shortcut: "4 -> x"},
		{ID: "probe.verify_all", Category: m.tr("Probe", "探测"), Title: m.tr("Verify All Local Ports", "验证全部本地端口"), Hint: m.tr("End-to-end self-check on all proxy bindings", "对所有代理端口执行端到端自检"), Shortcut: "4 -> v"},
		{ID: "probe.delay_all", Category: m.tr("Probe", "探测"), Title: m.tr("Delay Test All Nodes", "全量节点延迟测速"), Hint: m.tr("Real proxy latency test via sing-box", "通过 sing-box 执行真实代理延迟测试"), Shortcut: "3 -> T"},
		{ID: "probe.tcping_all", Category: m.tr("Probe", "探测"), Title: m.tr("TCP Ping All Nodes", "全量节点 TCP Ping"), Hint: m.tr("Fast TCP reachability screening", "快速筛选 TCP 连通性"), Shortcut: "3 -> P"},
		{ID: "probe.exit_ip_all", Category: m.tr("Probe", "探测"), Title: m.tr("Probe Exit IP (All Bindings)", "探测全部端口出口 IP"), Hint: m.tr("Detect exit IP, country & ASN for proxies", "检测出口 IP、国家地区与 ASN 信息"), Shortcut: "4 -> i"},
		{ID: "system.reload", Category: m.tr("Daemon", "守护进程"), Title: m.tr("Reload sing-box Core", "热重载 sing-box 核心"), Hint: m.tr("Rebuild config & hot-reload proxy core", "重建配置并热重载代理核心"), Shortcut: "5 -> r"},
		{ID: "system.toggle_feed", Category: m.tr("System", "系统"), Title: m.tr("Toggle Local HTTP Feed API", "开关本地 HTTP Feed 接口"), Hint: m.tr("Enable/disable read-only /proxies.csv API", "启用或关闭只读 /proxies.csv 接口"), Shortcut: "5"},
		{ID: "system.backup", Category: m.tr("Daemon", "守护进程"), Title: m.tr("Backup SQLite Database", "备份 SQLite 数据库"), Hint: m.tr("Create a consistent SQLite backup file", "创建一致性的 WAL 安全数据库备份"), Shortcut: "5 -> B"},
		{ID: "system.settings", Category: m.tr("System", "系统"), Title: m.tr("Edit Global Settings", "编辑全局设置"), Hint: m.tr("Language, engine, listen, export_host, probe, feed", "语言、引擎、监听、导出主机、测速、Feed"), Shortcut: "5 -> e"},
		{ID: "system.logs", Category: m.tr("System", "系统"), Title: m.tr("View Live Logs", "查看实时日志"), Hint: m.tr("Open redacted runtime logs", "打开脱敏运行日志视图"), Shortcut: "5"},
		{ID: "system.conns", Category: m.tr("System", "系统"), Title: m.tr("View Active Connections", "查看活跃连接"), Hint: m.tr("Inspect or close active proxy connections", "检查或断开当前活跃代理连接"), Shortcut: "5"},
		{ID: "daemon.stop", Category: m.tr("Daemon", "守护进程"), Title: m.tr("Stop Daemon & Quit", "停止守护进程并退出"), Hint: m.tr("Shut down daemon process and close ports", "停止后台进程并关闭所有本地代理端口"), Shortcut: "q -> s"},
	}
	m.paletteModal = m.newPaletteModal(items)
}

func (m *AppModel) executeCommand(cmdID string) (tea.Model, tea.Cmd) {
	switch cmdID {
	case "system.toggle_language":
		return m, m.toggleLanguageCmd()
	case "pools.start_regions":
		var subID int64
		syncFirst := false
		if m.activeTab == TabSubs {
			syncFirst = true
			if sub := m.selectedSub(); sub != nil {
				subID = sub.ID
			}
		}
		m.openStartRegionalProxiesModal(subID, syncFirst)
	case "sub.add":
		m.activeTab = TabSubs
		m.openAddSubModal()
	case "sub.import":
		m.activeTab = TabSubs
		m.openManualImportModal()
	case "sub.sync_all":
		m.activeTab = TabSubs
		return m, m.syncAllSubsCmd()
	case "group.auto":
		m.activeTab = TabGroups
		m.openAutoGroupModal()
	case "group.add":
		m.activeTab = TabGroups
		m.openGroupModal(nil)
	case "pool.batch":
		m.activeTab = TabProxies
		m.openBatchPoolWizard("", 0, nil)
	case "pool.gateway":
		m.activeTab = TabProxies
		m.openGroupGatewayModal(0, "")
	case "pool.pin":
		m.activeTab = TabProxies
		m.openPinPortModal("", "")
	case "export.visual":
		m.activeTab = TabProxies
		m.openVisualExportModal()
	case "probe.verify_all":
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "verify", All: true}, reloadStatus|reloadBindings|reloadPools)
	case "probe.delay_all":
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "delay", All: true}, reloadStatus|reloadNodes|reloadGroups)
	case "probe.tcping_all":
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "tcping", All: true}, reloadStatus|reloadNodes)
	case "probe.exit_ip_all":
		return m, m.runProbeCmd(model.ProbeRequest{Mode: "exit_ip", All: true}, reloadStatus|reloadNodes|reloadBindings)
	case "system.reload":
		return m, m.reloadCoreCmd()
	case "system.toggle_feed":
		return m, m.toggleFeedAPICmd()
	case "system.backup":
		m.activeTab = TabSettings
		m.openBackupModal()
	case "system.settings":
		m.activeTab = TabSettings
		m.openSettingsFormModal()
	case "system.logs":
		m.activeTab = TabLogs
		return m, m.loadLogsCmd()
	case "system.conns":
		m.activeTab = TabConns
		return m, m.loadConnsCmd()
	case "daemon.stop":
		m.confirmModal = m.newConfirmModal(
			"daemon.stop",
			m.tr("Stop sub2proxy Daemon?", "停止 sub2proxy 守护进程？"),
			m.tr("This will stop the background daemon, shut down sing-box, and close all local proxy ports.", "此操作将停止后台守护进程、关闭 sing-box 核心并释放所有本地代理端口。"),
			true,
			nil,
		)
	}
	return m, nil
}

// --- Modal result dispatchers ---

func (m *AppModel) handleChoiceResult(cm *components.ChoiceModal, optionID string) (tea.Model, tea.Cmd) {
	switch cm.ID {
	case "app.quit":
		switch optionID {
		case "detach":
			m.quitting = true
			m.Close()
			return m, tea.Quit
		case "stop":
			if m.client != nil {
				client := m.client
				return m, func() tea.Msg {
					return stopDaemonDoneMsg{err: client.StopDaemon()}
				}
			}
			m.quitting = true
			m.Close()
			return m, tea.Quit
		}
	case "proxy.copy":
		if b, ok := cm.Payload.(model.PortBinding); ok {
			return m, m.copyBindingChoice(b, optionID)
		}
	}
	return m, nil
}

func (m *AppModel) handleConfirmAccepted(cm *components.ConfirmModal) (tea.Model, tea.Cmd) {
	switch cm.ID {
	case "sub.delete":
		if id, ok := cm.Payload.(int64); ok {
			return m, m.deleteSubCmd(id)
		}
	case "group.delete":
		if id, ok := cm.Payload.(int64); ok {
			return m, m.deleteGroupCmd(id)
		}
	case "node.delete":
		if uid, ok := cm.Payload.(string); ok {
			return m, m.deleteNodeCmd(uid)
		}
	case "pool.delete":
		if id, ok := cm.Payload.(int64); ok {
			return m, m.deletePoolCmd(id)
		}
	case "binding.delete":
		if id, ok := cm.Payload.(int64); ok {
			return m, m.deleteBindingCmd(id)
		}
	case "export_target.delete":
		if id, ok := cm.Payload.(int64); ok {
			return m, m.deleteExportTargetCmd(id)
		}
	case "settings.listen_warn":
		if s, ok := cm.Payload.(model.Settings); ok {
			return m, m.saveSettingsCmd(s, true)
		}
	case "update.install":
		return m, m.updateCmd(model.UpdateRequest{Action: model.UpdateInstall})
	case "daemon.stop":
		if m.client != nil {
			client := m.client
			return m, func() tea.Msg {
				return stopDaemonDoneMsg{err: client.StopDaemon()}
			}
		}
		m.quitting = true
		m.Close()
		return m, tea.Quit
	}
	return m, nil
}

func (m *AppModel) handleFormPreview(fm *components.FormModal) (tea.Model, tea.Cmd) {
	switch fm.ID {
	case "sub.filter", "sub.edit":
		return m, m.previewSubFilterCmd(fm)
	case "group.auto":
		return m, m.previewAutoGroupCmd(fm)
	case "group.add", "group.edit":
		return m, m.previewGroupCmd(fm)
	case "pool.batch":
		return m, m.previewBatchPoolCmd(fm)
	}
	return m, nil
}

func (m *AppModel) handleFormSubmit(fm *components.FormModal) (tea.Model, tea.Cmd) {
	switch fm.ID {
	case "update.mode":
		return m, m.updateCmd(model.UpdateRequest{Action: "mode", Mode: fm.String("mode")})
	case "sub.add", "sub.edit":
		return m, m.submitSubFormCmd(fm)
	case "sub.import":
		return m, m.submitManualImportCmd(fm)
	case "sub.filter":
		return m, m.submitSubFilterCmd(fm)
	case "group.auto":
		return m, m.submitAutoGroupCmd(fm)
	case "group.add", "group.edit":
		return m, m.submitGroupFormCmd(fm)
	case "node.filter":
		return m.applyNodeFilterForm(fm)
	case "node.rename":
		return m, m.submitNodeRenameCmd(fm)
	case "pool.start_regions":
		return m, m.submitStartRegionalProxiesCmd(fm)
	case "pool.batch":
		return m, m.submitBatchPoolCmd(fm)
	case "pool.gateway":
		return m, m.submitGroupGatewayCmd(fm)
	case "pool.pin":
		return m, m.submitPinPortCmd(fm)
	case "pool.edit":
		return m, m.submitEditPoolCmd(fm)
	case "binding.edit":
		return m, m.submitEditBindingCmd(fm)
	case "export.visual":
		return m, m.submitVisualExportCmd(fm)
	case "settings.edit":
		return m.submitSettingsForm(fm)
	case "settings.single":
		return m.submitSingleSettingForm(fm)
	case "export_target.add":
		return m, m.submitExportTargetCmd(fm)
	case "daemon.backup":
		return m, m.submitBackupDBCmd(fm)
	}
	return m, nil
}

type daemonReconnectedMsg struct {
	client  *control.Client
	runtime *model.RuntimeInfo
}

func (m *AppModel) reconnectDaemonCmd() tea.Cmd {
	ctx, dir := m.ctx, m.opts.DataDir
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		if ctx.Err() != nil {
			return nil
		}
		p := &paths.Paths{DataDir: dir}
		client, runtime, _ := control.DiscoverClient(p)
		return daemonReconnectedMsg{client: client, runtime: runtime}
	})
}

// --- Async data loaders ---

func (m *AppModel) reloadCmd(scope reloadScope) tea.Cmd {
	if m.client == nil || scope == reloadNone {
		return nil
	}
	var cmds []tea.Cmd
	if scope&reloadStatus != 0 {
		cmds = append(cmds, m.loadStatusCmd())
	}
	if scope&reloadSubs != 0 {
		cmds = append(cmds, m.loadSubsCmd())
	}
	if scope&reloadGroups != 0 {
		cmds = append(cmds, m.loadGroupsCmd())
	}
	if scope&reloadNodes != 0 {
		cmds = append(cmds, m.loadNodesCmd())
	}
	if scope&reloadPools != 0 {
		cmds = append(cmds, m.loadPoolsCmd())
	}
	if scope&reloadBindings != 0 {
		cmds = append(cmds, m.loadBindingsCmd())
	}
	if scope&reloadLogs != 0 {
		cmds = append(cmds, m.loadLogsCmd())
	}
	if scope&reloadConns != 0 {
		cmds = append(cmds, m.loadConnsCmd())
	}
	if scope&reloadSettings != 0 {
		cmds = append(cmds, m.loadSettingsCmd())
	}
	if scope&reloadExportTargets != 0 {
		cmds = append(cmds, m.loadExportTargetsCmd())
	}
	return tea.Batch(cmds...)
}

func (m *AppModel) loadStatusCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return statusLoadedMsg{}
		}
		st, err := c.Status()
		return statusLoadedMsg{status: st, err: err}
	}
}

func (m *AppModel) loadSubsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return subsLoadedMsg{}
		}
		subs, err := c.ListSubscriptions()
		return subsLoadedMsg{subs: subs, err: err}
	}
}

func (m *AppModel) loadUAOptionsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return uaOptionsLoadedMsg{}
		}
		opts, err := c.ListUserAgentOptions()
		return uaOptionsLoadedMsg{opts: opts, err: err}
	}
}

func (m *AppModel) loadGroupsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return groupsLoadedMsg{}
		}
		groups, err := c.ListGroups()
		return groupsLoadedMsg{groups: groups, err: err}
	}
}

func (m *AppModel) loadNodesCmd() tea.Cmd {
	c := m.client
	f := m.nodeFilter
	return func() tea.Msg {
		if c == nil {
			return nodesLoadedMsg{}
		}
		nodes, err := c.ListNodes(f)
		return nodesLoadedMsg{nodes: nodes, err: err}
	}
}

func (m *AppModel) loadPoolsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return poolsLoadedMsg{}
		}
		pools, err := c.ListPools()
		return poolsLoadedMsg{pools: pools, err: err}
	}
}

func (m *AppModel) loadBindingsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return bindingsLoadedMsg{}
		}
		bindings, err := c.ListBindings(0)
		return bindingsLoadedMsg{bindings: bindings, err: err}
	}
}

func (m *AppModel) loadLogsCmd() tea.Cmd {
	c := m.client
	lvl := m.logLevelFilter
	kw := m.logKeyword
	return func() tea.Msg {
		if c == nil {
			return logsLoadedMsg{}
		}
		logs, err := c.ListLogs(lvl, kw, 300)
		return logsLoadedMsg{logs: logs, err: err}
	}
}

func (m *AppModel) loadConnsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return connsLoadedMsg{}
		}
		conns, err := c.ListConnections()
		return connsLoadedMsg{conns: conns, err: err}
	}
}

func (m *AppModel) loadSettingsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return settingsLoadedMsg{}
		}
		s, err := c.GetSettings()
		return settingsLoadedMsg{settings: s, err: err}
	}
}

func (m *AppModel) loadExportTargetsCmd() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return exportTargetsLoadedMsg{}
		}
		t, err := c.ListExportTargets()
		return exportTargetsLoadedMsg{targets: t, err: err}
	}
}

func (m *AppModel) runProbeCmd(req model.ProbeRequest, reload reloadScope) tea.Cmd {
	c := m.client
	ctx := m.ctx
	discErr := m.daemonDisconnectedErr()
	m.progress = components.ProgressState{
		Active: true,
		Label:  m.tr("Probe ", "探测 ") + req.Mode,
		Detail: m.tr("starting...", "正在启动..."),
	}
	return func() tea.Msg {
		if c == nil {
			return probeFinishedMsg{err: discErr, reload: reload}
		}
		summary, err := c.RunProbe(ctx, req)
		return probeFinishedMsg{summary: summary, err: err, reload: reload}
	}
}
