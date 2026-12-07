package pool

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"

	"sub2proxy/internal/core"
	"sub2proxy/internal/model"
	"sub2proxy/internal/parser"
	"sub2proxy/internal/store"
)

const (
	defaultStartPort = 20000
	minPort          = 1
	maxPort          = 65535
)

// GroupResolver is the narrow dependency interface required to resolve node groups.
type GroupResolver interface {
	ResolveGroupNodes(groupID int64) ([]model.Node, error)
	Get(id int64) (*model.NodeGroup, error)
}

// PortCheckFunc reports whether listen:port is currently available to bind on the host OS.
type PortCheckFunc func(listen string, port int) bool

// Service manages proxy pools, sticky port allocation, and concrete port bindings.
type Service struct {
	mu        sync.Mutex
	store     *store.Store
	groups    GroupResolver
	onChanged func()
	portCheck PortCheckFunc
}

// NewService creates a new proxy pool service with the default OS TCP port availability checker.
func NewService(st *store.Store, groups GroupResolver, onChanged func()) *Service {
	return &Service{
		store:     st,
		groups:    groups,
		onChanged: onChanged,
		portCheck: defaultPortCheck,
	}
}

// SetPortCheck overrides the OS port availability check function (primarily for unit tests).
// Passing nil restores the default TCP bind check.
func (s *Service) SetPortCheck(fn PortCheckFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		s.portCheck = defaultPortCheck
		return
	}
	s.portCheck = fn
}

// SetOnChanged updates the callback invoked whenever pools or bindings mutate.
func (s *Service) SetOnChanged(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChanged = fn
}

func defaultPortCheck(listen string, port int) bool {
	if port < minPort || port > maxPort {
		return false
	}
	host := strings.TrimSpace(listen)
	if host == "" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func (s *Service) checkPort(listen string, port int) bool {
	if port < minPort || port > maxPort {
		return false
	}
	if s.portCheck == nil {
		return defaultPortCheck(listen, port)
	}
	return s.portCheck(listen, port)
}

func (s *Service) notifyChanged() {
	s.mu.Lock()
	cb := s.onChanged
	s.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// ListPools returns all persisted proxy pools.
func (s *Service) ListPools() ([]model.ProxyPool, error) {
	return s.store.ListProxyPools()
}

// GetPool returns a single proxy pool by ID.
func (s *Service) GetPool(id int64) (*model.ProxyPool, error) {
	return s.store.GetProxyPool(id)
}

// ListBindings returns port bindings for poolID, or all bindings when poolID <= 0.
func (s *Service) ListBindings(poolID int64) ([]model.PortBinding, error) {
	return s.store.ListPortBindings(poolID)
}

// PreviewPool computes the planned port bindings and warnings without mutating the database.
func (s *Service) PreviewPool(req model.ProxyPoolRequest) (*model.PoolPreviewResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	settings, err := s.store.GetSettings()
	if err != nil {
		return nil, fmt.Errorf("pool: load settings: %w", err)
	}
	normalized, err := s.normalizeAndValidateRequest(req, nil, settings)
	if err != nil {
		return nil, err
	}

	tempPool := requestToPool(0, normalized)
	return s.planBindingsLocked(context.Background(), tempPool, nil, settings)
}

// CreatePool validates req, persists the pool, and builds its initial port bindings.
// If binding planning fails or yields 0 bindings, the pool record is rolled back.
func (s *Service) CreatePool(req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	return s.CreatePoolContext(context.Background(), req)
}

func (s *Service) CreatePoolContext(ctx context.Context, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	settings, err := s.store.GetSettings()
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: load settings: %w", err)
	}
	normalized, err := s.normalizeAndValidateRequest(req, nil, settings)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	// Pre-plan before inserting to catch fatal conflicts or zero candidates early.
	tempPool := requestToPool(0, normalized)
	preview, err := s.planBindingsLocked(ctx, tempPool, nil, settings)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if len(preview.Bindings) == 0 {
		s.mu.Unlock()
		return nil, errors.New("pool: no eligible nodes or ports to bind")
	}

	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	created, err := s.store.CreateProxyPool(normalized)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	// Assign the newly created pool ID to the planned bindings and persist atomically.
	bindings := make([]model.PortBinding, len(preview.Bindings))
	for i, b := range preview.Bindings {
		b.PoolID = created.ID
		b.PoolName = created.Name
		b.PoolKind = created.Kind
		b.Enabled = created.Enabled
		bindings[i] = b
	}

	if err := s.store.ReplacePoolBindings(created.ID, bindings); err != nil {
		_ = s.store.DeleteProxyPool(created.ID)
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: save initial bindings: %w", err)
	}

	result, err := s.store.GetProxyPool(created.ID)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}

	s.notifyChanged()
	return result, nil
}

// UpdatePool updates a proxy pool definition and rebuilds its bindings if enabled
// (or disables existing bindings while preserving sticky ports if disabled).
func (s *Service) UpdatePool(id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	return s.UpdatePoolContext(context.Background(), id, req)
}

