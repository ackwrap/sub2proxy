package exporter

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"sub2proxy/internal/model"
)

const utf8BOM = "\xEF\xBB\xBF"

// JSONExportDocument is the structured envelope emitted by JSON exports.
type JSONExportDocument struct {
	GeneratedAt int64             `json:"generated_at"`
	Total       int               `json:"total"`
	AliveCount  int               `json:"alive_count"`
	Entries     []JSONExportEntry `json:"entries"`
}

// JSONExportEntry represents a single exported local proxy binding.
type JSONExportEntry struct {
	Port         int    `json:"port"`
	Protocol     string `json:"protocol"`
	Host         string `json:"host"`
	Listen       string `json:"listen"`
	Socks5URL    string `json:"socks5_url"`
	HTTPURL      string `json:"http_url"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	PoolName     string `json:"pool_name"`
	BindType     string `json:"bind_type"`
	GroupName    string `json:"group_name"`
	Subscription string `json:"subscription"`
	NodeName     string `json:"node_name"`
	NodeType     string `json:"node_type"`
	LatencyMS    int    `json:"latency_ms"`
	Status       string `json:"status"`
	ExitIP       string `json:"exit_ip"`
	Country      string `json:"country"`
	ASN          string `json:"asn"`
	NodeUID      string `json:"node_uid"`
}

// ResolveHost determines the reachable export hostname/IP for a port binding.
func ResolveHost(listen, reqExportHost, defaultExportHost string) string {
	if h := strings.TrimSpace(reqExportHost); h != "" {
		return h
	}
	if h := strings.TrimSpace(defaultExportHost); h != "" {
		return h
	}
	l := strings.TrimSpace(listen)
	if l == "" || l == "0.0.0.0" || l == "::" || l == "[::]" {
		return "127.0.0.1"
	}
	return l
}

// ProxyURL builds a properly formatted proxy URL with URL-encoded userinfo and IPv6 support.
func ProxyURL(scheme, host string, port int, username, password string) string {
	cleanHost := strings.Trim(strings.TrimSpace(host), "[]")
	if cleanHost == "" {
		cleanHost = "127.0.0.1"
	}
	u := &url.URL{
		Scheme: strings.ToLower(strings.TrimSpace(scheme)),
		Host:   net.JoinHostPort(cleanHost, strconv.Itoa(port)),
	}
	switch {
	case username != "" && password != "":
		u.User = url.UserPassword(username, password)
	case username != "":
		u.User = url.User(username)
	case password != "":
		u.User = url.UserPassword("", password)
	}
	return u.String()
}

// CurlCommand builds a ready-to-run curl verification command for a binding.
func CurlCommand(b model.PortBinding, exportHost string) string {
	host := ResolveHost(b.Listen, exportHost, "")
	scheme := "socks5h"
	if normalizeProtocol(b.Protocol) == "http" {
		scheme = "http"
	}
	proxyURL := ProxyURL(scheme, host, b.Port, b.Username, b.Password)
	return fmt.Sprintf("curl -x %s https://api.ip.sb/ip", proxyURL)
}

// IsBindingAlive reports whether a port binding is considered alive for export filtering.
func IsBindingAlive(b model.PortBinding) bool {
	if b.VerifyStatus == "ok" {
		return true
	}
	if b.VerifyStatus != "error" && b.TargetType == "node" && b.NodeStatus == "alive" {
		return true
	}
	return false
}

// Render filters bindings and renders them in the requested export format.
// When req.FilePath is non-empty, the rendered content is atomically written to disk.
func Render(bindings []model.PortBinding, req model.ExportRequest, settings model.Settings) (*model.ExportResponse, error) {
	return RenderContext(context.Background(), bindings, req, settings)
}

func RenderContext(ctx context.Context, bindings []model.PortBinding, req model.ExportRequest, settings model.Settings) (*model.ExportResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "csv"
	}
	template := strings.ToLower(strings.TrimSpace(req.Template))
	filtered := filterBindings(bindings, req)
	now := time.Now().Unix()

	var (
		content  string
		rowCount int
		err      error
	)

	switch format {
	case "csv":
		if template == "" {
			template = "standard"
		}
		content, rowCount, err = renderCSV(filtered, req, template, settings)
	case "json":
		if template == "" {
			template = "standard"
		}
		content, rowCount, err = renderJSON(filtered, req, settings, now)
	case "txt":
		if template == "" {
			template = "url"
		}
		content, rowCount, err = renderTXT(filtered, req, template, settings)
	case "env":
		if template == "" {
			template = "bash"
		}
		content, rowCount, err = renderEnv(filtered, req, template, settings)
	default:
		return nil, fmt.Errorf("unsupported export format: %q", req.Format)
	}
	if err != nil {
		return nil, err
	}

	filePath := strings.TrimSpace(req.FilePath)
	if filePath != "" {
		if err := WriteAtomicContext(ctx, filePath, []byte(content)); err != nil {
			return nil, fmt.Errorf("write export file %q: %w", filePath, err)
		}
	}

	return &model.ExportResponse{
		Content:   content,
		FilePath:  filePath,
		RowCount:  rowCount,
		Format:    format,
		Template:  template,
		Generated: now,
	}, nil
}

// WriteAtomic writes data to a temporary file in the target's parent directory and renames it into place.
func WriteAtomic(path string, data []byte) error {
	return WriteAtomicContext(context.Background(), path, data)
}

func WriteAtomicContext(ctx context.Context, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("empty file path")
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".sub2proxy-export-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func filterBindings(bindings []model.PortBinding, req model.ExportRequest) []model.PortBinding {
	out := make([]model.PortBinding, 0, len(bindings))
	reqGroupName := strings.TrimSpace(req.GroupName)
	reqPoolName := strings.TrimSpace(req.PoolName)
	scopeGroupIDStr := ""
	if req.ScopeGroupID > 0 {
		scopeGroupIDStr = strconv.FormatInt(req.ScopeGroupID, 10)
	}

	for _, b := range bindings {
		if !b.Enabled {
			continue
		}
		if req.ScopePoolID > 0 && b.PoolID != req.ScopePoolID {
			continue
		}
		if req.ScopeGroupID > 0 {
			if b.TargetType == "group" {
				if b.TargetRef != scopeGroupIDStr {
					continue
				}
			} else if reqGroupName != "" {
				if !matchesGroupName(b, reqGroupName) {
					continue
				}
			} else {
				continue
			}
		} else if reqGroupName != "" && !matchesGroupName(b, reqGroupName) {
			continue
		}
		if reqPoolName != "" && !strings.EqualFold(strings.TrimSpace(b.PoolName), reqPoolName) {
			continue
		}
		if req.Port > 0 && b.Port != req.Port {
			continue
		}
		if req.AliveOnly && !IsBindingAlive(b) {
			continue
		}
		out = append(out, b)
	}
	return out
}

func matchesGroupName(b model.PortBinding, groupName string) bool {
	if strings.EqualFold(strings.TrimSpace(b.GroupName), groupName) {
		return true
	}
	if b.TargetType == "group" && strings.EqualFold(strings.TrimSpace(b.TargetName), groupName) {
		return true
	}
	return false
}

func normalizeProtocol(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "socks", "socks5":
		return "socks"
	case "http":
		return "http"
	case "mixed", "":
		return "mixed"
	default:
		return strings.ToLower(strings.TrimSpace(proto))
	}
}

func normalizeScheme(scheme string) string {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "socks", "socks5":
		return "socks5"
	case "http":
		return "http"
	default:
		return ""
	}
}

func bindingListen(b model.PortBinding, settings model.Settings) string {
	if l := strings.TrimSpace(b.Listen); l != "" {
		return l
	}
	if l := strings.TrimSpace(settings.DefaultListen); l != "" {
		return l
	}
	return "127.0.0.1"
}

func bindingURLs(b model.PortBinding, host string) (socks5URL, httpURL string) {
	switch normalizeProtocol(b.Protocol) {
	case "mixed":
		return ProxyURL("socks5", host, b.Port, b.Username, b.Password),
			ProxyURL("http", host, b.Port, b.Username, b.Password)
	case "socks":
		return ProxyURL("socks5", host, b.Port, b.Username, b.Password), ""
	case "http":
		return "", ProxyURL("http", host, b.Port, b.Username, b.Password)
	default:
		return ProxyURL("socks5", host, b.Port, b.Username, b.Password), ""
	}
}

func buildEntry(b model.PortBinding, req model.ExportRequest, settings model.Settings) JSONExportEntry {
	listen := bindingListen(b, settings)
	host := ResolveHost(listen, req.ExportHost, settings.ExportHost)
	socks5URL, httpURL := bindingURLs(b, host)

	bindType := b.TargetType
	if bindType == "" {
		bindType = b.PoolKind
	}

	groupName := b.GroupName
	nodeName := ""
	nodeUID := ""
	if b.TargetType == "group" {
		if groupName == "" {
			groupName = b.TargetName
		}
	} else {
		nodeName = b.TargetName
		nodeUID = b.TargetRef
	}

	latency := b.VerifyLatencyMS
	if latency <= 0 {
		latency = b.NodeLatencyMS
	}

	status := "unknown"
	switch {
	case b.VerifyStatus != "" && b.VerifyStatus != "unknown":
		status = b.VerifyStatus
	case b.NodeStatus != "":
		status = b.NodeStatus
	}

	return JSONExportEntry{
		Port:         b.Port,
		Protocol:     normalizeProtocol(b.Protocol),
		Host:         host,
		Listen:       listen,
		Socks5URL:    socks5URL,
		HTTPURL:      httpURL,
		Username:     b.Username,
		Password:     b.Password,
		PoolName:     b.PoolName,
		BindType:     bindType,
		GroupName:    groupName,
		Subscription: b.SubscriptionName,
		NodeName:     nodeName,
		NodeType:     b.NodeType,
		LatencyMS:    latency,
		Status:       status,
		ExitIP:       b.ExitIP,
		Country:      b.ExitCountry,
		ASN:          b.ExitASN,
		NodeUID:      nodeUID,
	}
}

func renderCSV(bindings []model.PortBinding, req model.ExportRequest, template string, settings model.Settings) (string, int, error) {
	var buf bytes.Buffer
	if req.UTF8BOM {
		buf.WriteString(utf8BOM)
	}
	w := csv.NewWriter(&buf)

	switch template {
	case "standard":
		header := []string{
			"port", "protocol", "listen", "export_host", "socks5_url", "http_url",
			"username", "password", "pool_name", "bind_type", "group_name", "subscription",
			"node_name", "node_type", "latency_ms", "status", "exit_ip", "country", "asn", "node_uid",
		}
		if err := w.Write(header); err != nil {
			return "", 0, err
		}
		for _, b := range bindings {
			e := buildEntry(b, req, settings)
			row := []string{
				strconv.Itoa(e.Port),
				e.Protocol,
				e.Listen,
				e.Host,
				e.Socks5URL,
				e.HTTPURL,
				e.Username,
				e.Password,
				sanitizeCSVCell(e.PoolName),
				e.BindType,
				sanitizeCSVCell(e.GroupName),
				sanitizeCSVCell(e.Subscription),
				sanitizeCSVCell(e.NodeName),
				sanitizeCSVCell(e.NodeType),
				strconv.Itoa(e.LatencyMS),
				e.Status,
				e.ExitIP,
				sanitizeCSVCell(e.Country),
				sanitizeCSVCell(e.ASN),
				e.NodeUID,
			}
			if err := w.Write(row); err != nil {
				return "", 0, err
			}
		}
	case "simple":
		header := []string{"protocol", "host", "port", "username", "password", "tag", "country"}
		if err := w.Write(header); err != nil {
			return "", 0, err
		}
		reqScheme := normalizeScheme(req.Scheme)
		for _, b := range bindings {
			listen := bindingListen(b, settings)
			host := ResolveHost(listen, req.ExportHost, settings.ExportHost)
			proto := normalizeProtocol(b.Protocol)
			simpleProto := "socks5"
			switch proto {
			case "mixed":
				if reqScheme != "" {
					simpleProto = reqScheme
				} else {
					simpleProto = "socks5"
				}
			case "socks":
				simpleProto = "socks5"
			case "http":
				simpleProto = "http"
			default:
				simpleProto = proto
			}
			tag := firstNonEmpty(b.TargetName, b.GroupName, b.PoolName, b.TargetRef)
			row := []string{
				simpleProto,
				host,
				strconv.Itoa(b.Port),
				b.Username,
				b.Password,
				sanitizeCSVCell(tag),
				sanitizeCSVCell(b.ExitCountry),
			}
			if err := w.Write(row); err != nil {
				return "", 0, err
			}
		}
	default:
		return "", 0, fmt.Errorf("unsupported csv template: %q", template)
	}

	w.Flush()
	if err := w.Error(); err != nil {
		return "", 0, err
	}
	return buf.String(), len(bindings), nil
}

// sanitizeCSVCell neutralizes spreadsheet formula injection (CWE-1236) in untrusted
// metadata cells by prefixing formula-triggering values with a leading single quote.
func sanitizeCSVCell(val string) string {
	if val == "" {
		return val
	}
	trimmed := strings.TrimLeft(val, " \t\r\n")
	if trimmed != "" {
		switch trimmed[0] {
		case '=', '+', '-', '@':
			return "'" + val
		}
	}
	if val[0] == '\t' || val[0] == '\r' {
		return "'" + val
	}
	return val
}

func renderJSON(bindings []model.PortBinding, req model.ExportRequest, settings model.Settings, now int64) (string, int, error) {
	entries := make([]JSONExportEntry, 0, len(bindings))
	aliveCount := 0
	for _, b := range bindings {
		if IsBindingAlive(b) {
			aliveCount++
		}
		entries = append(entries, buildEntry(b, req, settings))
	}
	doc := JSONExportDocument{
		GeneratedAt: now,
		Total:       len(entries),
		AliveCount:  aliveCount,
		Entries:     entries,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", 0, err
	}
	return string(raw) + "\n", len(entries), nil
}

func renderTXT(bindings []model.PortBinding, req model.ExportRequest, template string, settings model.Settings) (string, int, error) {
	lines := make([]string, 0, len(bindings))
	reqScheme := normalizeScheme(req.Scheme)

	switch template {
	case "hostport":
		for _, b := range bindings {
			listen := bindingListen(b, settings)
			host := strings.Trim(ResolveHost(listen, req.ExportHost, settings.ExportHost), "[]")
			hp := net.JoinHostPort(host, strconv.Itoa(b.Port))
			if b.Username != "" || b.Password != "" {
				lines = append(lines, fmt.Sprintf("%s:%s:%s", hp, b.Username, b.Password))
			} else {
				lines = append(lines, hp)
			}
		}
	case "url":
		for _, b := range bindings {
			proto := normalizeProtocol(b.Protocol)
			var scheme string
			switch reqScheme {
			case "http":
				if proto == "socks" {
					continue
				}
				scheme = "http"
			case "socks5":
				if proto == "http" {
					continue
				}
				scheme = "socks5"
			default:
				if proto == "http" {
					scheme = "http"
				} else {
					scheme = "socks5"
				}
			}
			listen := bindingListen(b, settings)
			host := ResolveHost(listen, req.ExportHost, settings.ExportHost)
			lines = append(lines, ProxyURL(scheme, host, b.Port, b.Username, b.Password))
		}
	default:
		return "", 0, fmt.Errorf("unsupported txt template: %q", template)
	}

	if len(lines) == 0 {
		return "", 0, nil
	}
	return strings.Join(lines, "\n") + "\n", len(lines), nil
}

func renderEnv(bindings []model.PortBinding, req model.ExportRequest, template string, settings model.Settings) (string, int, error) {
	switch template {
	case "pwsh", "powershell", "bash", "sh", "zsh", "cmd", "dotenv", "env":
	default:
		return "", 0, fmt.Errorf("unsupported env template: %q", template)
	}

	if len(bindings) == 0 {
		return "", 0, nil
	}

	b := bindings[0]
	listen := bindingListen(b, settings)
	host := ResolveHost(listen, req.ExportHost, settings.ExportHost)
	proto := normalizeProtocol(b.Protocol)
	reqScheme := normalizeScheme(req.Scheme)

	var httpURL, allURL string
	switch proto {
	case "mixed":
		httpURL = ProxyURL("http", host, b.Port, b.Username, b.Password)
		allURL = ProxyURL("socks5", host, b.Port, b.Username, b.Password)
		if reqScheme == "http" {
			allURL = httpURL
		} else if reqScheme == "socks5" {
			httpURL = allURL
		}
	case "http":
		httpURL = ProxyURL("http", host, b.Port, b.Username, b.Password)
		allURL = httpURL
	default:
		allURL = ProxyURL("socks5", host, b.Port, b.Username, b.Password)
		httpURL = allURL
	}

	var out string
	switch template {
	case "pwsh", "powershell":
		out = fmt.Sprintf(
			"$env:HTTP_PROXY = %q\n$env:HTTPS_PROXY = %q\n$env:ALL_PROXY = %q\n",
			httpURL, httpURL, allURL,
		)
	case "bash", "sh", "zsh":
		out = fmt.Sprintf(
			"export HTTP_PROXY=%q\nexport HTTPS_PROXY=%q\nexport ALL_PROXY=%q\n",
			httpURL, httpURL, allURL,
		)
	case "cmd":
		out = fmt.Sprintf(
			"set HTTP_PROXY=%s\nset HTTPS_PROXY=%s\nset ALL_PROXY=%s\n",
			httpURL, httpURL, allURL,
		)
	case "dotenv", "env":
		out = fmt.Sprintf(
			"HTTP_PROXY=%s\nHTTPS_PROXY=%s\nALL_PROXY=%s\n",
			httpURL, httpURL, allURL,
		)
	}

	return out, 1, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
