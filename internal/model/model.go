package model

// ParsedNode is the normalized output from subscription/URI parsers.
type ParsedNode struct {
	UID               string `json:"uid"`
	Name              string `json:"name"`
	Type              string `json:"type"`
	Server            string `json:"server"`
	ServerPort        int    `json:"server_port"`
	Raw               string `json:"raw"`
	RawJSON           string `json:"raw_json"`
	UnsupportedReason string `json:"unsupported_reason,omitempty"`
}

// UserAgentOption represents a preset User-Agent for fetching subscriptions.
type UserAgentOption struct {
	Label       string `json:"label"`
	Value       string `json:"value"`
	Description string `json:"description"`
}

// Subscription represents a remote URL, local file, or manual node source.
type Subscription struct {
	ID                int64  `json:"id"`
	Name              string `json:"name"`
	URL               string `json:"url"`
	SourceType        string `json:"source_type"` // http, file, manual
	UserAgent         string `json:"user_agent"`
	UseProxy          bool   `json:"use_proxy"`
	CronExpr          string `json:"cron_expr"`
	SyncMode          string `json:"sync_mode"` // off, interval, cron
	IncludeRegex      string `json:"include_regex"`
	ExcludeRegex      string `json:"exclude_regex"`
	Enabled           bool   `json:"enabled"`
	NodeCount         int    `json:"node_count"`
	AliveCount        int    `json:"alive_count"`
	TrafficUsedBytes  int64  `json:"traffic_used_bytes"`
	TrafficTotalBytes int64  `json:"traffic_total_bytes"`
	ExpireAt          int64  `json:"expire_at"`
	LastSyncAt        int64  `json:"last_sync_at"`
	LastSyncStatus    string `json:"last_sync_status"` // idle, syncing, ok, error
	LastSyncError     string `json:"last_sync_error"`
	CreatedAt         int64  `json:"created_at"`
	UpdatedAt         int64  `json:"updated_at"`
}

type SubscriptionRequest struct {
	Name         string `json:"name"`
	URL          string `json:"url"`
	SourceType   string `json:"source_type"`
	UserAgent    string `json:"user_agent"`
	UseProxy     bool   `json:"use_proxy"`
	CronExpr     string `json:"cron_expr"`
	SyncMode     string `json:"sync_mode"`
	IncludeRegex string `json:"include_regex"`
	ExcludeRegex string `json:"exclude_regex"`
	Enabled      *bool  `json:"enabled,omitempty"`
}

type ManualImportRequest struct {
	Name         string `json:"name"`
	Content      string `json:"content"`
	FilePath     string `json:"file_path"`
	IncludeRegex string `json:"include_regex"`
	ExcludeRegex string `json:"exclude_regex"`
}

type ManualImportResponse struct {
	SubscriptionID int64  `json:"subscription_id"`
	Imported       int    `json:"imported"`
	Skipped        int    `json:"skipped"`
	Warning        string `json:"warning,omitempty"`
}

type FilterPreviewRequest struct {
	SubscriptionID int64  `json:"subscription_id"`
	Content        string `json:"content"`
	IncludeRegex   string `json:"include_regex"`
	ExcludeRegex   string `json:"exclude_regex"`
}

type FilterPreviewResponse struct {
	Total    int          `json:"total"`
	Matched  int          `json:"matched"`
	Excluded int          `json:"excluded"`
	Items    []ParsedNode `json:"items"`
}

type SyncHistory struct {
	ID             int64  `json:"id"`
	SubscriptionID int64  `json:"subscription_id"`
	StartedAt      int64  `json:"started_at"`
	FinishedAt     int64  `json:"finished_at"`
	Status         string `json:"status"` // ok, error
	ParsedCount    int    `json:"parsed_count"`
	FilteredCount  int    `json:"filtered_count"`
	AddedCount     int    `json:"added_count"`
	RemovedCount   int    `json:"removed_count"`
	ErrorMessage   string `json:"error_message"`
}