func (s *Service) UpdatePoolContext(ctx context.Context, id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	existing, err := s.store.GetProxyPool(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if req.RegionalManaged && !existing.RegionalManaged {
		s.mu.Unlock()
		return nil, errors.New("pool: cannot replace a manually managed pool during regional launch")
	}

	settings, err := s.store.GetSettings()
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: load settings: %w", err)
	}
	normalized, err := s.normalizeAndValidateRequest(req, existing, settings)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	existingBindings, err := s.store.ListPortBindings(id)
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: list existing bindings: %w", err)
	}

	candidatePool := requestToPool(id, normalized)
	var nextBindings []model.PortBinding
	if candidatePool.Enabled {
		if candidatePool.AuthMode == "random" && existing.AuthMode != "random" {
			for i := range existingBindings {
				existingBindings[i].Username, existingBindings[i].Password = "", ""
				existingBindings[i].VerifyStatus = "unknown"
				existingBindings[i].VerifyLatencyMS, existingBindings[i].LastVerifiedAt = 0, 0
			}
		}
		preview, err := s.planBindingsLocked(ctx, candidatePool, existingBindings, settings)
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		nextBindings = preview.Bindings
		if req.RegionalManaged {
			hasEnabledBinding := false
			for _, b := range nextBindings {
				if !b.Enabled {
					continue
				}
				hasEnabledBinding = true
				if !matchesRegionalOptions(b, candidatePool) {
					s.mu.Unlock()
					return nil, fmt.Errorf("pool: binding %d overrides the requested regional protocol, listen address, or authentication", b.ID)
				}
			}
			if !hasEnabledBinding {
				s.mu.Unlock()
				return nil, errors.New("pool: update would leave no enabled regional bindings")
			}
		}
	} else {
		// Keep existing bindings disabled so sticky ports & random credentials survive disable/re-enable.
		nextBindings = make([]model.PortBinding, len(existingBindings))
		for i, b := range existingBindings {
			b.Enabled = false
			nextBindings[i] = b
		}
	}

	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	updated, err := s.store.UpdateProxyPool(id, normalized)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	for i := range nextBindings {
		nextBindings[i].PoolID = updated.ID
	}
	if err := s.store.ReplacePoolBindings(updated.ID, nextBindings); err != nil {
		// Best-effort restore of previous pool definition on failure.
		prevEnabled := existing.Enabled
		_, _ = s.store.UpdateProxyPool(id, model.ProxyPoolRequest{
			Name:         existing.Name,
			Kind:         existing.Kind,
			SourceType:   existing.SourceType,
			SourceID:     existing.SourceID,
			NodeUID:      existing.NodeUID,
			ManualUIDs:   existing.ManualUIDs,
			Protocol:     existing.Protocol,
			Listen:       existing.Listen,
			StartPort:    existing.StartPort,
			FixedPort:    existing.FixedPort,
			MaxCount:     existing.MaxCount,
			AliveOnly:    existing.AliveOnly,
			MaxLatencyMS: existing.MaxLatencyMS,
			DedupExitIP:  existing.DedupExitIP,
			AuthMode:     existing.AuthMode,
			AuthUsername: existing.AuthUsername,
			AuthPassword: existing.AuthPassword,
			SyncMode:     existing.SyncMode,
			Enabled:      &prevEnabled,
		})
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: replace updated bindings: %w", err)
	}

	result, err := s.store.GetProxyPool(updated.ID)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}

	s.notifyChanged()
	return result, nil
}

func matchesRegionalOptions(b model.PortBinding, p model.ProxyPool) bool {
	if b.Listen != p.Listen || b.Protocol != b.Slot().Protocol {
		return false
	}
	switch p.AuthMode {
	case "shared":
		return b.Username == p.AuthUsername && b.Password == p.AuthPassword
	case "random":
		return b.Username != "" && b.Password != ""
	default:
		return b.Username == "" && b.Password == ""
	}
}

// DeletePool deletes a proxy pool and all of its port bindings.
func (s *Service) DeletePool(id int64) error {
	s.mu.Lock()
	err := s.store.DeleteProxyPool(id)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.notifyChanged()
	return nil
}

// RebuildPool re-runs sticky port allocation for pool id and persists the resulting bindings.
func (s *Service) RebuildPool(id int64) (*model.ProxyPool, error) {
	s.mu.Lock()
	p, err := s.store.GetProxyPool(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if !p.Enabled {
		s.mu.Unlock()
		return p, nil
	}

	settings, err := s.store.GetSettings()
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: load settings: %w", err)
	}
	existingBindings, err := s.store.ListPortBindings(id)
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: list existing bindings: %w", err)
	}

	preview, err := s.planBindingsLocked(context.Background(), *p, existingBindings, settings)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	if err := s.store.ReplacePoolBindings(id, preview.Bindings); err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: save rebuilt bindings: %w", err)
	}

	result, err := s.store.GetProxyPool(id)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}

	s.notifyChanged()
	return result, nil
}

