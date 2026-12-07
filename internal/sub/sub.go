package sub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"sub2proxy/internal/model"
	"sub2proxy/internal/parser"
	"sub2proxy/internal/store"
)

const (
	defaultUserAgent   = "clash-meta/2.4.0"
	defaultHTTPTimeout = 45 * time.Second
	maxResponseBytes   = 20 * 1024 * 1024 // 20 MiB
)

// ErrSyncInProgress is returned when a sync for the same subscription ID is already running.
var ErrSyncInProgress = errors.New("subscription sync already in progress")

var defaultUserAgentOptions = []model.UserAgentOption{
	{
		Label:       "Clash Meta",
		Value:       "clash-meta/2.4.0",
		Description: "General Clash/Mihomo subscriptions, best compatibility",
	},
	{
		Label:       "Mihomo",
		Value:       "mihomo/1.18.0",
		Description: "Providers returning Clash Meta / Mihomo YAML format",
	},
	{
		Label:       "Clash Verge",
		Value:       "clash-verge/1.7.7",
		Description: "Simulate Clash Verge desktop client",
	},
	{
		Label:       "sing-box",
		Value:       "sing-box/1.14.0",
		Description: "Providers returning native sing-box JSON configuration",
	},
	{
		Label:       "v2rayN",
		Value:       "v2rayN/6.0",
		Description: "Providers returning Base64 or plain share URI lists",
	},
	{
		Label:       "Shadowrocket",
		Value:       "Shadowrocket/1995",
		Description: "Mobile subscription compatible URI/Base64 format",
	},
}

var cronSpecParser = cron.NewParser(
	cron.Second | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor,
)

// Option configures optional dependencies on Service.
type Option func(*Service)

// WithProxyURLProvider sets a callback returning a local proxy URL used when a subscription has use_proxy enabled.
func WithProxyURLProvider(fn func() string) Option {
	return func(s *Service) {
		s.proxyURLProvider = fn
	}
}

// WithEventHandler sets a callback for emitting subscription lifecycle events (e.g. "subscription.sync").
func WithEventHandler(fn func(eventType string, data any)) Option {
	return func(s *Service) {
		s.onEvent = fn
	}
}

// WithOnNodesChanged sets a callback invoked whenever persisted nodes change (sync, manual import, delete).
func WithOnNodesChanged(fn func()) Option {
	return func(s *Service) {
		s.onNodesChanged = fn
	}
}

// WithHTTPTimeout overrides the default 45s HTTP request timeout (useful for tests).
func WithHTTPTimeout(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.httpTimeout = d
		}
	}
}

// Service manages subscription CRUD, scheduled/manual syncing, filtering, and manual node imports.
type Service struct {
	store            *store.Store
	proxyURLProvider func() string
	onEvent          func(eventType string, data any)
	onNodesChanged   func()
	httpTimeout      time.Duration

	schedMu     sync.Mutex
	scheduler   *cron.Cron
	entries     map[int64]cron.EntryID
	schedCtx    context.Context
	schedCancel context.CancelFunc
	running     bool

	syncMu  sync.Mutex
	syncing map[int64]bool
}