// Node represents a persisted proxy node keyed by stable connection UID.
type Node struct {
	UID               string             `json:"uid"`
	SubscriptionID    int64              `json:"subscription_id"`
	SubscriptionName  string             `json:"subscription_name,omitempty"`
	Subscriptions     []NodeSubscription `json:"-"`
	Name              string             `json:"name"`
	CustomName        string             `json:"custom_name"`
	NameOverridden    bool               `json:"name_overridden"`
	Type              string             `json:"type"`
	Server            string             `json:"server"`
	ServerPort        int                `json:"server_port"`
	Raw               string             `json:"raw"`
	RawJSON           string             `json:"raw_json"`
	UnsupportedReason string             `json:"unsupported_reason"`
	Enabled           bool               `json:"enabled"`
	Favorite          bool               `json:"favorite"`
	Status            string             `json:"status"` // unknown, alive, dead
	LatencyMS         int                `json:"latency_ms"`
	LastTestedAt      int64              `json:"last_tested_at"`
	ExitIP            string             `json:"exit_ip"`
	ExitCountry       string             `json:"exit_country"`
	ExitASN           string             `json:"exit_asn"`
	ExitProbedAt      int64              `json:"exit_probed_at"`
	BoundPorts        []int              `json:"bound_ports,omitempty"`
	CreatedAt         int64              `json:"created_at"`
	UpdatedAt         int64              `json:"updated_at"`
}

type NodeSubscription struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	NodeName string `json:"node_name"`
}

func (n Node) DisplayName() string {
	if n.NameOverridden && n.CustomName != "" {
		return n.CustomName
	}
	return n.Name
}

type NodeFilter struct {
	SubscriptionID int64  `json:"subscription_id"`
	GroupID        int64  `json:"group_id"`
	Protocol       string `json:"protocol"`
	Status         string `json:"status"` // "", alive, dead, unknown
	Keyword        string `json:"keyword"`
	EnabledOnly    bool   `json:"enabled_only"`
	FavoriteOnly   bool   `json:"favorite_only"`
	SortBy         string `json:"sort_by"` // default, latency, name, type
}

type NodeUpdateRequest struct {
	CustomName *string `json:"custom_name,omitempty"`
	Enabled    *bool   `json:"enabled,omitempty"`
	Favorite   *bool   `json:"favorite,omitempty"`
}

// NodeGroup organizes nodes by 4D filters + manual overrides and schedules them.
type NodeGroup struct {
	RegionalSubscriptionID int64    `json:"-"`
	RegionalTemplate       string   `json:"-"`
	ID                     int64    `json:"id"`
	Name                   string   `json:"name"`
	Type                   string   `json:"type"` // urltest, selector, fallback
	FilterSubscriptions    string   `json:"filter_subscriptions"`
	FilterProtocols        string   `json:"filter_protocols"`
	FilterInclude          string   `json:"filter_include"`
	FilterExclude          string   `json:"filter_exclude"`
	PinnedNodeUIDs         []string `json:"pinned_node_uids"`
	ExcludedNodeUIDs       []string `json:"excluded_node_uids"`
	TestURL                string   `json:"test_url"`
	TestIntervalSec        int      `json:"test_interval_sec"`
	ToleranceMS            int      `json:"tolerance_ms"`
	Priority               int      `json:"priority"`
	Enabled                bool     `json:"enabled"`
	IsTemplate             bool     `json:"is_template"`
	MatchedCount           int      `json:"matched_count"`
	AliveCount             int      `json:"alive_count"`
	BoundPoolCount         int      `json:"bound_pool_count"`
	SelectedNodeUID        string   `json:"selected_node_uid,omitempty"`
	CreatedAt              int64    `json:"created_at"`
	UpdatedAt              int64    `json:"updated_at"`
}

type NodeGroupRequest struct {
	RegionalSubscriptionID int64    `json:"-"`
	RegionalTemplate       string   `json:"-"`
	Name                   string   `json:"name"`
	Type                   string   `json:"type"`
	FilterSubscriptions    string   `json:"filter_subscriptions"`
	FilterProtocols        string   `json:"filter_protocols"`
	FilterInclude          string   `json:"filter_include"`
	FilterExclude          string   `json:"filter_exclude"`
	PinnedNodeUIDs         []string `json:"pinned_node_uids"`
	ExcludedNodeUIDs       []string `json:"excluded_node_uids"`
	TestURL                string   `json:"test_url"`
	TestIntervalSec        int      `json:"test_interval_sec"`
	ToleranceMS            int      `json:"tolerance_ms"`
	Priority               int      `json:"priority"`
	Enabled                *bool    `json:"enabled,omitempty"`
}

type AutoGroupRequest struct {
	FilterSubscriptions string `json:"filter_subscriptions"`
	FilterProtocols     string `json:"filter_protocols"`
	DryRun              bool   `json:"dry_run"`
}