// ReconcileDynamicPools rebuilds all enabled pools whose sync_mode is "dynamic".
func (s *Service) ReconcileDynamicPools() error {
	return s.ReconcileDynamicPoolsContext(context.Background())
}

func (s *Service) ReconcileDynamicPoolsContext(ctx context.Context) error {
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return err
	}
	pools, err := s.store.ListProxyPools()
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("pool: list pools for reconcile: %w", err)
	}
	settings, err := s.store.GetSettings()
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("pool: load settings for reconcile: %w", err)
	}

	var (
		changed bool
		errs    []error
	)

	for _, p := range pools {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if !p.Enabled || !strings.EqualFold(strings.TrimSpace(p.SyncMode), "dynamic") {
			continue
		}
		existingBindings, err := s.store.ListPortBindings(p.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("pool %q (id=%d): %w", p.Name, p.ID, err))
			continue
		}
		preview, err := s.planBindingsLocked(ctx, p, existingBindings, settings)
		if err != nil {
			errs = append(errs, fmt.Errorf("pool %q (id=%d): %w", p.Name, p.ID, err))
			continue
		}
		if bindingsEqual(existingBindings, preview.Bindings) {
			continue
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if err := s.store.ReplacePoolBindings(p.ID, preview.Bindings); err != nil {
			errs = append(errs, fmt.Errorf("pool %q (id=%d): %w", p.Name, p.ID, err))
			continue
		}
		changed = true
	}
	s.mu.Unlock()

	if changed {
		s.notifyChanged()
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// UpdateBinding validates port conflicts and updates a single port binding.
func (s *Service) UpdateBinding(id int64, req model.PortBindingUpdateRequest) (*model.PortBinding, error) {
	s.mu.Lock()
	existing, err := s.store.GetPortBinding(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	targetPort := existing.Port
	if req.Port != nil {
		targetPort = *req.Port
	}
	if targetPort < minPort || targetPort > maxPort {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: invalid port %d (must be between %d and %d)", targetPort, minPort, maxPort)
	}

	targetProto := existing.Protocol
	if req.Protocol != nil && strings.TrimSpace(*req.Protocol) != "" {
		targetProto = strings.ToLower(strings.TrimSpace(*req.Protocol))
		if targetProto != "mixed" && targetProto != "socks" && targetProto != "http" {
			s.mu.Unlock()
			return nil, fmt.Errorf("pool: unsupported binding protocol %q", targetProto)
		}
		req.Protocol = &targetProto
	}

	targetListen := existing.Listen
	if req.Listen != nil && strings.TrimSpace(*req.Listen) != "" {
		targetListen = strings.TrimSpace(*req.Listen)
		req.Listen = &targetListen
	}
	targetUsername := existing.Username
	if req.Username != nil {
		targetUsername = strings.TrimSpace(*req.Username)
	}
	targetPassword := existing.Password
	if req.Password != nil {
		targetPassword = strings.TrimSpace(*req.Password)
	}
	if !isLoopbackListen(targetListen) && (targetUsername == "" || targetPassword == "") {
		s.mu.Unlock()
		return nil, errors.New("pool: non-loopback listen address requires both username and password")
	}

	targetEnabled := existing.Enabled
	if req.Enabled != nil {
		targetEnabled = *req.Enabled
	}
	if targetEnabled && !existing.Enabled {
		p, err := s.store.GetProxyPool(existing.PoolID)
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		if !p.Enabled {
			s.mu.Unlock()
			return nil, errors.New("pool: enable the pool before enabling its binding")
		}
	}

	// Check conflicts against all other persisted bindings.
	allBindings, err := s.store.ListPortBindings(0)
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("pool: check port conflicts: %w", err)
	}
	for _, b := range allBindings {
		if b.ID == id {
			continue
		}
		if b.Port == targetPort {
			s.mu.Unlock()
			return nil, fmt.Errorf("pool: port %d conflicts with existing binding #%d (%s:%d)", targetPort, b.ID, b.Listen, b.Port)
		}
	}
	if targetPort != existing.Port {
		reserved, err := s.store.HasOtherPortOverride(*existing, targetPort)
		if err != nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("pool: check reserved ports: %w", err)
		}
		if reserved {
			s.mu.Unlock()
			return nil, fmt.Errorf("pool: port %d is reserved by another binding", targetPort)
		}
	}

	// Verify OS availability if listener address/port changed (or binding is being newly enabled on a changed port).
	if targetEnabled && (targetPort != existing.Port || targetListen != existing.Listen) {
		if !s.checkPort(targetListen, targetPort) {
			s.mu.Unlock()
			return nil, fmt.Errorf("pool: port %d is already occupied on %s", targetPort, targetListen)
		}
	}

	updated, err := s.store.UpdatePortBinding(id, req)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}

	s.notifyChanged()
	return updated, nil
}

// DeleteBinding removes a single port binding by ID.
func (s *Service) DeleteBinding(id int64) error {
	s.mu.Lock()
	err := s.store.DeletePortBinding(id)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.notifyChanged()
	return nil
}