// New creates a new subscription Service backed by st.
func New(st *store.Store, opts ...Option) *Service {
	svc := &Service{
		store:       st,
		httpTimeout: defaultHTTPTimeout,
		scheduler:   cron.New(cron.WithSeconds()),
		entries:     make(map[int64]cron.EntryID),
		syncing:     make(map[int64]bool),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

// SetProxyURLProvider updates the local proxy URL provider callback.
func (s *Service) SetProxyURLProvider(fn func() string) {
	s.proxyURLProvider = fn
}

// SetEventHandler updates the event emission callback.
func (s *Service) SetEventHandler(fn func(eventType string, data any)) {
	s.onEvent = fn
}

// SetOnNodesChanged updates the callback invoked when nodes change.
func (s *Service) SetOnNodesChanged(fn func()) {
	s.onNodesChanged = fn
}

// UserAgentOptions returns preset User-Agent choices for fetching subscriptions.
func UserAgentOptions() []model.UserAgentOption {
	out := make([]model.UserAgentOption, len(defaultUserAgentOptions))
	copy(out, defaultUserAgentOptions)
	return out
}

// UserAgentOptions returns preset User-Agent choices for fetching subscriptions.
func (s *Service) UserAgentOptions() []model.UserAgentOption {
	return UserAgentOptions()
}

// StartScheduler loads enabled subscriptions and starts the cron scheduler.
func (s *Service) StartScheduler() error {
	subs, err := s.store.ListSubscriptions()
	if err != nil {
		return fmt.Errorf("sub: load subscriptions for scheduler: %w", err)
	}

	s.schedMu.Lock()
	if s.running {
		s.schedMu.Unlock()
		return nil
	}
	s.scheduler = cron.New(cron.WithSeconds())
	s.entries = make(map[int64]cron.EntryID)
	s.schedCtx, s.schedCancel = context.WithCancel(context.Background())

	for i := range subs {
		s.scheduleLocked(&subs[i])
	}
	s.scheduler.Start()
	s.running = true
	s.schedMu.Unlock()
	return nil
}

// StopScheduler stops the cron scheduler and cancels any scheduled syncs in flight.
func (s *Service) StopScheduler() {
	s.schedMu.Lock()
	if !s.running {
		s.schedMu.Unlock()
		return
	}
	cancel := s.schedCancel
	sched := s.scheduler
	s.entries = make(map[int64]cron.EntryID)
	s.running = false
	s.schedCancel = nil
	s.schedCtx = nil
	s.schedMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if sched != nil {
		sched.Stop()
	}
}

// RefreshSchedule updates or removes the cron entry for a single subscription.
func (s *Service) RefreshSchedule(subID int64) error {
	item, err := s.store.GetSubscription(subID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.removeSchedule(subID)
			return nil
		}
		return err
	}

	s.schedMu.Lock()
	defer s.schedMu.Unlock()

	s.removeLocked(subID)
	if s.scheduler == nil {
		s.scheduler = cron.New(cron.WithSeconds())
	}
	s.scheduleLocked(item)
	return nil
}

func (s *Service) removeSchedule(subID int64) {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	s.removeLocked(subID)
}

func (s *Service) removeLocked(subID int64) {
	if entryID, ok := s.entries[subID]; ok {
		if s.scheduler != nil {
			s.scheduler.Remove(entryID)
		}
		delete(s.entries, subID)
	}
}

func (s *Service) scheduleLocked(sub *model.Subscription) {
	if sub == nil || !sub.Enabled || sub.SourceType == "manual" {
		return
	}
	spec, err := normalizeCronSpec(sub.SyncMode, sub.CronExpr)
	if err != nil || spec == "" {
		return
	}
	subID := sub.ID
	entryID, err := s.scheduler.AddFunc(spec, func() {
		ctx := s.currentSchedContext()
		_ = s.Sync(ctx, subID)
	})
	if err != nil {
		return
	}
	s.entries[subID] = entryID
}

func (s *Service) currentSchedContext() context.Context {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.schedCtx != nil {
		return s.schedCtx
	}
	return context.Background()
}

// ScheduledCount returns the number of currently registered cron entries.
func (s *Service) ScheduledCount() int {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return len(s.entries)
}

// List returns all subscriptions.
func (s *Service) List() ([]model.Subscription, error) {
	return s.store.ListSubscriptions()
}

// Get returns a single subscription by ID.
func (s *Service) Get(id int64) (*model.Subscription, error) {
	return s.store.GetSubscription(id)
}

// Create validates and creates a new subscription, registering its schedule if configured.
func (s *Service) Create(req model.SubscriptionRequest) (*model.Subscription, error) {
	normalized, err := validateSubscriptionRequest(req, nil)
	if err != nil {
		return nil, err
	}
	item, err := s.store.CreateSubscription(normalized)
	if err != nil {
		return nil, err
	}
	_ = s.RefreshSchedule(item.ID)
	return item, nil
}

// Update validates and updates an existing subscription, refreshing its schedule.
func (s *Service) Update(id int64, req model.SubscriptionRequest) (*model.Subscription, error) {
	existing, err := s.store.GetSubscription(id)
	if err != nil {
		return nil, err
	}
	normalized, err := validateSubscriptionRequest(req, existing)
	if err != nil {
		return nil, err
	}
	item, err := s.store.UpdateSubscription(id, normalized)
	if err != nil {
		return nil, err
	}
	_ = s.RefreshSchedule(item.ID)
	return item, nil
}

// Delete removes a subscription, cancels its schedule, and notifies node listeners.
func (s *Service) Delete(id int64) error {
	s.removeSchedule(id)
	if err := s.store.DeleteSubscription(id); err != nil {
		return err
	}
	s.notifyNodesChanged()
	return nil
}

// ListSyncHistory returns recent sync history records for subID (or all subscriptions when subID <= 0).
func (s *Service) ListSyncHistory(subID int64, limit int) ([]model.SyncHistory, error) {
	return s.store.ListSyncHistory(subID, limit)
}

// Sync fetches, parses, filters, and persists nodes for a single subscription.
func (s *Service) Sync(ctx context.Context, subID int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if !s.beginSync(subID) {
		return fmt.Errorf("%w (subscription %d)", ErrSyncInProgress, subID)
	}
	defer s.endSync(subID)

	item, err := s.store.GetSubscription(subID)
	if err != nil {
		return err
	}
	if item.SourceType == "manual" {
		return fmt.Errorf("manual subscription %d (%s) cannot be synced remotely", item.ID, item.Name)
	}

	startedAt := time.Now().Unix()
	_ = s.store.UpdateSubscriptionSyncState(subID, "syncing", "", 0, nil, nil, nil)
	s.emitEvent("subscription.sync", map[string]any{
		"subscription_id": subID,
		"name":            item.Name,
		"status":          "syncing",
	})

	failSync := func(syncErr error, parsedCount, filteredCount int) error {
		finishedAt := time.Now().Unix()
		_ = s.store.AddSyncHistory(model.SyncHistory{
			SubscriptionID: subID,
			StartedAt:      startedAt,
			FinishedAt:     finishedAt,
			Status:         "error",
			ParsedCount:    parsedCount,
			FilteredCount:  filteredCount,
			ErrorMessage:   syncErr.Error(),
		})
		_ = s.store.UpdateSubscriptionSyncState(subID, "error", syncErr.Error(), finishedAt, nil, nil, nil)
		s.emitEvent("subscription.sync", map[string]any{
			"subscription_id": subID,
			"name":            item.Name,
			"status":          "error",
			"parsed_count":    parsedCount,
			"filtered_count":  filteredCount,
			"error":           syncErr.Error(),
		})
		return syncErr
	}

	body, userInfo, err := s.fetchSubscriptionSource(ctx, item)
	if err != nil {
		return failSync(err, 0, 0)
	}

	parsed, err := parser.ParseSubscriptionNodes(body)
	if err != nil {
		return failSync(fmt.Errorf("parse subscription nodes: %w", err), 0, 0)
	}
	if len(parsed) == 0 {
		return failSync(errors.New("subscription parsed 0 nodes; existing nodes preserved"), 0, 0)
	}

	filtered, err := s.filterWithSettings(parsed, item.IncludeRegex, item.ExcludeRegex)
	if err != nil {
		return failSync(err, len(parsed), 0)
	}
	if len(filtered) == 0 {
		return failSync(
			fmt.Errorf("subscription filtered to 0 nodes (parsed %d); existing nodes preserved", len(parsed)),
			len(parsed),
			0,
		)
	}
	if err := ctx.Err(); err != nil {
		return failSync(err, len(parsed), len(filtered))
	}

	added, removed, err := s.store.ReplaceSubscriptionNodes(subID, filtered)
	if err != nil {
		return failSync(fmt.Errorf("replace subscription nodes: %w", err), len(parsed), len(filtered))
	}

	finishedAt := time.Now().Unix()
	_ = s.store.AddSyncHistory(model.SyncHistory{
		SubscriptionID: subID,
		StartedAt:      startedAt,
		FinishedAt:     finishedAt,
		Status:         "ok",
		ParsedCount:    len(parsed),
		FilteredCount:  len(filtered),
		AddedCount:     added,
		RemovedCount:   removed,
	})

	if err := s.store.UpdateSubscriptionSyncState(
		subID,
		"ok",
		"",
		finishedAt,
		userInfo.UsedBytes,
		userInfo.TotalBytes,
		userInfo.ExpireAt,
	); err != nil {
		return fmt.Errorf("update subscription sync state: %w", err)
	}

	s.emitEvent("subscription.sync", map[string]any{
		"subscription_id": subID,
		"name":            item.Name,
		"status":          "ok",
		"parsed_count":    len(parsed),
		"filtered_count":  len(filtered),
		"added_count":     added,
		"removed_count":   removed,
		"node_count":      len(filtered),
	})
	s.notifyNodesChanged()
	return nil
}

// SyncAll syncs all enabled non-manual subscriptions sequentially.
func (s *Service) SyncAll(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	items, err := s.store.ListSubscriptions()
	if err != nil {
		return err
	}

	var errs []error
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if !item.Enabled || item.SourceType == "manual" {
			continue
		}
		if err := s.Sync(ctx, item.ID); err != nil {
			errs = append(errs, fmt.Errorf("subscription %d (%s): %w", item.ID, item.Name, err))
		}
	}
	return errors.Join(errs...)
}

