package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
)

// Compile-time check guaranteeing Client implements every Backend operation.
var _ Backend = (*Client)(nil)

// Client is a typed HTTP/JSON + WebSocket SDK for communicating with the
// sub2proxy daemon control plane. Shared by both TUI and CLI.
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
	syncClient *http.Client
	rawClient  *http.Client
}

// NewClient creates a control plane client targeting addr (either "host:port"
// or "http://host:port") authenticated with token.
func NewClient(addr, token string) *Client {
	base := normalizeBaseURL(addr)
	transport := &http.Transport{
		// Explicitly disable environment proxies so loopback control plane calls
		// are never hijacked by HTTP_PROXY / ALL_PROXY.
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 0,
	}

	return &Client{
		baseURL:    base,
		token:      token,
		httpClient: &http.Client{Transport: transport, Timeout: 30 * time.Second},
		syncClient: &http.Client{Transport: transport, Timeout: 3 * time.Minute},
		rawClient:  &http.Client{Transport: transport}, // relies on request context
	}
}

func normalizeBaseURL(addr string) string {
	a := strings.TrimSpace(addr)
	a = strings.TrimRight(a, "/")
	if a == "" {
		return "http://127.0.0.1"
	}
	if !strings.HasPrefix(a, "http://") && !strings.HasPrefix(a, "https://") {
		a = "http://" + a
	}
	return a
}

// BaseURL returns the normalized HTTP base URL for this client.
func (c *Client) BaseURL() string {
	return c.baseURL
}

// DiscoverClient reads daemon.runtime.json from p, constructs a Client, and
// verifies that the daemon responds to Status().
func DiscoverClient(p *paths.Paths) (*Client, *model.RuntimeInfo, error) {
	if p == nil {
		resolved, err := paths.Resolve("")
		if err != nil {
			return nil, nil, fmt.Errorf("control: resolve data dir: %w", err)
		}
		p = resolved
	}

	data, err := os.ReadFile(p.RuntimePath())
	if err != nil {
		return nil, nil, fmt.Errorf("control: read runtime info: %w", err)
	}

	var info model.RuntimeInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, nil, fmt.Errorf("control: parse runtime info: %w", err)
	}
	if strings.TrimSpace(info.ControlAddr) == "" || strings.TrimSpace(info.Token) == "" {
		return nil, nil, errors.New("control: invalid runtime info (missing control_addr or token)")
	}

	client := NewClient(info.ControlAddr, info.Token)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var status model.DaemonStatus
	if err := client.doWithClient(ctx, client.rawClient, http.MethodGet, "/api/v1/status", nil, &status); err != nil {
		return nil, &info, fmt.Errorf("control: daemon unreachable at %s: %w", info.ControlAddr, err)
	}
	return client, &info, nil
}

// SubscribeEvents connects to the daemon WebSocket event stream (/api/v1/events)
// and emits decoded model.Event values until ctx is cancelled or the stream ends.
func (c *Client) SubscribeEvents(ctx context.Context) (<-chan model.Event, <-chan error) {
	events := make(chan model.Event, 64)
	errs := make(chan error, 1)

	wsURL, err := c.eventsWSURL()
	if err != nil {
		errs <- err
		close(events)
		close(errs)
		return events, errs
	}

	dialer := websocket.Dialer{
		Proxy:            nil,
		HandshakeTimeout: 5 * time.Second,
	}
	headers := http.Header{}
	if c.token != "" {
		headers.Set("Authorization", "Bearer "+c.token)
	}

	conn, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if err != nil {
		if resp != nil {
			err = decodeResponseError(resp, err)
		}
		errs <- err
		close(events)
		close(errs)
		return events, errs
	}

	go func() {
		defer close(events)
		defer close(errs)
		defer func() { _ = conn.Close() }()

		stopCancel := context.AfterFunc(ctx, func() {
			_ = conn.Close()
		})
		defer stopCancel()

		for {
			var evt model.Event
			if err := conn.ReadJSON(&evt); err != nil {
				if ctx.Err() == nil {
					select {
					case errs <- err:
					default:
					}
				}
				return
			}
			select {
			case events <- evt:
			case <-ctx.Done():
				return
			}
		}
	}()

	return events, errs
}