func (s *Service) normalizeAndValidateRequest(
	req model.ProxyPoolRequest,
	existing *model.ProxyPool,
	settings model.Settings,
) (model.ProxyPoolRequest, error) {
	out := req
	if existing != nil {
		out.RegionalManaged = existing.RegionalManaged
	}
	out.Name = strings.TrimSpace(out.Name)
	if out.Name == "" && existing != nil {
		out.Name = existing.Name
	}
	if out.Name == "" {
		return out, errors.New("pool: name is required")
	}

	out.Kind = strings.ToLower(strings.TrimSpace(out.Kind))
	if out.Kind == "" {
		if existing != nil {
			out.Kind = existing.Kind
		} else {
			out.Kind = "batch"
		}
	}
	switch out.Kind {
	case "batch", "group_gateway", "pinned":
	default:
		return out, fmt.Errorf("pool: unsupported kind %q", out.Kind)
	}

	out.Protocol = strings.ToLower(strings.TrimSpace(out.Protocol))
	if out.Protocol == "" {
		if existing != nil {
			out.Protocol = existing.Protocol
		} else if strings.TrimSpace(settings.DefaultProtocol) != "" {
			out.Protocol = strings.ToLower(strings.TrimSpace(settings.DefaultProtocol))
		} else {
			out.Protocol = "mixed"
		}
	}
	switch out.Protocol {
	case "mixed", "socks", "http", "dual":
	default:
		return out, fmt.Errorf("pool: unsupported protocol %q", out.Protocol)
	}

	out.Listen = strings.TrimSpace(out.Listen)
	if out.Listen == "" {
		if existing != nil {
			out.Listen = existing.Listen
		} else if strings.TrimSpace(settings.DefaultListen) != "" {
			out.Listen = strings.TrimSpace(settings.DefaultListen)
		} else {
			out.Listen = "127.0.0.1"
		}
	}

	out.AuthMode = strings.ToLower(strings.TrimSpace(out.AuthMode))
	if out.AuthMode == "" {
		if existing != nil {
			out.AuthMode = existing.AuthMode
		} else if strings.TrimSpace(settings.DefaultAuthMode) != "" {
			out.AuthMode = strings.ToLower(strings.TrimSpace(settings.DefaultAuthMode))
		} else {
			out.AuthMode = "none"
		}
	}
	switch out.AuthMode {
	case "none", "shared", "random":
	default:
		return out, fmt.Errorf("pool: unsupported auth_mode %q", out.AuthMode)
	}
	if out.AuthMode == "shared" {
		if out.AuthUsername == "" && out.AuthPassword == "" {
			if existing != nil && existing.AuthMode == "shared" {
				out.AuthUsername = existing.AuthUsername
				out.AuthPassword = existing.AuthPassword
			} else {
				out.AuthUsername = settings.DefaultAuthUsername
				out.AuthPassword = settings.DefaultAuthPassword
			}
		}
		if out.AuthUsername == "" && out.AuthPassword == "" {
			return out, errors.New("pool: auth_mode=shared requires auth_username or auth_password")
		}
	}
	if !isLoopbackListen(out.Listen) {
		if out.AuthMode == "none" {
			return out, errors.New("pool: non-loopback listen address requires authentication (auth_mode=random or shared)")
		}
		if out.AuthMode == "shared" && (strings.TrimSpace(out.AuthUsername) == "" || strings.TrimSpace(out.AuthPassword) == "") {
			return out, errors.New("pool: non-loopback listen address with shared auth requires both auth_username and auth_password")
		}
	}

	out.SyncMode = strings.ToLower(strings.TrimSpace(out.SyncMode))
	if out.SyncMode == "" {
		if existing != nil {
			out.SyncMode = existing.SyncMode
		} else {
			out.SyncMode = "dynamic"
		}
	}
	switch out.SyncMode {
	case "dynamic", "snapshot":
	default:
		return out, fmt.Errorf("pool: unsupported sync_mode %q", out.SyncMode)
	}

	if out.Enabled == nil {
		en := true
		if existing != nil {
			en = existing.Enabled
		}
		out.Enabled = &en
	}

	if out.MaxCount < 0 {
		return out, errors.New("pool: max_count must be >= 0")
	}
	if out.MaxLatencyMS < 0 {
		return out, errors.New("pool: max_latency_ms must be >= 0")
	}
	if out.StartPort < 0 || out.StartPort > maxPort {
		return out, fmt.Errorf("pool: invalid start_port %d", out.StartPort)
	}
	if out.FixedPort < 0 || out.FixedPort > maxPort {
		return out, fmt.Errorf("pool: invalid fixed_port %d", out.FixedPort)
	}

	switch out.Kind {
	case "batch":
		out.SourceType = strings.ToLower(strings.TrimSpace(out.SourceType))
		if out.SourceType == "" {
			if existing != nil {
				out.SourceType = existing.SourceType
			} else {
				out.SourceType = "all"
			}
		}
		switch out.SourceType {
		case "group":
			if out.SourceID <= 0 && existing != nil && existing.SourceType == "group" {
				out.SourceID = existing.SourceID
			}
			if out.SourceID <= 0 {
				return out, errors.New("pool: source_id is required when source_type=group")
			}
			if s.groups == nil {
				return out, errors.New("pool: group resolver is not configured")
			}
			if _, err := s.groups.Get(out.SourceID); err != nil {
				return out, fmt.Errorf("pool: group %d not found: %w", out.SourceID, err)
			}
		case "subscription":
			if out.SourceID <= 0 && existing != nil && existing.SourceType == "subscription" {
				out.SourceID = existing.SourceID
			}
			if out.SourceID <= 0 {
				return out, errors.New("pool: source_id is required when source_type=subscription")
			}
		case "all":
			// valid
		case "manual":
			cleaned := dedupeTrimStrings(out.ManualUIDs)
			if len(cleaned) == 0 && existing != nil && existing.SourceType == "manual" {
				cleaned = dedupeTrimStrings(existing.ManualUIDs)
			}
			if len(cleaned) == 0 {
				return out, errors.New("pool: manual_uids must not be empty when source_type=manual")
			}
			out.ManualUIDs = cleaned
		default:
			return out, fmt.Errorf("pool: unsupported source_type %q", out.SourceType)
		}
		if out.StartPort <= 0 {
			if existing != nil && existing.StartPort > 0 {
				out.StartPort = existing.StartPort
			} else {
				out.StartPort = defaultStartPort
			}
		}

	case "group_gateway":
		out.SourceType = "group"
		if out.SourceID <= 0 && existing != nil && existing.Kind == "group_gateway" {
			out.SourceID = existing.SourceID
		}
		if out.SourceID <= 0 {
			return out, errors.New("pool: source_id (group ID) is required for group_gateway pool")
		}
		if s.groups == nil {
			return out, errors.New("pool: group resolver is not configured")
		}
		if _, err := s.groups.Get(out.SourceID); err != nil {
			return out, fmt.Errorf("pool: group %d not found: %w", out.SourceID, err)
		}
		if out.FixedPort <= 0 && out.StartPort <= 0 {
			if existing != nil && existing.FixedPort > 0 {
				out.FixedPort = existing.FixedPort
			} else if existing != nil && existing.StartPort > 0 {
				out.StartPort = existing.StartPort
			} else {
				out.StartPort = defaultStartPort
			}
		}

	case "pinned":
		out.NodeUID = strings.TrimSpace(out.NodeUID)
		if out.NodeUID == "" && existing != nil && existing.Kind == "pinned" {
			out.NodeUID = existing.NodeUID
		}
		if out.NodeUID == "" {
			return out, errors.New("pool: node_uid is required for pinned pool")
		}
		if _, err := s.store.GetNode(out.NodeUID); err != nil {
			return out, fmt.Errorf("pool: node %q not found: %w", out.NodeUID, err)
		}
		if out.FixedPort <= 0 && out.StartPort <= 0 {
			if existing != nil && existing.FixedPort > 0 {
				out.FixedPort = existing.FixedPort
			} else if existing != nil && existing.StartPort > 0 {
				out.StartPort = existing.StartPort
			} else {
				out.StartPort = defaultStartPort
			}
		}
	}

	return out, nil
}