// ImportManual parses nodes from raw content or a local file path, applies optional regex filters,
// and upserts them into a manual subscription.
func (s *Service) ImportManual(req model.ManualImportRequest) (*model.ManualImportResponse, error) {
	if err := validateRegexPair(req.IncludeRegex, req.ExcludeRegex); err != nil {
		return nil, err
	}

	var (
		raw []byte
		err error
	)
	switch {
	case strings.TrimSpace(req.Content) != "":
		raw = []byte(req.Content)
	case strings.TrimSpace(req.FilePath) != "":
		raw, err = os.ReadFile(strings.TrimSpace(req.FilePath))
		if err != nil {
			return nil, fmt.Errorf("read manual import file: %w", err)
		}
	default:
		return nil, errors.New("content or file_path is required")
	}

	parsed, err := parser.ParseSubscriptionNodes(raw)
	if err != nil {
		return nil, fmt.Errorf("parse manual import content: %w", err)
	}
	if len(parsed) == 0 {
		return nil, errors.New("no valid proxy nodes found in input")
	}

	filtered, err := s.filterWithSettings(parsed, req.IncludeRegex, req.ExcludeRegex)
	if err != nil {
		return nil, err
	}
	skipped := len(parsed) - len(filtered)
	if len(filtered) == 0 {
		return nil, fmt.Errorf("all %d parsed nodes were excluded by filter rules", len(parsed))
	}

	manualSub, err := s.store.GetOrCreateManualSubscription(req.Name)
	if err != nil {
		return nil, err
	}

	imported, err := s.store.UpsertManualNodes(manualSub.ID, filtered)
	if err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	_ = s.store.UpdateSubscriptionSyncState(manualSub.ID, "ok", "", now, nil, nil, nil)

	unsupportedCount := 0
	for _, n := range filtered {
		if strings.TrimSpace(n.UnsupportedReason) != "" {
			unsupportedCount++
		}
	}
	warning := ""
	if unsupportedCount > 0 {
		warning = fmt.Sprintf("%d imported node(s) have protocol compatibility warnings", unsupportedCount)
	}

	s.emitEvent("subscription.sync", map[string]any{
		"subscription_id": manualSub.ID,
		"name":            manualSub.Name,
		"status":          "ok",
		"imported":        imported,
		"skipped":         skipped,
	})
	s.notifyNodesChanged()

	return &model.ManualImportResponse{
		SubscriptionID: manualSub.ID,
		Imported:       imported,
		Skipped:        skipped,
		Warning:        warning,
	}, nil
}