func (c *Client) eventsWSURL() (string, error) {
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return "", fmt.Errorf("control: parse base url: %w", err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/events"
	return u.String(), nil
}

// --- System / Daemon ---

func (c *Client) Status() (model.DaemonStatus, error) {
	var out model.DaemonStatus
	err := c.do(http.MethodGet, "/api/v1/status", nil, &out)
	return out, err
}

func (c *Client) StatusContext(ctx context.Context) (model.DaemonStatus, error) {
	var out model.DaemonStatus
	err := c.doWithClient(ctx, c.rawClient, http.MethodGet, "/api/v1/status", nil, &out)
	return out, err
}

func (c *Client) RunUpdate(ctx context.Context, req model.UpdateRequest) (model.UpdateStatus, error) {
	var out model.UpdateStatus
	if req.Action == "status" {
		err := c.doWithClient(ctx, c.httpClient, http.MethodGet, "/api/v1/update", nil, &out)
		return out, err
	}
	err := c.doWithClient(ctx, c.syncClient, http.MethodPost, "/api/v1/update", req, &out)
	return out, err
}

func (c *Client) Reload() error {
	return c.do(http.MethodPost, "/api/v1/reload", nil, nil)
}

func (c *Client) StopDaemon() error {
	return c.do(http.MethodPost, "/api/v1/stop", nil, nil)
}

func (c *Client) GetSettings() (model.Settings, error) {
	var out model.Settings
	err := c.do(http.MethodGet, "/api/v1/settings", nil, &out)
	return out, err
}

func (c *Client) SaveSettings(s model.Settings) (model.Settings, error) {
	var out model.Settings
	err := c.do(http.MethodPut, "/api/v1/settings", s, &out)
	return out, err
}

func (c *Client) BackupDB(destPath string) (string, error) {
	var out backupResponse
	err := c.do(http.MethodPost, "/api/v1/backup", backupRequest{DestPath: destPath}, &out)
	return out.Path, err
}

func (c *Client) ListLogs(level, keyword string, limit int) ([]model.LogEntry, error) {
	q := url.Values{}
	if level != "" {
		q.Set("level", level)
	}
	if keyword != "" {
		q.Set("keyword", keyword)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out []model.LogEntry
	err := c.do(http.MethodGet, withQuery("/api/v1/logs", q), nil, &out)
	return out, err
}

func (c *Client) ClearLogs() error {
	return c.do(http.MethodDelete, "/api/v1/logs", nil, nil)
}

func (c *Client) ListConnections() ([]model.ConnectionInfo, error) {
	var out []model.ConnectionInfo
	err := c.do(http.MethodGet, "/api/v1/connections", nil, &out)
	return out, err
}

func (c *Client) CloseConnection(id string) error {
	return c.do(http.MethodDelete, "/api/v1/connections/"+url.PathEscape(id), nil, nil)
}

func (c *Client) CloseAllConnections() error {
	return c.do(http.MethodDelete, "/api/v1/connections", nil, nil)
}

// --- Subscriptions ---

func (c *Client) ListSubscriptions() ([]model.Subscription, error) {
	var out []model.Subscription
	err := c.do(http.MethodGet, "/api/v1/subscriptions", nil, &out)
	return out, err
}

func (c *Client) CreateSubscription(req model.SubscriptionRequest) (*model.Subscription, error) {
	var out model.Subscription
	if err := c.do(http.MethodPost, "/api/v1/subscriptions", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateSubscription(id int64, req model.SubscriptionRequest) (*model.Subscription, error) {
	var out model.Subscription
	if err := c.do(http.MethodPut, fmt.Sprintf("/api/v1/subscriptions/%d", id), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteSubscription(id int64) error {
	return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/subscriptions/%d", id), nil, nil)
}

func (c *Client) SyncSubscription(id int64) error {
	return c.doWithClient(context.Background(), c.syncClient, http.MethodPost, fmt.Sprintf("/api/v1/subscriptions/%d/sync", id), nil, nil)
}

func (c *Client) SyncAllSubscriptions() error {
	return c.doWithClient(context.Background(), c.syncClient, http.MethodPost, "/api/v1/subscriptions/sync-all", nil, nil)
}

func (c *Client) ImportManual(req model.ManualImportRequest) (*model.ManualImportResponse, error) {
	var out model.ManualImportResponse
	if err := c.doWithClient(context.Background(), c.syncClient, http.MethodPost, "/api/v1/subscriptions/import", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PreviewFilter(req model.FilterPreviewRequest) (*model.FilterPreviewResponse, error) {
	var out model.FilterPreviewResponse
	if err := c.do(http.MethodPost, "/api/v1/subscriptions/preview-filter", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListSyncHistory(subID int64, limit int) ([]model.SyncHistory, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var path string
	if subID > 0 {
		path = withQuery(fmt.Sprintf("/api/v1/subscriptions/%d/history", subID), q)
	} else {
		path = withQuery("/api/v1/sync-history", q)
	}
	var out []model.SyncHistory
	err := c.do(http.MethodGet, path, nil, &out)
	return out, err
}

// ListUserAgentOptions fetches preset User-Agent options and returns any transport/API error.
func (c *Client) ListUserAgentOptions() ([]model.UserAgentOption, error) {
	var out []model.UserAgentOption
	err := c.do(http.MethodGet, "/api/v1/subscriptions/user-agents", nil, &out)
	return out, err
}

// UserAgentOptions satisfies Backend.UserAgentOptions by fetching presets from the daemon.
func (c *Client) UserAgentOptions() []model.UserAgentOption {
	out, err := c.ListUserAgentOptions()
	if err != nil {
		return nil
	}
	return out
}

// --- Nodes ---

func (c *Client) ListNodes(filter model.NodeFilter) ([]model.Node, error) {
	q := url.Values{}
	if filter.SubscriptionID > 0 {
		q.Set("subscription_id", strconv.FormatInt(filter.SubscriptionID, 10))
	}
	if filter.GroupID > 0 {
		q.Set("group_id", strconv.FormatInt(filter.GroupID, 10))
	}
	if filter.Protocol != "" {
		q.Set("protocol", filter.Protocol)
	}
	if filter.Status != "" {
		q.Set("status", filter.Status)
	}
	if filter.Keyword != "" {
		q.Set("keyword", filter.Keyword)
	}
	if filter.EnabledOnly {
		q.Set("enabled_only", "1")
	}
	if filter.FavoriteOnly {
		q.Set("favorite_only", "1")
	}
	if filter.SortBy != "" {
		q.Set("sort_by", filter.SortBy)
	}
	var out []model.Node
	err := c.do(http.MethodGet, withQuery("/api/v1/nodes", q), nil, &out)
	return out, err
}

func (c *Client) GetNode(uid string) (*model.Node, error) {
	var out model.Node
	if err := c.do(http.MethodGet, "/api/v1/nodes/"+url.PathEscape(uid), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateNode(uid string, req model.NodeUpdateRequest) (*model.Node, error) {
	var out model.Node
	if err := c.do(http.MethodPatch, "/api/v1/nodes/"+url.PathEscape(uid), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteNode(uid string) error {
	return c.do(http.MethodDelete, "/api/v1/nodes/"+url.PathEscape(uid), nil, nil)
}

func (c *Client) EncodeNodeURI(uid string) (string, error) {
	var out uriResponse
	if err := c.do(http.MethodGet, "/api/v1/nodes/"+url.PathEscape(uid)+"/uri", nil, &out); err != nil {
		return "", err
	}
	return out.URI, nil
}

// --- Groups ---

func (c *Client) ListGroups() ([]model.NodeGroup, error) {
	var out []model.NodeGroup
	err := c.do(http.MethodGet, "/api/v1/groups", nil, &out)
	return out, err
}

func (c *Client) CreateGroup(req model.NodeGroupRequest) (*model.NodeGroup, error) {
	var out model.NodeGroup
	if err := c.do(http.MethodPost, "/api/v1/groups", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateGroup(id int64, req model.NodeGroupRequest) (*model.NodeGroup, error) {
	var out model.NodeGroup
	if err := c.do(http.MethodPut, fmt.Sprintf("/api/v1/groups/%d", id), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteGroup(id int64) error {
	return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/groups/%d", id), nil, nil)
}

func (c *Client) PreviewGroup(req model.NodeGroupRequest) ([]model.Node, error) {
	var out []model.Node
	err := c.do(http.MethodPost, "/api/v1/groups/preview", req, &out)
	return out, err
}

func (c *Client) AutoGroup(req model.AutoGroupRequest) (*model.AutoGroupResult, error) {
	var out model.AutoGroupResult
	if err := c.do(http.MethodPost, "/api/v1/groups/auto", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SelectGroupNode(groupID int64, nodeUID string) error {
	return c.do(http.MethodPost, fmt.Sprintf("/api/v1/groups/%d/select", groupID), selectNodeRequest{NodeUID: nodeUID}, nil)
}

// --- Pools & Bindings ---

func (c *Client) ListPools() ([]model.ProxyPool, error) {
	var out []model.ProxyPool
	err := c.do(http.MethodGet, "/api/v1/pools", nil, &out)
	return out, err
}

func (c *Client) CreatePool(req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	var out model.ProxyPool
	if err := c.do(http.MethodPost, "/api/v1/pools", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdatePool(id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	var out model.ProxyPool
	if err := c.do(http.MethodPut, fmt.Sprintf("/api/v1/pools/%d", id), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeletePool(id int64) error {
	return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/pools/%d", id), nil, nil)
}

func (c *Client) RebuildPool(id int64) ([]model.PortBinding, error) {
	var out []model.PortBinding
	err := c.do(http.MethodPost, fmt.Sprintf("/api/v1/pools/%d/rebuild", id), nil, &out)
	return out, err
}

func (c *Client) PreviewPool(req model.ProxyPoolRequest) (*model.PoolPreviewResult, error) {
	var out model.PoolPreviewResult
	if err := c.do(http.MethodPost, "/api/v1/pools/preview", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) StartRegionalProxies(ctx context.Context, req model.RegionalLaunchRequest) (*model.RegionalLaunchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var out model.RegionalLaunchResult
	if err := c.doWithClient(ctx, c.rawClient, http.MethodPost, "/api/v1/pools/start-regions", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListBindings(poolID int64) ([]model.PortBinding, error) {
	var path string
	if poolID > 0 {
		path = fmt.Sprintf("/api/v1/pools/%d/bindings", poolID)
	} else {
		path = "/api/v1/bindings"
	}
	var out []model.PortBinding
	err := c.do(http.MethodGet, path, nil, &out)
	return out, err
}

func (c *Client) UpdateBinding(id int64, req model.PortBindingUpdateRequest) (*model.PortBinding, error) {
	var out model.PortBinding
	if err := c.do(http.MethodPatch, fmt.Sprintf("/api/v1/bindings/%d", id), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteBinding(id int64) error {
	return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/bindings/%d", id), nil, nil)
}

// --- Probes ---

func (c *Client) RunProbe(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var out model.ProbeSummary
	if err := c.doWithClient(ctx, c.rawClient, http.MethodPost, "/api/v1/probes/run", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Exports ---

func (c *Client) Export(req model.ExportRequest) (*model.ExportResponse, error) {
	var out model.ExportResponse
	if err := c.do(http.MethodPost, "/api/v1/exports", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListExportTargets() ([]model.ExportTarget, error) {
	var out []model.ExportTarget
	err := c.do(http.MethodGet, "/api/v1/export-targets", nil, &out)
	return out, err
}

func (c *Client) CreateExportTarget(t model.ExportTarget) (*model.ExportTarget, error) {
	var out model.ExportTarget
	if err := c.do(http.MethodPost, "/api/v1/export-targets", t, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateExportTarget(id int64, t model.ExportTarget) (*model.ExportTarget, error) {
	var out model.ExportTarget
	if err := c.do(http.MethodPut, fmt.Sprintf("/api/v1/export-targets/%d", id), t, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteExportTarget(id int64) error {
	return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/export-targets/%d", id), nil, nil)
}

func (c *Client) RunExportTarget(id int64) (*model.ExportResponse, error) {
	var out model.ExportResponse
	if err := c.do(http.MethodPost, fmt.Sprintf("/api/v1/export-targets/%d/run", id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Internal HTTP machinery ---

func (c *Client) do(method, path string, reqBody any, respBody any) error {
	return c.doWithClient(context.Background(), c.httpClient, method, path, reqBody, respBody)
}

func (c *Client) doWithClient(ctx context.Context, hc *http.Client, method, path string, reqBody any, respBody any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		buf, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("control: marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(buf)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("control: build request: %w", err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeResponseError(resp, nil)
	}

	if respBody == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}

	if err := json.NewDecoder(resp.Body).Decode(respBody); err != nil {
		return fmt.Errorf("control: decode response for %s %s: %w", method, path, err)
	}
	return nil
}

func decodeResponseError(resp *http.Response, fallback error) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var env model.ErrorEnvelope
	if len(body) > 0 && json.Unmarshal(body, &env) == nil && (env.Error.Code != "" || env.Error.Message != "") {
		return &APIError{
			StatusCode: resp.StatusCode,
			Code:       env.Error.Code,
			Message:    env.Error.Message,
		}
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" && fallback != nil {
		msg = fallback.Error()
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &APIError{
		StatusCode: resp.StatusCode,
		Code:       statusToCode(resp.StatusCode),
		Message:    msg,
	}
}

func withQuery(path string, q url.Values) string {
	encoded := q.Encode()
	if encoded == "" {
		return path
	}
	return path + "?" + encoded
}