func requestToPool(id int64, req model.ProxyPoolRequest) model.ProxyPool {
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	return model.ProxyPool{
		RegionalManaged: req.RegionalManaged,
		ID:              id,
		Name:            req.Name,
		Kind:            req.Kind,
		SourceType:      req.SourceType,
		SourceID:        req.SourceID,
		NodeUID:         req.NodeUID,
		ManualUIDs:      req.ManualUIDs,
		Protocol:        req.Protocol,
		Listen:          req.Listen,
		StartPort:       req.StartPort,
		FixedPort:       req.FixedPort,
		MaxCount:        req.MaxCount,
		AliveOnly:       req.AliveOnly,
		MaxLatencyMS:    req.MaxLatencyMS,
		DedupExitIP:     req.DedupExitIP,
		AuthMode:        req.AuthMode,
		AuthUsername:    req.AuthUsername,
		AuthPassword:    req.AuthPassword,
		SyncMode:        req.SyncMode,
		Enabled:         enabled,
	}
}

func (s *Service) planBindingsLocked(
	ctx context.Context,
	pool model.ProxyPool,
	existingBindings []model.PortBinding,
	settings model.Settings,
) (*model.PoolPreviewResult, error) {
	usedPorts, err := s.store.ListUsedPorts(pool.ID)
	if err != nil {
		return nil, fmt.Errorf("pool: list used ports: %w", err)
	}
	overrides, err := s.store.ListPortBindingOverrides(pool.ID)
	if err != nil {
		return nil, err
	}

	var targets []model.PortBinding
	var warnings []string
	switch pool.Kind {
	case "batch":
		targets, warnings, err = s.batchTargetsLocked(pool, settings)
	case "group_gateway":
		if s.groups == nil {
			return nil, errors.New("pool: group resolver is not configured")
		}
		g, getErr := s.groups.Get(pool.SourceID)
		if getErr != nil {
			return nil, fmt.Errorf("pool: get group %d: %w", pool.SourceID, getErr)
		}
		targets = []model.PortBinding{{
			TargetType: "group",
			TargetRef:  strconv.FormatInt(g.ID, 10),
			TargetName: g.Name,
			GroupName:  g.Name,
		}}
	case "pinned":
		node, getErr := s.store.GetNode(pool.NodeUID)
		if getErr != nil {
			return nil, fmt.Errorf("pool: get pinned node %q: %w", pool.NodeUID, getErr)
		}
		targets = []model.PortBinding{bindingTargetForNode(*node, "")}
		if !node.Enabled {
			warnings = append(warnings, fmt.Sprintf("pinned node %q is currently disabled", node.DisplayName()))
		}
		if node.UnsupportedReason != "" {
			warnings = append(warnings, fmt.Sprintf("pinned node %q has unsupported protocol warning: %s", node.DisplayName(), node.UnsupportedReason))
		}
	default:
		return nil, fmt.Errorf("pool: unsupported kind %q", pool.Kind)
	}
	if err != nil {
		return nil, err
	}
	return s.planBindingSlotsLocked(ctx, pool, targets, existingBindings, usedPorts, overrides, warnings)
}