// PreviewFilter evaluates include/exclude regex filters against either an existing subscription's
// stored nodes or raw subscription content without mutating any persisted data.
func (s *Service) PreviewFilter(req model.FilterPreviewRequest) (*model.FilterPreviewResponse, error) {
	if err := validateRegexPair(req.IncludeRegex, req.ExcludeRegex); err != nil {
		return nil, err
	}

	var source []model.ParsedNode
	switch {
	case req.SubscriptionID > 0:
		if _, err := s.store.GetSubscription(req.SubscriptionID); err != nil {
			return nil, err
		}
		storedNodes, err := s.store.ListNodesBySubscription(req.SubscriptionID)
		if err != nil {
			return nil, err
		}
		source = make([]model.ParsedNode, 0, len(storedNodes))
		for _, n := range storedNodes {
			source = append(source, model.ParsedNode{
				UID:               n.UID,
				Name:              n.DisplayName(),
				Type:              n.Type,
				Server:            n.Server,
				ServerPort:        n.ServerPort,
				Raw:               n.Raw,
				RawJSON:           n.RawJSON,
				UnsupportedReason: n.UnsupportedReason,
			})
		}
	case strings.TrimSpace(req.Content) != "":
		parsed, err := parser.ParseSubscriptionNodes([]byte(req.Content))
		if err != nil {
			return nil, fmt.Errorf("parse preview content: %w", err)
		}
		source = parsed
	default:
		return nil, errors.New("subscription_id or content is required")
	}

	matched, err := s.filterWithSettings(source, req.IncludeRegex, req.ExcludeRegex)
	if err != nil {
		return nil, err
	}
	return &model.FilterPreviewResponse{
		Total:    len(source),
		Matched:  len(matched),
		Excluded: len(source) - len(matched),
		Items:    matched,
	}, nil
}

