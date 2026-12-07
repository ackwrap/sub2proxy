package group

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"sub2proxy/internal/model"
	"sub2proxy/internal/store"
)

// Option configures optional dependencies on Service.
type Option func(*Service)

// WithOnChanged sets a callback invoked whenever persisted node groups change.
func WithOnChanged(fn func()) Option {
	return func(s *Service) {
		s.onChanged = fn
	}
}

// Service manages node group definitions, 4D node matching, live statistics, and regional AutoGroup.
type Service struct {
	store     *store.Store
	onChanged func()
}

// New creates a new node group Service backed by st.
func New(st *store.Store, opts ...Option) *Service {
	svc := &Service{store: st}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

// SetOnChanged sets or replaces the callback invoked when groups change.
func (s *Service) SetOnChanged(fn func()) {
	s.onChanged = fn
}

// MatchNodes evaluates a NodeGroup's 4D filter rules (subscriptions, protocols, include/exclude regex)
// plus manual overrides (PinnedNodeUIDs added if enabled, ExcludedNodeUIDs removed) against allNodes.
// Disabled nodes (n.Enabled == false) are always excluded.
func MatchNodes(g model.NodeGroup, allNodes []model.Node) []model.Node {
	matched, err := matchNodesInternal(g, allNodes)
	if err != nil {
		return []model.Node{}
	}
	return matched
}

// MatchNodes delegates to package-level MatchNodes for convenience on Service instances.
func (s *Service) MatchNodes(g model.NodeGroup, allNodes []model.Node) []model.Node {
	return MatchNodes(g, allNodes)
}

func matchNodesInternal(g model.NodeGroup, allNodes []model.Node) ([]model.Node, error) {
	var (
		incRe *regexp.Regexp
		excRe *regexp.Regexp
		err   error
	)
	if strings.TrimSpace(g.FilterInclude) != "" {
		incRe, err = regexp.Compile(g.FilterInclude)
		if err != nil {
			return nil, fmt.Errorf("invalid filter_include regex: %w", err)
		}
	}
	if strings.TrimSpace(g.FilterExclude) != "" {
		excRe, err = regexp.Compile(g.FilterExclude)
		if err != nil {
			return nil, fmt.Errorf("invalid filter_exclude regex: %w", err)
		}
	}

	subFilters := parseCSVLowerSet(g.FilterSubscriptions)
	protoFilters := parseCSVLowerSet(g.FilterProtocols)

	excludedSet := make(map[string]struct{}, len(g.ExcludedNodeUIDs))
	for _, uid := range g.ExcludedNodeUIDs {
		if trimmed := strings.TrimSpace(uid); trimmed != "" {
			excludedSet[trimmed] = struct{}{}
		}
	}

	enabledByUID := make(map[string]model.Node, len(allNodes))
	matched := make([]model.Node, 0, len(allNodes))
	seen := make(map[string]struct{}, len(allNodes))
	for _, n := range allNodes {
		if !n.Enabled {
			continue
		}
		if g.RegionalSubscriptionID > 0 {
			scoped, ok := scopeNodeToSubscription(n, g.RegionalSubscriptionID)
			if !ok {
				continue
			}
			n = scoped
		}
		enabledByUID[n.UID] = n

		if _, excluded := excludedSet[n.UID]; excluded {
			continue
		}

		// Protocol filter (case-insensitive).
		if len(protoFilters) > 0 {
			protoKey := strings.ToLower(strings.TrimSpace(n.Type))
			if _, ok := protoFilters[protoKey]; !ok {
				continue
			}
		}

		matchedNode, ok := matchNodeSubscription(n, subFilters, incRe, excRe)
		if !ok {
			continue
		}

		if _, dup := seen[n.UID]; !dup {
			seen[n.UID] = struct{}{}
			matched = append(matched, matchedNode)
		}
	}

	// Manual override: add enabled, non-excluded PinnedNodeUIDs that exist in allNodes.
	for _, rawUID := range g.PinnedNodeUIDs {
		uid := strings.TrimSpace(rawUID)
		if uid == "" {
			continue
		}
		if _, excluded := excludedSet[uid]; excluded {
			continue
		}
		if _, already := seen[uid]; already {
			continue
		}
		if n, ok := enabledByUID[uid]; ok {
			seen[uid] = struct{}{}
			matched = append(matched, n)
		}
	}

	return matched, nil
}

func scopeNodeToSubscription(n model.Node, subID int64) (model.Node, bool) {
	if n.SubscriptionID != subID {
		for _, member := range n.Subscriptions {
			if member.ID == subID {
				n.SubscriptionID, n.SubscriptionName, n.Name = member.ID, member.Name, member.NodeName
				break
			}
		}
	}
	n.Subscriptions = nil
	return n, n.SubscriptionID == subID
}

func matchNodeSubscription(n model.Node, filters map[string]struct{}, include, exclude *regexp.Regexp) (model.Node, bool) {
	matchesName := func(node model.Node) bool {
		return (include == nil || matchesNodeRegex(include, node)) &&
			(exclude == nil || !matchesNodeRegex(exclude, node))
	}
	if len(filters) == 0 {
		return n, matchesName(n)
	}
	members := n.Subscriptions
	if len(members) == 0 {
		members = []model.NodeSubscription{{ID: n.SubscriptionID, Name: n.SubscriptionName, NodeName: n.Name}}
	}
	for _, member := range members {
		_, matchID := filters[strconv.FormatInt(member.ID, 10)]
		_, matchName := filters[strings.ToLower(strings.TrimSpace(member.Name))]
		if matchID || matchName {
			n.SubscriptionID, n.SubscriptionName, n.Name = member.ID, member.Name, member.NodeName
			if matchesName(n) {
				return n, true
			}
		}
	}
	return model.Node{}, false
}

func matchesNodeRegex(re *regexp.Regexp, n model.Node) bool {
	return re.MatchString(n.DisplayName()) || re.MatchString(n.Server) || re.MatchString(n.Type)
}

func parseCSVLowerSet(raw string) map[string]struct{} {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	set := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		trimmed := strings.ToLower(strings.TrimSpace(p))
		if trimmed != "" {
			set[trimmed] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// List returns all node groups enriched with live MatchedCount and AliveCount.
func (s *Service) List() ([]model.NodeGroup, error) {
	groups, err := s.store.ListNodeGroups()
	if err != nil {
		return nil, err
	}
	allNodes, err := s.store.ListNodes(model.NodeFilter{})
	if err != nil {
		return nil, err
	}
	for i := range groups {
		enrichGroupStats(&groups[i], allNodes)
	}
	return groups, nil
}

// Get returns a single node group by ID, enriched with live MatchedCount and AliveCount.
func (s *Service) Get(id int64) (*model.NodeGroup, error) {
	g, err := s.store.GetNodeGroup(id)
	if err != nil {
		return nil, err
	}
	allNodes, err := s.store.ListNodes(model.NodeFilter{})
	if err != nil {
		return nil, err
	}
	enrichGroupStats(g, allNodes)
	return g, nil
}

// Create validates and persists a new node group.
func (s *Service) Create(req model.NodeGroupRequest) (*model.NodeGroup, error) {
	normalized, err := validateGroupRequest(req, false)
	if err != nil {
		return nil, err
	}
	created, err := s.store.CreateNodeGroup(normalized, false)
	if err != nil {
		return nil, err
	}
	if allNodes, err := s.store.ListNodes(model.NodeFilter{}); err == nil {
		enrichGroupStats(created, allNodes)
	}
	s.notifyChanged()
	return created, nil
}

// Update validates and updates an existing node group.
func (s *Service) Update(id int64, req model.NodeGroupRequest) (*model.NodeGroup, error) {
	normalized, err := validateGroupRequest(req, true)
	if err != nil {
		return nil, err
	}
	updated, err := s.store.UpdateNodeGroup(id, normalized)
	if err != nil {
		return nil, err
	}
	if allNodes, err := s.store.ListNodes(model.NodeFilter{}); err == nil {
		enrichGroupStats(updated, allNodes)
	}
	s.notifyChanged()
	return updated, nil
}

// Delete deletes a node group by ID.
func (s *Service) Delete(id int64) error {
	if err := s.store.DeleteNodeGroup(id); err != nil {
		return err
	}
	s.notifyChanged()
	return nil
}

// SetSelectedNode persists the active selected node UID for a selector group.
func (s *Service) SetSelectedNode(groupID int64, uid string) error {
	if _, err := s.store.GetNodeGroup(groupID); err != nil {
		return err
	}
	if err := s.store.SetGroupSelectedNode(groupID, uid); err != nil {
		return err
	}
	s.notifyChanged()
	return nil
}

// Preview evaluates a draft NodeGroupRequest against stored nodes without saving.
func (s *Service) Preview(req model.NodeGroupRequest) ([]model.Node, error) {
	if req.Type != "" {
		if err := validateGroupType(req.Type); err != nil {
			return nil, err
		}
	}
	if err := validateGroupRegexes(req.FilterInclude, req.FilterExclude); err != nil {
		return nil, err
	}

	allNodes, err := s.store.ListNodes(model.NodeFilter{})
	if err != nil {
		return nil, err
	}
	draft := model.NodeGroup{
		Name:                strings.TrimSpace(req.Name),
		Type:                strings.TrimSpace(req.Type),
		FilterSubscriptions: strings.TrimSpace(req.FilterSubscriptions),
		FilterProtocols:     strings.TrimSpace(req.FilterProtocols),
		FilterInclude:       req.FilterInclude,
		FilterExclude:       req.FilterExclude,
		PinnedNodeUIDs:      req.PinnedNodeUIDs,
		ExcludedNodeUIDs:    req.ExcludedNodeUIDs,
	}
	return matchNodesInternal(draft, allNodes)
}

// ResolveGroupNodes returns the live ordered list of matched nodes for a persisted group.
func (s *Service) ResolveGroupNodes(groupID int64) ([]model.Node, error) {
	g, err := s.store.GetNodeGroup(groupID)
	if err != nil {
		return nil, err
	}
	allNodes, err := s.store.ListNodes(model.NodeFilter{})
	if err != nil {
		return nil, err
	}
	return MatchNodes(*g, allNodes), nil
}

// AutoGroup generates regional node groups (only for regions matching >= 1 node)
// plus the special "自动选择" (urltest) and "全部节点" (selector) groups, skipping
// already-existing group names. When req.DryRun is true, no changes are persisted.
func (s *Service) AutoGroup(req model.AutoGroupRequest) (*model.AutoGroupResult, error) {
	allNodes, err := s.store.ListNodes(model.NodeFilter{})
	if err != nil {
		return nil, err
	}
	existingGroups, err := s.store.ListNodeGroups()
	if err != nil {
		return nil, err
	}

	existingByName := make(map[string]model.NodeGroup, len(existingGroups))
	for _, g := range existingGroups {
		existingByName[g.Name] = g
	}

	templates := AutoGroupTemplates()
	result := &model.AutoGroupResult{
		Groups: make([]model.NodeGroup, 0),
	}

	for _, tmpl := range templates {
		tmpl.FilterSubscriptions = strings.TrimSpace(req.FilterSubscriptions)
		tmpl.FilterProtocols = strings.TrimSpace(req.FilterProtocols)

		if _, exists := existingByName[tmpl.Name]; exists {
			result.Skipped++
			continue
		}

		draft := model.NodeGroup{
			Name:                tmpl.Name,
			Type:                tmpl.Type,
			FilterSubscriptions: tmpl.FilterSubscriptions,
			FilterProtocols:     tmpl.FilterProtocols,
			FilterInclude:       tmpl.FilterInclude,
			FilterExclude:       tmpl.FilterExclude,
			TestURL:             tmpl.TestURL,
			TestIntervalSec:     tmpl.TestIntervalSec,
			ToleranceMS:         tmpl.ToleranceMS,
			Priority:            tmpl.Priority,
			Enabled:             true,
			IsTemplate:          true,
		}
		matched := MatchNodes(draft, allNodes)

		// Only create regional groups (Priority < 100) when at least 1 node matches.
		if len(matched) == 0 && tmpl.Priority < 100 {
			continue
		}

		alive := countAliveNodes(matched)
		if req.DryRun {
			draft.MatchedCount = len(matched)
			draft.AliveCount = alive
			result.Groups = append(result.Groups, draft)
			result.Created++
			continue
		}

		created, err := s.store.CreateNodeGroup(tmpl, true)
		if err != nil {
			if isDuplicateGroupNameErr(err) {
				result.Skipped++
				continue
			}
			return result, err
		}
		created.MatchedCount = len(matched)
		created.AliveCount = alive
		result.Groups = append(result.Groups, *created)
		result.Created++
	}

	if !req.DryRun && result.Created > 0 {
		s.notifyChanged()
	}
	return result, nil
}

// AutoGroupTemplates returns the full ordered list of 34 global regional templates
// plus the 2 special groups ("自动选择" and "全部节点").
func AutoGroupTemplates() []model.NodeGroupRequest {
	enabled := true
	return []model.NodeGroupRequest{
		// Asia
		{Name: "香港节点", Type: "selector", FilterInclude: `(?i)🇭🇰|(?:^|[^a-z])hk(?:$|[^a-z])|香港|港|hong\s*kong`, FilterExclude: "免费|过期|流量|官网|到期", Enabled: &enabled, Priority: 0},
		{Name: "台湾节点", Type: "selector", FilterInclude: `(?i)🇹🇼|(?:^|[^a-z])tw(?:$|[^a-z])|台湾|台|taiwan`, FilterExclude: "免费|过期", Enabled: &enabled, Priority: 1},
		{Name: "日本节点", Type: "selector", FilterInclude: `(?i)🇯🇵|(?:^|[^a-z])jp(?:$|[^a-z])|日本|日|japan`, FilterExclude: "免费|过期", Enabled: &enabled, Priority: 2},
		{Name: "韩国节点", Type: "selector", FilterInclude: `(?i)🇰🇷|(?:^|[^a-z])kr(?:$|[^a-z])|韩国|韩|korea`, FilterExclude: "免费|过期", Enabled: &enabled, Priority: 3},
		{Name: "新加坡节点", Type: "selector", FilterInclude: `(?i)🇸🇬|(?:^|[^a-z])sg(?:$|[^a-z])|新加坡|坡|狮城|singapore`, FilterExclude: "免费|过期", Enabled: &enabled, Priority: 4},
		{Name: "印度节点", Type: "selector", FilterInclude: `(?i)🇮🇳|(?:^|[^a-z])in(?:$|[^a-z])|印度|india`, FilterExclude: "免费", Enabled: &enabled, Priority: 5},
		{Name: "泰国节点", Type: "selector", FilterInclude: `(?i)🇹🇭|(?:^|[^a-z])th(?:$|[^a-z])|泰国|thailand`, FilterExclude: "免费", Enabled: &enabled, Priority: 6},
		{Name: "越南节点", Type: "selector", FilterInclude: `(?i)🇻🇳|(?:^|[^a-z])vn(?:$|[^a-z])|越南|vietnam`, FilterExclude: "免费", Enabled: &enabled, Priority: 7},
		{Name: "菲律宾节点", Type: "selector", FilterInclude: `(?i)🇵🇭|(?:^|[^a-z])ph(?:$|[^a-z])|菲律宾|philippines`, FilterExclude: "免费", Enabled: &enabled, Priority: 8},

		// Americas
		{Name: "美国节点", Type: "selector", FilterInclude: `(?i)🇺🇸|(?:^|[^a-z])us(?:$|[^a-z])|美国|美|united\s*states|america`, FilterExclude: "免费|过期", Enabled: &enabled, Priority: 10},
		{Name: "加拿大节点", Type: "selector", FilterInclude: `(?i)🇨🇦|(?:^|[^a-z])ca(?:$|[^a-z])|加拿大|canada`, FilterExclude: "免费", Enabled: &enabled, Priority: 11},
		{Name: "巴西节点", Type: "selector", FilterInclude: `(?i)🇧🇷|(?:^|[^a-z])br(?:$|[^a-z])|巴西|brazil`, FilterExclude: "免费", Enabled: &enabled, Priority: 12},
		{Name: "阿根廷节点", Type: "selector", FilterInclude: `(?i)🇦🇷|(?:^|[^a-z])ar(?:$|[^a-z])|阿根廷|argentina`, FilterExclude: "免费", Enabled: &enabled, Priority: 13},
		{Name: "墨西哥节点", Type: "selector", FilterInclude: `(?i)🇲🇽|(?:^|[^a-z])mx(?:$|[^a-z])|墨西哥|mexico`, FilterExclude: "免费", Enabled: &enabled, Priority: 14},

		// Europe
		{Name: "英国节点", Type: "selector", FilterInclude: `(?i)🇬🇧|(?:^|[^a-z])uk(?:$|[^a-z])|英国|英|united\s*kingdom|britain`, FilterExclude: "免费", Enabled: &enabled, Priority: 20},
		{Name: "法国节点", Type: "selector", FilterInclude: `(?i)🇫🇷|(?:^|[^a-z])fr(?:$|[^a-z])|法国|france`, FilterExclude: "免费", Enabled: &enabled, Priority: 21},
		{Name: "德国节点", Type: "selector", FilterInclude: `(?i)🇩🇪|(?:^|[^a-z])de(?:$|[^a-z])|德国|德|germany`, FilterExclude: "免费", Enabled: &enabled, Priority: 22},
		{Name: "荷兰节点", Type: "selector", FilterInclude: `(?i)🇳🇱|(?:^|[^a-z])nl(?:$|[^a-z])|荷兰|netherlands`, FilterExclude: "免费", Enabled: &enabled, Priority: 23},
		{Name: "瑞士节点", Type: "selector", FilterInclude: `(?i)🇨🇭|(?:^|[^a-z])ch(?:$|[^a-z])|瑞士|switzerland`, FilterExclude: "免费", Enabled: &enabled, Priority: 24},
		{Name: "瑞典节点", Type: "selector", FilterInclude: `(?i)🇸🇪|(?:^|[^a-z])se(?:$|[^a-z])|瑞典|sweden`, FilterExclude: "免费", Enabled: &enabled, Priority: 25},
		{Name: "挪威节点", Type: "selector", FilterInclude: `(?i)🇳🇴|(?:^|[^a-z])no(?:$|[^a-z])|挪威|norway`, FilterExclude: "免费", Enabled: &enabled, Priority: 26},
		{Name: "芬兰节点", Type: "selector", FilterInclude: `(?i)🇫🇮|(?:^|[^a-z])fi(?:$|[^a-z])|芬兰|finland`, FilterExclude: "免费", Enabled: &enabled, Priority: 27},
		{Name: "丹麦节点", Type: "selector", FilterInclude: `(?i)🇩🇰|(?:^|[^a-z])dk(?:$|[^a-z])|丹麦|denmark`, FilterExclude: "免费", Enabled: &enabled, Priority: 28},
		{Name: "意大利节点", Type: "selector", FilterInclude: `(?i)🇮🇹|(?:^|[^a-z])it(?:$|[^a-z])|意大利|italy`, FilterExclude: "免费", Enabled: &enabled, Priority: 29},
		{Name: "西班牙节点", Type: "selector", FilterInclude: `(?i)🇪🇸|(?:^|[^a-z])es(?:$|[^a-z])|西班牙|spain`, FilterExclude: "免费", Enabled: &enabled, Priority: 30},
		{Name: "葡萄牙节点", Type: "selector", FilterInclude: `(?i)🇵🇹|(?:^|[^a-z])pt(?:$|[^a-z])|葡萄牙|portugal`, FilterExclude: "免费", Enabled: &enabled, Priority: 31},
		{Name: "波兰节点", Type: "selector", FilterInclude: `(?i)🇵🇱|(?:^|[^a-z])pl(?:$|[^a-z])|波兰|poland`, FilterExclude: "免费", Enabled: &enabled, Priority: 32},
		{Name: "俄罗斯节点", Type: "selector", FilterInclude: `(?i)🇷🇺|(?:^|[^a-z])ru(?:$|[^a-z])|俄罗斯|俄|russia`, FilterExclude: "免费", Enabled: &enabled, Priority: 33},
		{Name: "土耳其节点", Type: "selector", FilterInclude: `(?i)🇹🇷|(?:^|[^a-z])tr(?:$|[^a-z])|土耳其|turkey`, FilterExclude: "免费", Enabled: &enabled, Priority: 34},

		// Oceania
		{Name: "澳大利亚节点", Type: "selector", FilterInclude: `(?i)🇦🇺|(?:^|[^a-z])au(?:$|[^a-z])|澳大利亚|澳洲|australia`, FilterExclude: "免费|AUS", Enabled: &enabled, Priority: 40},
		{Name: "新西兰节点", Type: "selector", FilterInclude: `(?i)🇳🇿|(?:^|[^a-z])nz(?:$|[^a-z])|新西兰|new\s*zealand`, FilterExclude: "免费", Enabled: &enabled, Priority: 41},

		// Africa / Middle East
		{Name: "南非节点", Type: "selector", FilterInclude: `(?i)🇿🇦|(?:^|[^a-z])za(?:$|[^a-z])|南非|south\s*africa`, FilterExclude: "免费", Enabled: &enabled, Priority: 50},
		{Name: "阿联酋节点", Type: "selector", FilterInclude: `(?i)🇦🇪|(?:^|[^a-z])ae(?:$|[^a-z])|阿联酋|迪拜|dubai|(?:^|[^a-z])uae(?:$|[^a-z])`, FilterExclude: "免费", Enabled: &enabled, Priority: 51},
		{Name: "以色列节点", Type: "selector", FilterInclude: `(?i)🇮🇱|(?:^|[^a-z])il(?:$|[^a-z])|以色列|israel`, FilterExclude: "免费", Enabled: &enabled, Priority: 52},

		// Special groups (always created if absent)
		{Name: "自动选择", Type: "urltest", FilterInclude: ".*", FilterExclude: "免费|过期|流量|官网|到期|剩余|套餐|订阅", Enabled: &enabled, Priority: 100, TestIntervalSec: 600, ToleranceMS: 100},
		{Name: "全部节点", Type: "selector", FilterInclude: ".*", FilterExclude: "", Enabled: &enabled, Priority: 101},
	}
}

func enrichGroupStats(g *model.NodeGroup, allNodes []model.Node) {
	if g == nil {
		return
	}
	matched := MatchNodes(*g, allNodes)
	g.MatchedCount = len(matched)
	g.AliveCount = countAliveNodes(matched)
}

func countAliveNodes(nodes []model.Node) int {
	alive := 0
	for _, n := range nodes {
		if n.Status == "alive" {
			alive++
		}
	}
	return alive
}

func validateGroupRequest(req model.NodeGroupRequest, allowEmptyType bool) (model.NodeGroupRequest, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Type = strings.ToLower(strings.TrimSpace(req.Type))

	if req.Name == "" {
		return req, errors.New("node group name is required")
	}
	if req.Type == "" {
		if !allowEmptyType {
			req.Type = "urltest"
		}
	} else {
		if err := validateGroupType(req.Type); err != nil {
			return req, err
		}
	}
	if err := validateGroupRegexes(req.FilterInclude, req.FilterExclude); err != nil {
		return req, err
	}
	return req, nil
}

func validateGroupType(groupType string) error {
	switch strings.ToLower(strings.TrimSpace(groupType)) {
	case "urltest", "selector", "fallback":
		return nil
	default:
		return fmt.Errorf("invalid node group type %q (must be urltest, selector, or fallback)", groupType)
	}
}

func validateGroupRegexes(includeRegex, excludeRegex string) error {
	if strings.TrimSpace(includeRegex) != "" {
		if _, err := regexp.Compile(includeRegex); err != nil {
			return fmt.Errorf("invalid filter_include regex: %w", err)
		}
	}
	if strings.TrimSpace(excludeRegex) != "" {
		if _, err := regexp.Compile(excludeRegex); err != nil {
			return fmt.Errorf("invalid filter_exclude regex: %w", err)
		}
	}
	return nil
}

func isDuplicateGroupNameErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") && strings.Contains(msg, "node_groups")
}

func (s *Service) notifyChanged() {
	if s.onChanged != nil {
		s.onChanged()
	}
}