func (s *Service) batchTargetsLocked(pool model.ProxyPool, settings model.Settings) ([]model.PortBinding, []string, error) {
	rawCandidates, groupName, warnings, err := s.resolveBatchCandidatesLocked(pool)
	if err != nil {
		return nil, nil, err
	}

	embeddedMode := !strings.EqualFold(strings.TrimSpace(settings.EngineMode), "external")
	filtered := filterBatchCandidates(rawCandidates, pool, embeddedMode)
	sortBatchCandidates(filtered)

	if pool.DedupExitIP {
		filtered = dedupByExitIP(filtered)
	}
	if pool.MaxCount > 0 && len(filtered) > pool.MaxCount {
		filtered = filtered[:pool.MaxCount]
	}
	targets := make([]model.PortBinding, 0, len(filtered))
	for _, node := range filtered {
		targets = append(targets, bindingTargetForNode(node, groupName))
	}
	return targets, warnings, nil
}

func bindingTargetForNode(node model.Node, groupName string) model.PortBinding {
	return model.PortBinding{
		TargetType:       "node",
		TargetRef:        node.UID,
		TargetName:       node.DisplayName(),
		GroupName:        groupName,
		SubscriptionName: node.SubscriptionName,
		NodeType:         node.Type,
		NodeLatencyMS:    node.LatencyMS,
		NodeStatus:       node.Status,
		ExitIP:           node.ExitIP,
		ExitCountry:      node.ExitCountry,
		ExitASN:          node.ExitASN,
	}
}