type subscriptionUserInfo struct {
	UsedBytes  *int64
	TotalBytes *int64
	ExpireAt   *int64
}

func (s *Service) fetchSubscriptionSource(ctx context.Context, item *model.Subscription) ([]byte, subscriptionUserInfo, error) {
	switch item.SourceType {
	case "http":
		return s.fetchHTTP(ctx, item)
	case "file":
		if err := ctx.Err(); err != nil {
			return nil, subscriptionUserInfo{}, err
		}
		path := strings.TrimSpace(item.URL)
		if path == "" {
			return nil, subscriptionUserInfo{}, errors.New("subscription file path is empty")
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, subscriptionUserInfo{}, fmt.Errorf("read subscription file %q: %w", path, err)
		}
		return body, subscriptionUserInfo{}, nil
	default:
		return nil, subscriptionUserInfo{}, fmt.Errorf("unsupported subscription source_type %q", item.SourceType)
	}
}

func (s *Service) fetchHTTP(ctx context.Context, item *model.Subscription) ([]byte, subscriptionUserInfo, error) {
	timeout := s.httpTimeout
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}

	initialURL, err := url.Parse(item.URL)
	if err != nil || initialURL.Host == "" {
		return nil, subscriptionUserInfo{}, fmt.Errorf("invalid subscription URL")
	}
	allowPrivateRedirect := isPrivateOrLocalHost(ctx, initialURL.Hostname())

	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			scheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
			if scheme != "http" && scheme != "https" {
				return fmt.Errorf("unsupported redirect scheme %q", req.URL.Scheme)
			}
			prev := via[len(via)-1]
			if strings.EqualFold(prev.URL.Scheme, "https") && scheme == "http" {
				return errors.New("refusing insecure https to http redirect")
			}
			if !sameHTTPOrigin(prev.URL, req.URL) {
				req.Header.Del("Referer")
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			if !allowPrivateRedirect && isPrivateOrLocalHost(req.Context(), req.URL.Hostname()) {
				return errors.New("refusing redirect to loopback or private network address")
			}
			return nil
		},
	}
	if item.UseProxy {
		proxyRaw := ""
		if s.proxyURLProvider != nil {
			proxyRaw = strings.TrimSpace(s.proxyURLProvider())
		}
		if proxyRaw == "" {
			return nil, subscriptionUserInfo{}, errors.New("subscription requires a local proxy, but none is active")
		}
		proxyURL, err := url.Parse(proxyRaw)
		if err != nil || proxyURL.Scheme == "" || proxyURL.Host == "" {
			return nil, subscriptionUserInfo{}, errors.New("invalid local proxy URL")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		defer transport.CloseIdleConnections()
		transport.Proxy = http.ProxyURL(proxyURL)
		client.Transport = transport
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, item.URL, nil)
	if err != nil {
		return nil, subscriptionUserInfo{}, fmt.Errorf("build subscription request: %w", err)
	}
	ua := strings.TrimSpace(item.UserAgent)
	if ua == "" {
		ua = defaultUserAgent
	}
	req.Header.Set("User-Agent", ua)

	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return nil, subscriptionUserInfo{}, fmt.Errorf("subscription request failed: %w", urlErr.Err)
		}
		return nil, subscriptionUserInfo{}, fmt.Errorf("subscription request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, subscriptionUserInfo{}, fmt.Errorf("subscription HTTP status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, subscriptionUserInfo{}, fmt.Errorf("read subscription response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, subscriptionUserInfo{}, fmt.Errorf("subscription response exceeds %d MiB", maxResponseBytes/(1024*1024))
	}

	info := parseSubscriptionUserInfo(resp.Header.Get("Subscription-Userinfo"))
	return body, info, nil
}

func sameHTTPOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func isPrivateOrLocalHost(ctx context.Context, host string) bool {
	clean := strings.Trim(strings.TrimSpace(strings.ToLower(host)), "[]")
	if clean == "" || clean == "localhost" || strings.HasSuffix(clean, ".localhost") || strings.HasSuffix(clean, ".local") {
		return true
	}
	if ip := net.ParseIP(clean); ip != nil {
		return isNonPublicIP(ip)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, clean)
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if isNonPublicIP(addr.IP) {
			return true
		}
	}
	return false
}

func isNonPublicIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

// parseSubscriptionUserInfo parses standard Clash/airport "Subscription-Userinfo" header values:
// e.g. "upload=1024; download=2048; total=1073741824; expire=1798761600".
func parseSubscriptionUserInfo(header string) subscriptionUserInfo {
	var (
		info      subscriptionUserInfo
		used      int64
		hasUsed   bool
		total     int64
		hasTotal  bool
		expire    int64
		hasExpire bool
	)
	for _, part := range strings.Split(header, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		valStr := strings.TrimSpace(kv[1])
		v, err := parseFlexibleInt64(valStr)
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(kv[0])) {
		case "upload", "download":
			used += v
			hasUsed = true
		case "total":
			total = v
			hasTotal = true
		case "expire":
			// Normalize millisecond timestamps to Unix seconds if a provider uses ms.
			if v > 1_000_000_000_000 {
				v = v / 1000
			}
			expire = v
			hasExpire = true
		}
	}
	if hasUsed {
		info.UsedBytes = &used
	}
	if hasTotal {
		info.TotalBytes = &total
	}
	if hasExpire {
		info.ExpireAt = &expire
	}
	return info
}

func parseFlexibleInt64(s string) (int64, error) {
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return int64(f), nil
}

func (s *Service) filterWithSettings(nodes []model.ParsedNode, includeRegex, excludeRegex string) ([]model.ParsedNode, error) {
	settings, err := s.store.GetSettings()
	if err != nil {
		return nil, fmt.Errorf("load subscription filter settings: %w", err)
	}
	if !settings.BuiltinJunkFilter {
		return filterParsedNodes(nodes, includeRegex, excludeRegex)
	}
	pattern := strings.TrimSpace(settings.BuiltinJunkRegex)
	if pattern == "" {
		pattern = model.DefaultBuiltinJunkRegex
	}
	junkRe, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid builtin_junk_regex: %w", err)
	}
	return filterParsedNodesWithJunk(nodes, includeRegex, excludeRegex, junkRe)
}

func filterParsedNodes(nodes []model.ParsedNode, includeRegex, excludeRegex string) ([]model.ParsedNode, error) {
	return filterParsedNodesWithJunk(nodes, includeRegex, excludeRegex, nil)
}

func filterParsedNodesWithJunk(nodes []model.ParsedNode, includeRegex, excludeRegex string, junkRe *regexp.Regexp) ([]model.ParsedNode, error) {
	var (
		incRe *regexp.Regexp
		excRe *regexp.Regexp
		err   error
	)
	if strings.TrimSpace(includeRegex) != "" {
		incRe, err = regexp.Compile(includeRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid include_regex: %w", err)
		}
	}
	if strings.TrimSpace(excludeRegex) != "" {
		excRe, err = regexp.Compile(excludeRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid exclude_regex: %w", err)
		}
	}

	matched := make([]model.ParsedNode, 0, len(nodes))
	for _, n := range nodes {
		if junkRe != nil && junkRe.MatchString(n.Name) {
			continue
		}
		if incRe != nil && !matchesParsedNode(incRe, n) {
			continue
		}
		if excRe != nil && matchesParsedNode(excRe, n) {
			continue
		}
		matched = append(matched, n)
	}
	return matched, nil
}

func matchesParsedNode(re *regexp.Regexp, n model.ParsedNode) bool {
	return re.MatchString(n.Name) || re.MatchString(n.Type) || re.MatchString(n.Server)
}

func validateRegexPair(includeRegex, excludeRegex string) error {
	if strings.TrimSpace(includeRegex) != "" {
		if _, err := regexp.Compile(includeRegex); err != nil {
			return fmt.Errorf("invalid include_regex: %w", err)
		}
	}
	if strings.TrimSpace(excludeRegex) != "" {
		if _, err := regexp.Compile(excludeRegex); err != nil {
			return fmt.Errorf("invalid exclude_regex: %w", err)
		}
	}
	return nil
}