type AutoGroupResult struct {
	Created int         `json:"created"`
	Skipped int         `json:"skipped"`
	Groups  []NodeGroup `json:"groups"`
}

// ProxyPool defines a declarative local proxy exposure rule (batch, group_gateway, pinned).
type ProxyPool struct {
	RegionalManaged bool     `json:"-"`
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`        // batch, group_gateway, pinned
	SourceType      string   `json:"source_type"` // group, subscription, all, manual
	SourceID        int64    `json:"source_id"`
	NodeUID         string   `json:"node_uid"`
	ManualUIDs      []string `json:"manual_uids,omitempty"`
	Protocol        string   `json:"protocol"` // mixed, socks, http, dual
	Listen          string   `json:"listen"`
	StartPort       int      `json:"start_port"`
	FixedPort       int      `json:"fixed_port"`
	MaxCount        int      `json:"max_count"`
	AliveOnly       bool     `json:"alive_only"`
	MaxLatencyMS    int      `json:"max_latency_ms"`
	DedupExitIP     bool     `json:"dedup_exit_ip"`
	AuthMode        string   `json:"auth_mode"` // none, shared, random
	AuthUsername    string   `json:"auth_username"`
	AuthPassword    string   `json:"auth_password"`
	SyncMode        string   `json:"sync_mode"` // dynamic, snapshot
	Enabled         bool     `json:"enabled"`
	BindingCount    int      `json:"binding_count"`
	AliveBindings   int      `json:"alive_bindings"`
	CreatedAt       int64    `json:"created_at"`
	UpdatedAt       int64    `json:"updated_at"`
}

type ProxyPoolRequest struct {
	RegionalManaged bool     `json:"-"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	SourceType      string   `json:"source_type"`
	SourceID        int64    `json:"source_id"`
	NodeUID         string   `json:"node_uid"`
	ManualUIDs      []string `json:"manual_uids,omitempty"`
	Protocol        string   `json:"protocol"`
	Listen          string   `json:"listen"`
	StartPort       int      `json:"start_port"`
	FixedPort       int      `json:"fixed_port"`
	MaxCount        int      `json:"max_count"`
	AliveOnly       bool     `json:"alive_only"`
	MaxLatencyMS    int      `json:"max_latency_ms"`
	DedupExitIP     bool     `json:"dedup_exit_ip"`
	AuthMode        string   `json:"auth_mode"`
	AuthUsername    string   `json:"auth_username"`
	AuthPassword    string   `json:"auth_password"`
	SyncMode        string   `json:"sync_mode"`
	Enabled         *bool    `json:"enabled,omitempty"`
}

// PortBinding is a concrete persisted local proxy listener port.
type PortBinding struct {
	ID                  int64  `json:"id"`
	PoolID              int64  `json:"pool_id"`
	PoolName            string `json:"pool_name,omitempty"`
	PoolKind            string `json:"pool_kind,omitempty"`
	Port                int    `json:"port"`
	Protocol            string `json:"protocol"` // mixed, socks, http
	SlotProtocol        string `json:"-"`
	Listen              string `json:"listen"`
	TargetType          string `json:"target_type"` // node, group
	TargetRef           string `json:"target_ref"`  // node UID or group ID string
	TargetName          string `json:"target_name,omitempty"`
	GroupName           string `json:"group_name,omitempty"`
	SubscriptionName    string `json:"subscription_name,omitempty"`
	NodeType            string `json:"node_type,omitempty"`
	NodeLatencyMS       int    `json:"node_latency_ms,omitempty"`
	NodeStatus          string `json:"node_status,omitempty"`
	ExitIP              string `json:"exit_ip,omitempty"`
	ExitCountry         string `json:"exit_country,omitempty"`
	ExitASN             string `json:"exit_asn,omitempty"`
	Username            string `json:"username"`
	Password            string `json:"password"`
	VerifyStatus        string `json:"verify_status"` // unknown, ok, error
	VerifyLatencyMS     int    `json:"verify_latency_ms"`
	LastVerifiedAt      int64  `json:"last_verified_at"`
	ConsecutiveFailures int    `json:"consecutive_failures,omitempty"`
	AutoDisabled        bool   `json:"auto_disabled,omitempty"`
	Enabled             bool   `json:"enabled"`
	CreatedAt           int64  `json:"created_at"`
	UpdatedAt           int64  `json:"updated_at"`
}