func (s *Service) planBindingSlotsLocked(
	ctx context.Context,
	pool model.ProxyPool,
	targets, existingBindings []model.PortBinding,
	usedPorts map[int]bool,
	overrides map[model.PortBindingSlot]model.PortBindingOverride,
	warnings []string,
) (*model.PoolPreviewResult, error) {
	protocols := poolProtocols(pool.Protocol)
	result := &model.PoolPreviewResult{
		Warnings: warnings,
		Bindings: make([]model.PortBinding, 0, len(targets)*len(protocols)),
	}

	existing := make(map[model.PortBindingSlot]model.PortBinding, len(existingBindings))
	ownedPorts := make(map[int]bool, len(existingBindings))
	for _, b := range existingBindings {
		ownedPorts[b.Port] = true
		if _, duplicate := existing[b.Slot()]; !duplicate {
			existing[b.Slot()] = b
		}
	}

	reserved := make(map[int]bool, len(usedPorts)+len(overrides)+len(targets)*len(protocols))
	for port := range usedPorts {
		reserved[port] = true
	}
	for _, override := range overrides {
		if !override.Excluded && override.Port != nil {
			reserved[*override.Port] = true
		}
	}
	explicit := make(map[int]bool)
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var oldCredentials [2]string
		for _, protocol := range protocols {
			slot := model.PortBindingSlot{TargetType: target.TargetType, TargetRef: target.TargetRef, Protocol: protocol}
			prev, override := existing[slot], overrides[slot]
			if override.Username == nil && override.Password == nil && (prev.Username != "" || prev.Password != "") {
				oldCredentials = [2]string{prev.Username, prev.Password}
				break
			}
		}
		username, password, err := resolveCredentials(pool, oldCredentials)
		if err != nil {
			return nil, err
		}
		for i, protocol := range protocols {
			b := target
			b.Protocol, b.SlotProtocol = protocol, protocol
			prev, override := existing[b.Slot()], overrides[b.Slot()]
			if override.Excluded {
				continue
			}

			b.ID, b.CreatedAt = prev.ID, prev.CreatedAt
			b.PoolID, b.PoolName, b.PoolKind = pool.ID, pool.Name, pool.Kind
			b.Enabled, b.Listen = pool.Enabled, pool.Listen
			b.Username, b.Password = username, password
			b.VerifyStatus = "unknown"
			if pool.AuthMode == "random" && (prev.Username != "" || prev.Password != "") {
				b.Username, b.Password = prev.Username, prev.Password
			}
			applyBindingOverride(&b, override)

			if override.Port != nil {
				b.Port = *override.Port
				if usedPorts[b.Port] || explicit[b.Port] {
					return nil, fmt.Errorf("pool: binding override port %d conflicts with an existing binding", b.Port)
				}
			} else if pool.FixedPort > 0 {
				b.Port = pool.FixedPort + i
				if reserved[b.Port] {
					return nil, fmt.Errorf("pool: fixed port %d conflicts with an existing binding", b.Port)
				}
			}
			if b.Port != 0 {
				if b.Port < minPort || b.Port > maxPort {
					return nil, fmt.Errorf("pool: fixed port %d out of valid range", b.Port)
				}
				if !ownedPorts[b.Port] && !s.checkPort(b.Listen, b.Port) {
					return nil, fmt.Errorf("pool: fixed port %d is already occupied on %s", b.Port, b.Listen)
				}
				reserved[b.Port], explicit[b.Port] = true, true
			}
			result.Bindings = append(result.Bindings, b)
		}
	}

	// Retain all remaining sticky ports before allocating space for new slots.
	for i := range result.Bindings {
		b := &result.Bindings[i]
		prev := existing[b.Slot()]
		if b.Port == 0 && prev.Port >= minPort && prev.Port <= maxPort && !reserved[prev.Port] {
			b.Port = prev.Port
			reserved[b.Port] = true
		}
	}
	nextPort := pool.StartPort
	if nextPort <= 0 {
		nextPort = defaultStartPort
	}
	for i := range result.Bindings {
		b := &result.Bindings[i]
		for b.Port == 0 && nextPort <= maxPort {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			port := nextPort
			nextPort++
			if reserved[port] {
				if usedPorts[port] {
					result.SkippedPorts = append(result.SkippedPorts, port)
				}
				continue
			}
			if !s.checkPort(b.Listen, port) {
				result.SkippedPorts = append(result.SkippedPorts, port)
				result.Warnings = append(result.Warnings, fmt.Sprintf("port %d skipped (already occupied on %s)", port, b.Listen))
				continue
			}
			b.Port, reserved[port] = port, true
		}
		if b.Port == 0 {
			return nil, fmt.Errorf("pool: exhausted available ports starting from %d", pool.StartPort)
		}
		prev := existing[b.Slot()]
		if prev.AutoDisabled && overrides[b.Slot()].Enabled == nil && pool.Enabled {
			b.Enabled = false
			b.AutoDisabled = true
			b.ConsecutiveFailures = prev.ConsecutiveFailures
		}
		if b.SameListener(prev) {
			b.VerifyStatus, b.VerifyLatencyMS, b.LastVerifiedAt = prev.VerifyStatus, prev.VerifyLatencyMS, prev.LastVerifiedAt
			b.ConsecutiveFailures, b.AutoDisabled = prev.ConsecutiveFailures, prev.AutoDisabled
		}
	}
	result.PlannedCount = len(result.Bindings)
	return result, nil
}

func applyBindingOverride(b *model.PortBinding, override model.PortBindingOverride) {
	if override.Protocol != nil {
		b.Protocol = *override.Protocol
	}
	if override.Listen != nil {
		b.Listen = *override.Listen
	}
	if override.Username != nil {
		b.Username = *override.Username
	}
	if override.Password != nil {
		b.Password = *override.Password
	}
	if override.Enabled != nil {
		b.Enabled = b.Enabled && *override.Enabled
	}
}

func (s *Service) resolveBatchCandidatesLocked(pool model.ProxyPool) (nodes []model.Node, groupName string, warnings []string, err error) {
	switch pool.SourceType {
	case "group":
		if s.groups == nil {
			return nil, "", nil, errors.New("pool: group resolver is not configured")
		}
		if g, gErr := s.groups.Get(pool.SourceID); gErr == nil && g != nil {
			groupName = g.Name
		}
		list, err := s.groups.ResolveGroupNodes(pool.SourceID)
		if err != nil {
			return nil, "", nil, fmt.Errorf("pool: resolve group %d nodes: %w", pool.SourceID, err)
		}
		return list, groupName, nil, nil

	case "subscription":
		list, err := s.store.ListNodesBySubscription(pool.SourceID)
		if err != nil {
			return nil, "", nil, fmt.Errorf("pool: list subscription %d nodes: %w", pool.SourceID, err)
		}
		return list, "", nil, nil

	case "all":
		list, err := s.store.ListNodes(model.NodeFilter{})
		if err != nil {
			return nil, "", nil, fmt.Errorf("pool: list all nodes: %w", err)
		}
		return list, "", nil, nil

	case "manual":
		uids := dedupeTrimStrings(pool.ManualUIDs)
		out := make([]model.Node, 0, len(uids))
		for _, uid := range uids {
			n, err := s.store.GetNode(uid)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					warnings = append(warnings, fmt.Sprintf("manual node %q not found; skipped", uid))
					continue
				}
				return nil, "", nil, fmt.Errorf("pool: get manual node %q: %w", uid, err)
			}
			out = append(out, *n)
		}
		return out, "", warnings, nil

	default:
		return nil, "", nil, fmt.Errorf("pool: unsupported source_type %q", pool.SourceType)
	}
}