func sanitizeSubscriptionURL(raw string) string {
	s := strings.ReplaceAll(raw, "\x1b[200~", "")
	s = strings.ReplaceAll(s, "\x1b[201~", "")
	s = strings.TrimPrefix(s, "[200~")
	s = strings.TrimSuffix(s, "[201~")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			continue
		case r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\ufeff' || r == '\u2060':
			continue
		default:
			b.WriteRune(r)
		}
	}
	s = strings.TrimSpace(b.String())
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '\'' && s[len(s)-1] == '\'') ||
			(s[0] == '`' && s[len(s)-1] == '`') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

func redactURLForError(raw string) string {
	s := raw
	if q := strings.IndexByte(s, '?'); q >= 0 {
		s = s[:q] + "?..."
	}
	if len(s) > 48 {
		s = s[:48] + "..."
	}
	return s
}

func validateSubscriptionRequest(req model.SubscriptionRequest, existing *model.Subscription) (model.SubscriptionRequest, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.URL = sanitizeSubscriptionURL(req.URL)
	req.SourceType = strings.ToLower(strings.TrimSpace(req.SourceType))
	req.UserAgent = strings.TrimSpace(req.UserAgent)
	req.SyncMode = strings.ToLower(strings.TrimSpace(req.SyncMode))
	req.CronExpr = strings.TrimSpace(req.CronExpr)

	if req.Name == "" {
		return req, errors.New("subscription name is required")
	}

	if req.SourceType == "" {
		if existing != nil {
			req.SourceType = existing.SourceType
		} else {
			req.SourceType = "http"
		}
	}
	switch req.SourceType {
	case "http":
		if req.URL == "" {
			return req, errors.New("subscription url is required for http source")
		}
		u, err := url.Parse(req.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return req, fmt.Errorf("subscription url must be a valid http:// or https:// URL (got %q)", redactURLForError(req.URL))
		}
		if req.UserAgent == "" {
			req.UserAgent = defaultUserAgent
		}
	case "file":
		if req.URL == "" {
			return req, errors.New("subscription file path is required for file source")
		}
	case "manual":
		if req.URL == "" {
			req.URL = "manual://local"
		}
	default:
		return req, fmt.Errorf("unsupported source_type %q (must be http, file, or manual)", req.SourceType)
	}

	if req.SyncMode == "" {
		if existing != nil {
			req.SyncMode = existing.SyncMode
		} else {
			req.SyncMode = "off"
		}
	}
	switch req.SyncMode {
	case "off":
		// No schedule required.
	case "interval", "cron":
		if req.CronExpr == "" {
			return req, fmt.Errorf("cron_expr is required when sync_mode is %q", req.SyncMode)
		}
		if _, err := normalizeCronSpec(req.SyncMode, req.CronExpr); err != nil {
			return req, err
		}
	default:
		return req, fmt.Errorf("unsupported sync_mode %q (must be off, interval, or cron)", req.SyncMode)
	}

	if err := validateRegexPair(req.IncludeRegex, req.ExcludeRegex); err != nil {
		return req, err
	}

	return req, nil
}

// normalizeCronSpec converts shorthand intervals ("6h", "12h", "24h") and 5/6-field cron expressions
// into a cron specification accepted by cron.New(cron.WithSeconds()).
func normalizeCronSpec(syncMode, rawExpr string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(syncMode))
	expr := strings.TrimSpace(rawExpr)
	if mode == "off" || expr == "" {
		return "", nil
	}

	var spec string
	switch {
	case strings.HasPrefix(expr, "@"):
		spec = expr
	default:
		if d, err := time.ParseDuration(expr); err == nil {
			if d < time.Second {
				return "", fmt.Errorf("sync interval %q must be at least 1s", expr)
			}
			spec = "@every " + expr
		} else if len(strings.Fields(expr)) == 5 {
			spec = "0 " + expr
		} else {
			spec = expr
		}
	}

	if _, err := cronSpecParser.Parse(spec); err != nil {
		return "", fmt.Errorf("invalid cron_expr %q: %w", rawExpr, err)
	}
	return spec, nil
}

func (s *Service) beginSync(subID int64) bool {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if s.syncing[subID] {
		return false
	}
	s.syncing[subID] = true
	return true
}

func (s *Service) endSync(subID int64) {
	s.syncMu.Lock()
	delete(s.syncing, subID)
	s.syncMu.Unlock()
}

func (s *Service) emitEvent(eventType string, data any) {
	if s.onEvent != nil {
		s.onEvent(eventType, data)
	}
}

func (s *Service) notifyNodesChanged() {
	if s.onNodesChanged != nil {
		s.onNodesChanged()
	}
}