type PortBindingUpdateRequest struct {
	Port     *int    `json:"port,omitempty"`
	Protocol *string `json:"protocol,omitempty"`
	Listen   *string `json:"listen,omitempty"`
	Username *string `json:"username,omitempty"`
	Password *string `json:"password,omitempty"`
	Enabled  *bool   `json:"enabled,omitempty"`
}

// PortBindingSlot identifies the pool-generated slot even if its protocol or port was edited.
type PortBindingSlot struct {
	TargetType string
	TargetRef  string
	Protocol   string
}

func (b PortBinding) Slot() PortBindingSlot {
	protocol := b.SlotProtocol
	if protocol == "" {
		protocol = b.Protocol
	}
	return PortBindingSlot{TargetType: b.TargetType, TargetRef: b.TargetRef, Protocol: protocol}
}

func (b PortBinding) SameListener(other PortBinding) bool {
	return b.Port == other.Port && b.Protocol == other.Protocol && b.Listen == other.Listen &&
		b.TargetType == other.TargetType && b.TargetRef == other.TargetRef && b.Enabled == other.Enabled &&
		b.Username == other.Username && b.Password == other.Password
}

type PortBindingOverride struct {
	PortBindingUpdateRequest
	Excluded bool
}

type PoolPreviewResult struct {
	PlannedCount int           `json:"planned_count"`
	SkippedPorts []int         `json:"skipped_ports,omitempty"`
	Warnings     []string      `json:"warnings,omitempty"`
	Bindings     []PortBinding `json:"bindings"`
}

