package tui

import (
	tea "github.com/charmbracelet/bubbletea"

	"sub2proxy/internal/model"
	"sub2proxy/internal/tui/components"
)

type updateResultMsg struct {
	action string
	status model.UpdateStatus
	err    error
}

func (m *AppModel) updateSettingRow() settingRow {
	state := m.updateStatus
	row := settingRow{
		key:   "update_mode",
		label: m.tr("Software Updates", "程序更新"),
		value: nonEmpty(state.Mode, "—"),
		hint:  m.tr("[u] Check now / [U] Install", "[u] 检查 / [U] 安装"),
	}
	switch {
	case state.InstalledVersion != "":
		row.value = state.InstalledVersion
		row.hint = m.tr("Installed; restart to activate", "已安装，重启后生效")
		if state.Restarting {
			row.hint = m.tr("Daemon restarting", "守护进程正在重启")
		}
	case state.Error != "":
		row.hint = m.tr("Last update failed; [u] to retry", "上次更新失败；[u] 重试")
	case state.Available:
		row.hint = m.tr("Available: ", "发现新版本：") + state.LatestVersion
	case state.CheckedAt != 0 && state.LatestVersion != "":
		row.hint = m.tr("Up to date: ", "最新稳定版：") + state.LatestVersion
	}
	return row
}

func (m *AppModel) openUpdateModeModal() {
	m.formModal = m.newFormModal(
		"update.mode",
		m.tr("Software Update Policy", "程序更新策略"),
		m.tr("Automatic installation can restart the background daemon.", "自动安装可能重启后台守护进程。"),
		[]*components.FormField{{
			Key: "mode", Label: m.tr("Update Mode", "更新模式"), Kind: components.FieldSelect,
			Value: nonEmpty(m.updateStatus.Mode, model.UpdateCheck),
			Options: []components.SelectOption{
				{Value: model.UpdateOff, Label: m.tr("Off", "关闭")},
				{Value: model.UpdateCheck, Label: m.tr("Check only", "仅自动检查")},
				{Value: model.UpdateInstall, Label: m.tr("Check and install automatically", "检查并自动安装")},
			},
		}},
	)
}

func (m *AppModel) updateCmd(req model.UpdateRequest) tea.Cmd {
	client, ctx, disconnected := m.client, m.ctx, m.daemonDisconnectedErr()
	return func() tea.Msg {
		if client == nil {
			return updateResultMsg{action: req.Action, err: disconnected}
		}
		status, err := client.RunUpdate(ctx, req)
		return updateResultMsg{action: req.Action, status: status, err: err}
	}
}

func (m *AppModel) handleUpdateResult(msg updateResultMsg) tea.Cmd {
	if msg.err != nil {
		if msg.action == "status" {
			return nil
		}
		if m.formModal != nil && m.formModal.ID == "update.mode" {
			m.formModal.ErrorMsg = msg.err.Error()
		}
		return m.setToast(components.ToastError, msg.err.Error())
	}

	previous, state := m.updateStatus, msg.status
	m.updateStatus = state
	switch msg.action {
	case "mode":
		if m.formModal != nil && m.formModal.ID == "update.mode" {
			m.formModal = nil
		}
		return m.setToast(components.ToastSuccess, m.tr("Update policy saved", "更新策略已保存"))
	case "status":
		if state.Mode == model.UpdateOff || !state.Available || (previous.Available && previous.LatestVersion == state.LatestVersion) {
			return nil
		}
	}
	switch {
	case state.Restarting:
		return m.setToast(components.ToastInfo, m.trf("Installed %s; daemon restarting", "已安装 %s，守护进程正在重启", state.InstalledVersion))
	case state.InstalledVersion != "":
		return m.setToast(components.ToastSuccess, m.trf("Installed %s; restart to activate", "已安装 %s，重启后生效", state.InstalledVersion))
	case state.Available:
		return m.setToast(components.ToastInfo, m.trf("Update available: %s", "发现新版本：%s", state.LatestVersion))
	default:
		return m.setToast(components.ToastSuccess, m.tr("No newer stable release", "当前无更新的稳定版"))
	}
}
