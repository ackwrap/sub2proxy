package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"sub2proxy/internal/model"
)

// Sentinel errors recognized by the control plane for HTTP status mapping
// and client-side error inspection via errors.Is.
var (
	ErrBadRequest   = errors.New("bad request")
	ErrUnauthorized = errors.New("unauthorized")
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
)

// APIError represents an HTTP API error carrying status code, machine code,
// and human-readable message.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("%s: %s (status %d)", e.Code, e.Message, e.StatusCode)
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("api error (status %d)", e.StatusCode)
}

// Unwrap allows errors.Is(err, ErrNotFound) etc. to work on APIError values.
func (e *APIError) Unwrap() error {
	if e == nil {
		return nil
	}
	switch e.StatusCode {
	case http.StatusBadRequest:
		return ErrBadRequest
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict:
		return ErrConflict
	default:
		return nil
	}
}

// NewAPIError constructs an APIError with explicit HTTP status, code, and message.
func NewAPIError(status int, code, message string) *APIError {
	if code == "" {
		code = statusToCode(status)
	}
	return &APIError{
		StatusCode: status,
		Code:       code,
		Message:    message,
	}
}

func statusToCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusGatewayTimeout:
		return "timeout"
	case http.StatusServiceUnavailable:
		return "service_unavailable"
	default:
		return "internal_error"
	}
}

func classifyError(err error) (int, string, string) {
	if err == nil {
		return http.StatusOK, "", ""
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		code := apiErr.Code
		if code == "" {
			code = statusToCode(apiErr.StatusCode)
		}
		return apiErr.StatusCode, code, apiErr.Message
	}
	switch {
	case errors.Is(err, ErrUnauthorized):
		return http.StatusUnauthorized, "unauthorized", err.Error()
	case errors.Is(err, ErrBadRequest):
		return http.StatusBadRequest, "bad_request", err.Error()
	case errors.Is(err, ErrNotFound), errors.Is(err, sql.ErrNoRows), errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound, "not_found", err.Error()
	case errors.Is(err, ErrConflict):
		return http.StatusConflict, "conflict", err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "timeout", err.Error()
	}

	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "unique constraint failed") ||
		strings.Contains(lower, "already exists") ||
		strings.Contains(lower, "port conflict") {
		return http.StatusConflict, "conflict", err.Error()
	}
	if strings.Contains(lower, "not found") {
		return http.StatusNotFound, "not_found", err.Error()
	}
	if strings.Contains(lower, "is required") ||
		strings.Contains(lower, "must be a valid") ||
		strings.Contains(lower, "invalid ") ||
		strings.Contains(lower, "unsupported ") ||
		strings.Contains(lower, "no eligible") {
		return http.StatusBadRequest, "bad_request", err.Error()
	}
	return http.StatusInternalServerError, "internal_error", err.Error()
}

// Backend defines the complete set of daemon operations exposed over the
// control plane HTTP/JSON API and consumed by both TUI and CLI clients.
type Backend interface {
	// System / Daemon
	Status() (model.DaemonStatus, error)
	RunUpdate(ctx context.Context, req model.UpdateRequest) (model.UpdateStatus, error)
	Reload() error
	StopDaemon() error
	GetSettings() (model.Settings, error)
	SaveSettings(s model.Settings) (model.Settings, error)
	BackupDB(destPath string) (string, error)
	ListLogs(level, keyword string, limit int) ([]model.LogEntry, error)
	ClearLogs() error
	ListConnections() ([]model.ConnectionInfo, error)
	CloseConnection(id string) error
	CloseAllConnections() error

	// Subscriptions
	ListSubscriptions() ([]model.Subscription, error)
	CreateSubscription(req model.SubscriptionRequest) (*model.Subscription, error)
	UpdateSubscription(id int64, req model.SubscriptionRequest) (*model.Subscription, error)
	DeleteSubscription(id int64) error
	SyncSubscription(id int64) error
	SyncAllSubscriptions() error
	ImportManual(req model.ManualImportRequest) (*model.ManualImportResponse, error)
	PreviewFilter(req model.FilterPreviewRequest) (*model.FilterPreviewResponse, error)
	ListSyncHistory(subID int64, limit int) ([]model.SyncHistory, error)
	UserAgentOptions() []model.UserAgentOption

	// Nodes
	ListNodes(filter model.NodeFilter) ([]model.Node, error)
	GetNode(uid string) (*model.Node, error)
	UpdateNode(uid string, req model.NodeUpdateRequest) (*model.Node, error)
	DeleteNode(uid string) error
	EncodeNodeURI(uid string) (string, error)

	// Groups
	ListGroups() ([]model.NodeGroup, error)
	CreateGroup(req model.NodeGroupRequest) (*model.NodeGroup, error)
	UpdateGroup(id int64, req model.NodeGroupRequest) (*model.NodeGroup, error)
	DeleteGroup(id int64) error
	PreviewGroup(req model.NodeGroupRequest) ([]model.Node, error)
	AutoGroup(req model.AutoGroupRequest) (*model.AutoGroupResult, error)
	SelectGroupNode(groupID int64, nodeUID string) error

	// Pools & Bindings
	ListPools() ([]model.ProxyPool, error)
	CreatePool(req model.ProxyPoolRequest) (*model.ProxyPool, error)
	UpdatePool(id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error)
	DeletePool(id int64) error
	RebuildPool(id int64) ([]model.PortBinding, error)
	PreviewPool(req model.ProxyPoolRequest) (*model.PoolPreviewResult, error)
	StartRegionalProxies(ctx context.Context, req model.RegionalLaunchRequest) (*model.RegionalLaunchResult, error)
	ListBindings(poolID int64) ([]model.PortBinding, error)
	UpdateBinding(id int64, req model.PortBindingUpdateRequest) (*model.PortBinding, error)
	DeleteBinding(id int64) error

	// Probes
	RunProbe(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error)

	// Exports
	Export(req model.ExportRequest) (*model.ExportResponse, error)
	ListExportTargets() ([]model.ExportTarget, error)
	CreateExportTarget(t model.ExportTarget) (*model.ExportTarget, error)
	UpdateExportTarget(id int64, t model.ExportTarget) (*model.ExportTarget, error)
	DeleteExportTarget(id int64) error
	RunExportTarget(id int64) (*model.ExportResponse, error)
}
