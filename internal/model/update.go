package model

const (
	UpdateOff     = "off"
	UpdateCheck   = "check"
	UpdateInstall = "install"
)

type UpdateRequest struct {
	Action string `json:"action"`
	Mode   string `json:"mode,omitempty"`
}

type UpdateStatus struct {
	Mode             string `json:"mode"`
	CurrentVersion   string `json:"current_version"`
	LatestVersion    string `json:"latest_version,omitempty"`
	CheckedAt        int64  `json:"checked_at,omitempty"`
	Available        bool   `json:"available"`
	InstalledVersion string `json:"installed_version,omitempty"`
	Restarting       bool   `json:"restarting,omitempty"`
	Error            string `json:"error,omitempty"`
}
