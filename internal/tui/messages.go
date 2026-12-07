package tui

import (
	"sub2proxy/internal/model"
	"sub2proxy/internal/tui/components"
)

// --- Data load messages ---

type statusLoadedMsg struct {
	status model.DaemonStatus
	err    error
}

type subsLoadedMsg struct {
	subs []model.Subscription
	err  error
}

type uaOptionsLoadedMsg struct {
	opts []model.UserAgentOption
	err  error
}

type groupsLoadedMsg struct {
	groups []model.NodeGroup
	err    error
}

type nodesLoadedMsg struct {
	nodes []model.Node
	err   error
}

type poolsLoadedMsg struct {
	pools []model.ProxyPool
	err   error
}

type bindingsLoadedMsg struct {
	bindings []model.PortBinding
	err      error
}

type logsLoadedMsg struct {
	logs []model.LogEntry
	err  error
}

type connsLoadedMsg struct {
	conns []model.ConnectionInfo
	err   error
}

type settingsLoadedMsg struct {
	settings model.Settings
	err      error
}

type exportTargetsLoadedMsg struct {
	targets []model.ExportTarget
	err     error
}

// --- Action / Modal result messages ---

type actionResultMsg struct {
	toast           string
	toastLevel      components.ToastLevel
	err             error
	reload          reloadScope
	closeForm       bool
	updatedSettings *model.Settings
}

type reloadScope uint32

const (
	reloadNone reloadScope = 0
	reloadStatus reloadScope = 1 << iota
	reloadSubs
	reloadGroups
	reloadNodes
	reloadPools
	reloadBindings
	reloadLogs
	reloadConns
	reloadSettings
	reloadExportTargets
	reloadAll = reloadStatus | reloadSubs | reloadGroups | reloadNodes | reloadPools | reloadBindings | reloadSettings | reloadExportTargets
)

type filterPreviewResultMsg struct {
	formID string
	resp   *model.FilterPreviewResponse
	err    error
}

type groupPreviewResultMsg struct {
	formID string
	nodes  []model.Node
	err    error
}

type autoGroupPreviewResultMsg struct {
	formID string
	res    *model.AutoGroupResult
	err    error
}

type poolPreviewResultMsg struct {
	formID string
	res    *model.PoolPreviewResult
	err    error
}

type syncHistoryLoadedMsg struct {
	subName string
	items   []model.SyncHistory
	err     error
}

type nodeURICopiedMsg struct {
	nodeName string
	uri      string
	err      error
}

type probeFinishedMsg struct {
	summary *model.ProbeSummary
	err     error
	reload  reloadScope
}

type exportFinishedMsg struct {
	resp            *model.ExportResponse
	savedAutoTarget bool
	err             error
}

type regionalLaunchFinishedMsg struct {
	res      *model.RegionalLaunchResult
	protocol string
	err      error
}

type stopDaemonDoneMsg struct {
	err error
}

// --- WebSocket event & timer messages ---

type wsConnectedMsg struct {
	events <-chan model.Event
	errs   <-chan error
}

type wsEventMsg struct {
	event model.Event
}

type wsClosedMsg struct {
	err error
}

type toastTickMsg struct{}
