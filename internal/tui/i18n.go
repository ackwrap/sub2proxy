package tui

import (
	"fmt"
	"strings"

	"sub2proxy/internal/tui/components"
)

// isZH reports whether the active TUI language is Chinese ("zh").
// Any other value (including empty or "en") defaults to English.
func (m *AppModel) isZH() bool {
	return strings.EqualFold(strings.TrimSpace(m.settings.Language), "zh")
}

// tr returns zh when the active language is Chinese, otherwise en.
func (m *AppModel) tr(en, zh string) string {
	if m.isZH() {
		return zh
	}
	return en
}

// trf formats a localized string using fmt.Sprintf.
func (m *AppModel) trf(enFmt, zhFmt string, args ...any) string {
	return fmt.Sprintf(m.tr(enFmt, zhFmt), args...)
}

// newFormModal creates a FormModal with localized chrome labels and hints.
func (m *AppModel) newFormModal(id, title, subtitle string, fields []*components.FormField) *components.FormModal {
	fm := components.NewFormModal(id, title, subtitle, fields)
	fm.SubmitLabel = m.tr("Save (Ctrl+S)", "保存 (Ctrl+S)")
	fm.CancelLabel = m.tr("Cancel (Esc)", "取消 (Esc)")
	fm.PreviewLabel = m.tr("Preview (F2)", "预览 (F2)")
	fm.DefaultPreviewTitle = m.tr("Live Preview", "实时预览")
	fm.MoreAboveText = m.tr("  ▲ more fields above", "  ▲ 上方还有更多字段")
	fm.MoreBelowText = m.tr("  ▼ more fields below (Tab / ↓)", "  ▼ 下方还有更多字段 (Tab / ↓)")
	fm.LoadingText = m.tr("  Loading preview...", "  正在加载预览...")
	fm.MoreItemsFmt = m.tr("  ... and %d more", "  ... 另有 %d 项")
	fm.RequiredErrFmt = m.tr("%s is required", "%s 为必填项")
	fm.ToggleOnText = m.tr("[x] ON ", "[x] 开启")
	fm.ToggleOffText = m.tr("[ ] OFF", "[ ] 关闭")
	fm.SelectNoneText = m.tr("(none)", "(无)")
	if m.isZH() {
		fm.HelpText = "Tab/↑/↓ 切换  Space/←/→ 开关/切换  Ctrl+S 保存  Esc 取消"
	}
	return fm
}

// applyFormPreviewHelp sets the localized footer help hint for forms with preview enabled.
func (m *AppModel) applyFormPreviewHelp(fm *components.FormModal) {
	if m.isZH() {
		fm.HelpText = "Tab/↑/↓ 切换  F2/Ctrl+P 预览  Ctrl+S 保存  Esc 取消"
	} else {
		fm.HelpText = "Tab/↑/↓ Nav  F2/Ctrl+P Preview  Ctrl+S Save  Esc Cancel"
	}
}

// newConfirmModal creates a ConfirmModal with localized Confirm/Cancel buttons.
func (m *AppModel) newConfirmModal(id, title, message string, danger bool, payload any) *components.ConfirmModal {
	cm := components.NewConfirmModal(id, title, message, danger, payload)
	cm.ConfirmLabel = m.tr("Confirm (y)", "确认 (y)")
	cm.CancelLabel = m.tr("Cancel (n)", "取消 (n)")
	return cm
}

// newChoiceModal creates a ChoiceModal with localized navigation hint.
func (m *AppModel) newChoiceModal(id, title, subtitle string, options []components.ChoiceOption, payload any) *components.ChoiceModal {
	cm := components.NewChoiceModal(id, title, subtitle, options, payload)
	cm.FooterHint = m.tr("↑/↓ Navigate  Enter/Hotkey Select  Esc Cancel", "↑/↓ 选择  Enter/快捷键 执行  Esc 取消")
	return cm
}

// newTextViewerModal creates a TextViewerModal with localized chrome labels.
func (m *AppModel) newTextViewerModal(title, subtitle string, lines []string) *components.TextViewerModal {
	return &components.TextViewerModal{
		Title:         title,
		Subtitle:      subtitle,
		Lines:         lines,
		EmptyText:     m.tr("(No records)", "(暂无记录)"),
		LinesFmt:      m.tr("Lines %d-%d of %d", "第 %d-%d 行 / 共 %d 行"),
		ZeroLinesText: m.tr("0 lines", "0 行"),
		FooterHint:    m.tr("↑/↓ Scroll  PgUp/PgDn Page  Esc/Enter Close", "↑/↓ 滚动  PgUp/PgDn 翻页  Esc/Enter 关闭"),
	}
}

// newPaletteModal creates a PaletteModal with localized chrome labels.
func (m *AppModel) newPaletteModal(items []components.CommandItem) *components.PaletteModal {
	p := components.NewPaletteModal(items)
	p.Title = m.tr("Command Palette", "命令面板")
	p.EmptyText = m.tr("  No matching commands", "  没有匹配的命令")
	p.FooterFmt = m.tr("%d commands  ↑/↓ Navigate  Enter Run  Esc Close", "%d 个命令  ↑/↓ 选择  Enter 执行  Esc 关闭")
	return p
}

// copyToClipboard writes text to the OS clipboard and returns a localized toast message.
func (m *AppModel) copyToClipboard(label, text string) (string, bool) {
	if strings.TrimSpace(text) == "" {
		return m.tr("Nothing to copy", "没有可复制的内容"), false
	}
	if err := components.WriteClipboard(text); err != nil {
		preview := text
		if idx := strings.IndexByte(preview, '\n'); idx >= 0 {
			preview = preview[:idx] + " ..."
		}
		if len(preview) > 72 {
			preview = preview[:72] + "..."
		}
		return m.trf("Clipboard unavailable (%v) — %s: %s", "剪贴板不可用 (%v) — %s: %s", err, label, preview), false
	}
	return m.trf("Copied %s to clipboard", "已复制 %s 到剪贴板", label), true
}

// daemonDisconnectedErr returns a localized error when the control client is unavailable.
func (m *AppModel) daemonDisconnectedErr() error {
	return fmt.Errorf("%s", m.tr("daemon client not connected", "守护进程客户端未连接"))
}