func filterBatchCandidates(nodes []model.Node, pool model.ProxyPool, embeddedMode bool) []model.Node {
	seen := make(map[string]struct{}, len(nodes))
	out := make([]model.Node, 0, len(nodes))

	for _, n := range nodes {
		if n.UID == "" || !n.Enabled {
			continue
		}
		if _, dup := seen[n.UID]; dup {
			continue
		}
		seen[n.UID] = struct{}{}

		if strings.TrimSpace(n.UnsupportedReason) != "" {
			continue
		}
		if !parser.IsSupportedNodeProtocol(n.Type) {
			continue
		}
		if embeddedMode && !core.IsEmbeddedProtocolSupported(n.Type) {
			continue
		}
		if pool.AliveOnly && n.Status != "alive" {
			continue
		}
		if pool.MaxLatencyMS > 0 && (n.LatencyMS <= 0 || n.LatencyMS > pool.MaxLatencyMS) {
			continue
		}
		out = append(out, n)
	}
	return out
}

func sortBatchCandidates(nodes []model.Node) {
	sort.SliceStable(nodes, func(i, j int) bool {
		a, b := nodes[i], nodes[j]

		aAlive := a.Status == "alive"
		bAlive := b.Status == "alive"
		if aAlive != bAlive {
			return aAlive
		}

		aLat := a.LatencyMS > 0
		bLat := b.LatencyMS > 0
		if aLat != bLat {
			return aLat
		}
		if aLat && a.LatencyMS != b.LatencyMS {
			return a.LatencyMS < b.LatencyMS
		}

		if a.Favorite != b.Favorite {
			return a.Favorite
		}

		return a.UID < b.UID
	})
}

func dedupByExitIP(sortedNodes []model.Node) []model.Node {
	seenIP := make(map[string]struct{}, len(sortedNodes))
	out := make([]model.Node, 0, len(sortedNodes))
	for _, n := range sortedNodes {
		ip := strings.TrimSpace(n.ExitIP)
		if ip != "" {
			if _, dup := seenIP[ip]; dup {
				continue
			}
			seenIP[ip] = struct{}{}
		}
		out = append(out, n)
	}
	return out
}

func poolProtocols(protocol string) []string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "dual":
		return []string{"socks", "http"}
	case "socks":
		return []string{"socks"}
	case "http":
		return []string{"http"}
	default:
		return []string{"mixed"}
	}
}

func resolveCredentials(pool model.ProxyPool, existing [2]string) (string, string, error) {
	switch strings.ToLower(strings.TrimSpace(pool.AuthMode)) {
	case "none", "":
		return "", "", nil
	case "shared":
		return pool.AuthUsername, pool.AuthPassword, nil
	case "random":
		if existing[0] != "" || existing[1] != "" {
			return existing[0], existing[1], nil
		}
		return generateRandomCredentials()
	default:
		return "", "", fmt.Errorf("pool: unsupported auth_mode %q", pool.AuthMode)
	}
}

func generateRandomCredentials() (string, string, error) {
	var buf [9]byte // 3 bytes (6 hex) for username + 6 bytes (12 hex) for password
	if _, err := rand.Read(buf[:]); err != nil {
		return "", "", fmt.Errorf("pool: generate random credentials: %w", err)
	}
	username := "u" + hex.EncodeToString(buf[:3])
	password := hex.EncodeToString(buf[3:])
	return username, password, nil
}

func dedupeTrimStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func bindingsEqual(a, b []model.PortBinding) bool {
	if len(a) != len(b) {
		return false
	}
	type key struct {
		port       int
		protocol   string
		slot       string
		listen     string
		targetType string
		targetRef  string
		username   string
		password   string
		enabled    bool
	}
	counts := make(map[key]int, len(a))
	for _, x := range a {
		k := key{
			port:       x.Port,
			protocol:   x.Protocol,
			slot:       x.SlotProtocol,
			listen:     x.Listen,
			targetType: x.TargetType,
			targetRef:  x.TargetRef,
			username:   x.Username,
			password:   x.Password,
			enabled:    x.Enabled,
		}
		counts[k]++
	}
	for _, y := range b {
		k := key{
			port:       y.Port,
			protocol:   y.Protocol,
			slot:       y.SlotProtocol,
			listen:     y.Listen,
			targetType: y.TargetType,
			targetRef:  y.TargetRef,
			username:   y.Username,
			password:   y.Password,
			enabled:    y.Enabled,
		}
		if counts[k] == 0 {
			return false
		}
		counts[k]--
	}
	return true
}

func isLoopbackListen(listen string) bool {
	host := strings.Trim(strings.TrimSpace(listen), "[]")
	if host == "" || strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