// ExportTarget configures a persisted automatic or manual export sink.
type ExportTarget struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	FilePath       string `json:"file_path"`
	Format         string `json:"format"`   // csv, json, txt, env
	Template       string `json:"template"` // standard, simple, url, hostport, pwsh, bash, cmd, dotenv
	Scheme         string `json:"scheme"`   // socks5, http (for txt/url)
	ScopePoolID    int64  `json:"scope_pool_id"`
	ScopeGroupID   int64  `json:"scope_group_id"`
	AliveOnly      bool   `json:"alive_only"`
	UTF8BOM        bool   `json:"utf8_bom"`
	AutoSync       bool   `json:"auto_sync"`
	LastExportedAt int64  `json:"last_exported_at"`
	LastRowCount   int    `json:"last_row_count"`
	LastError      string `json:"last_error"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

type ExportRequest struct {
	Format       string `json:"format"`   // csv, json, txt, env
	Template     string `json:"template"` // standard, simple, url, hostport, pwsh, bash, cmd, dotenv
	Scheme       string `json:"scheme"`   // socks5, http
	ScopePoolID  int64  `json:"scope_pool_id"`
	ScopeGroupID int64  `json:"scope_group_id"`
	GroupName    string `json:"group_name"`
	PoolName     string `json:"pool_name"`
	Port         int    `json:"port"`
	AliveOnly    bool   `json:"alive_only"`
	UTF8BOM      bool   `json:"utf8_bom"`
	ExportHost   string `json:"export_host"`
	FilePath     string `json:"file_path,omitempty"`
}

type ExportResponse struct {
	Content   string `json:"content,omitempty"`
	FilePath  string `json:"file_path,omitempty"`
	RowCount  int    `json:"row_count"`
	Format    string `json:"format"`
	Template  string `json:"template"`
	Generated int64  `json:"generated_at"`
}

// DefaultBuiltinJunkRegex matches common non-proxy airport notice, quota, expiry, and ad nodes.
const DefaultBuiltinJunkRegex = `(?i)^\s*(?:(?:剩余流量|流量剩余|套餐到期|到期时间|下次重置)\s*[:：]\s*\d.*|(?:官网(?:地址)?|订阅更新|维护通知)\s*[:：]\s*\S.*|防失联(?:官网|TG群|电报群)|(?:traffic\s+(?:left|remaining)|remaining\s+traffic)\s*[:：]?\s+\d.*)\s*$`

// RegionalLaunchRequest launches local mixed proxy pools/gateways organized by regional node groups.
type RegionalLaunchRequest struct {
	SubscriptionID int64  `json:"subscription_id,omitempty"`
	SyncFirst      bool   `json:"sync_first,omitempty"`
	Mode           string `json:"mode,omitempty"` // gateway (1 mixed port per region) | batch (expand nodes per region)
	Protocol       string `json:"protocol,omitempty"`
	Listen         string `json:"listen,omitempty"`
	StartPort      int    `json:"start_port,omitempty"`
	IncludeGlobal  bool   `json:"include_global,omitempty"`
	AliveOnly      bool   `json:"alive_only,omitempty"`
	MaxPerRegion   int    `json:"max_per_region,omitempty"`
	AuthMode       string `json:"auth_mode,omitempty"`
	AuthUsername   string `json:"auth_username,omitempty"`
	AuthPassword   string `json:"auth_password,omitempty"`
	SyncMode       string `json:"sync_mode,omitempty"`
	ExportCSVPath  string `json:"export_csv_path,omitempty"`
	ProbeExitIP    bool   `json:"probe_exit_ip,omitempty"`
}

// RegionalLaunchResult summarizes groups, pools, and local mixed ports created by StartRegionalProxies.
type RegionalLaunchResult struct {
	SyncedSubscriptions int             `json:"synced_subscriptions"`
	GroupsCreated       int             `json:"groups_created"`
	GroupsMatched       int             `json:"groups_matched"`
	PoolsCreated        int             `json:"pools_created"`
	PoolsUpdated        int             `json:"pools_updated"`
	TotalBindings       int             `json:"total_bindings"`
	ExportedPath        string          `json:"exported_path,omitempty"`
	Export              *ExportResponse `json:"export,omitempty"`
	ExitIPProbe         *ProbeSummary   `json:"exit_ip_probe,omitempty"`
	Warnings            []string        `json:"warnings,omitempty"`
	Bindings            []PortBinding   `json:"bindings"`
}

// DefaultProbeFallbackURLs are backup lightweight 204/success endpoints tried before marking a node/port failed.
const DefaultProbeFallbackURLs = "https://cp.cloudflare.com/generate_204,https://www.apple.com/library/test/success.html"

// Settings holds persisted global configuration.
type Settings struct {
	EngineMode             string `json:"engine_mode"` // embedded, external
	ExternalSingboxBin     string `json:"external_singbox_bin"`
	LogLevel               string `json:"log_level"` // debug, info, warn, error
	DefaultListen          string `json:"default_listen"`
	ExportHost             string `json:"export_host"`
	DefaultProtocol        string `json:"default_protocol"` // mixed, socks, http, dual
	DefaultAuthMode        string `json:"default_auth_mode"`
	DefaultAuthUsername    string `json:"default_auth_username"`
	DefaultAuthPassword    string `json:"default_auth_password"`
	ProbeTestURL           string `json:"probe_test_url"`
	ProbeFallbackURLs      string `json:"probe_fallback_urls"`
	ProbeTimeoutMS         int    `json:"probe_timeout_ms"`
	ProbeConcurrency       int    `json:"probe_concurrency"`
	ExitIPURL              string `json:"exit_ip_url"`
	HealthCheckIntervalSec int    `json:"health_check_interval_sec"`
	AutoDisableDeadPorts   bool   `json:"auto_disable_dead_ports"`
	DeadPortFailThreshold  int    `json:"dead_port_fail_threshold"`
	AutoRecoverPorts       bool   `json:"auto_recover_ports"`
	FeedAPIEnabled         bool   `json:"feed_api_enabled"`
	FeedAPIListen          string `json:"feed_api_listen"`
	TUIQuitBehavior        string `json:"tui_quit_behavior"` // ask, detach, stop
	Language               string `json:"language"`          // en, zh
	BypassLAN              bool   `json:"bypass_lan"`
	BuiltinJunkFilter      bool   `json:"builtin_junk_filter"`
	BuiltinJunkRegex       string `json:"builtin_junk_regex"`
	AutoGroupOnSync        bool   `json:"auto_group_on_sync"`
}

func DefaultSettings() Settings {
	return Settings{
		EngineMode:             "embedded",
		LogLevel:               "info",
		DefaultListen:          "127.0.0.1",
		DefaultProtocol:        "mixed",
		DefaultAuthMode:        "none",
		ProbeTestURL:           "https://www.gstatic.com/generate_204",
		ProbeFallbackURLs:      DefaultProbeFallbackURLs,
		ProbeTimeoutMS:         5000,
		ProbeConcurrency:       10,
		ExitIPURL:              "https://api.ip.sb/geoip",
		HealthCheckIntervalSec: 0,
		AutoDisableDeadPorts:   true,
		DeadPortFailThreshold:  3,
		AutoRecoverPorts:       true,
		FeedAPIEnabled:         false,
		FeedAPIListen:          "127.0.0.1:38470",
		TUIQuitBehavior:        "ask",
		Language:               "en",
		BypassLAN:              true,
		BuiltinJunkFilter:      true,
		BuiltinJunkRegex:       DefaultBuiltinJunkRegex,
		AutoGroupOnSync:        true,
	}
}

// ProbeRequest / ProbeResult cover delay, tcping, verify, and exit-ip probes.
type ProbeRequest struct {
	Mode       string   `json:"mode"` // delay, tcping, verify, exit_ip
	NodeUIDs   []string `json:"node_uids,omitempty"`
	GroupID    int64    `json:"group_id,omitempty"`
	PoolID     int64    `json:"pool_id,omitempty"`
	BindingID  int64    `json:"binding_id,omitempty"`
	BindingIDs []int64  `json:"binding_ids,omitempty"`
	All        bool     `json:"all,omitempty"`
}

type ProbeItemResult struct {
	Target      string `json:"target"`
	Name        string `json:"name,omitempty"`
	Success     bool   `json:"success"`
	LatencyMS   int    `json:"latency_ms"`
	ExitIP      string `json:"exit_ip,omitempty"`
	ExitCountry string `json:"exit_country,omitempty"`
	ExitASN     string `json:"exit_asn,omitempty"`
	Error       string `json:"error,omitempty"`
}

type ProbeSummary struct {
	Mode      string            `json:"mode"`
	Total     int               `json:"total"`
	Succeeded int               `json:"succeeded"`
	Failed    int               `json:"failed"`
	Results   []ProbeItemResult `json:"results"`
}

// RuntimeInfo is written to daemon.runtime.json for TUI & CLI auto-discovery.
type RuntimeInfo struct {
	PID         int    `json:"pid"`
	ControlAddr string `json:"control_addr"`
	Token       string `json:"token"`
	DataDir     string `json:"data_dir"`
	StartedAt   int64  `json:"started_at"`
	Version     string `json:"version"`
}

// DaemonStatus summarizes the live daemon, core, ports, traffic, and export state.
type DaemonStatus struct {
	Ready             bool   `json:"ready"`
	PID               int    `json:"pid"`
	Version           string `json:"version"`
	DataDir           string `json:"data_dir"`
	UptimeSec         int64  `json:"uptime_sec"`
	CoreRunning       bool   `json:"core_running"`
	CoreMode          string `json:"core_mode"`
	CoreVersion       string `json:"core_version"`
	CoreError         string `json:"core_error,omitempty"`
	SubscriptionCount int    `json:"subscription_count"`
	NodeCount         int    `json:"node_count"`
	AliveNodeCount    int    `json:"alive_node_count"`
	GroupCount        int    `json:"group_count"`
	PoolCount         int    `json:"pool_count"`
	BindingCount      int    `json:"binding_count"`
	AliveBindingCount int    `json:"alive_binding_count"`
	UploadRate        int64  `json:"upload_rate"`
	DownloadRate      int64  `json:"download_rate"`
	ActiveConnections int    `json:"active_connections"`
	FeedAPIEnabled    bool   `json:"feed_api_enabled"`
	FeedAPIListen     string `json:"feed_api_listen"`
	LastExportPath    string `json:"last_export_path,omitempty"`
	LastExportAt      int64  `json:"last_export_at,omitempty"`
}

// LogEntry represents a redacted runtime log line.
type LogEntry struct {
	ID      int64  `json:"id"`
	Time    int64  `json:"time"`
	Source  string `json:"source"` // core, app
	Level   string `json:"level"`  // debug, info, warn, error
	Module  string `json:"module"`
	Message string `json:"message"`
}

// ConnectionInfo mirrors a sing-box Clash API active connection.
type ConnectionInfo struct {
	ID          string   `json:"id"`
	Source      string   `json:"source"`
	Destination string   `json:"destination"`
	Network     string   `json:"network"`
	Inbound     string   `json:"inbound"`
	Chains      []string `json:"chains"`
	Upload      int64    `json:"upload"`
	Download    int64    `json:"download"`
	Start       string   `json:"start"`
}

// Event is broadcast over WebSocket from the daemon control plane.
type Event struct {
	Type string `json:"type"` // subscription.sync, pool.updated, probe.progress, export.done, core.state, log.entry, traffic.tick, group.updated, node.updated
	Time int64  `json:"time"`
	Data any    `json:"data"`
}

// APIError is the unified error envelope returned by the daemon control API.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ErrorEnvelope struct {
	Error APIError `json:"error"`
}
