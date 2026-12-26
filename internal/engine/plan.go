package engine

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unsafe"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
)

type triggerPlan struct {
	needsInventory       bool
	functionSlots        []*expr
	eventName            []eventNamePart
	ownerHostIdx         int
	groups               []string
	eventRefs            []string
	eventInterfaces      []eventInterface
	eventVisible         []string
	eventItems           []config.Item
	tags                 config.Tags
	tagNames             []string
	host                 string
	stateHost            string
	trigger              config.Trigger
	expression, recovery *expr
	refs                 map[int64]bool
	timer                bool
	trendWindows         []string
	dependencies         []string
}
type correlationTarget struct{ host, trigger int }
type executionPlan struct {
	correlations        []correlationRule
	correlationTargets  map[string]correlationTarget
	correlationKeys     []string
	correlationNeedsOld bool
	lookup              planReferences
	targets             map[int64]itemSelection
	stateKeys           map[int64]string
	dependents          map[int64][]config.Item
	metrics             map[int64]metricOutput
	noHistory           map[int64]bool
	formulas            map[int64]*expr
	triggers            []*triggerPlan
	byItem              map[int64][]int
	always, timed       []int
	calculated          []store.CalculatedCheck
	singleCommit        map[int64]bool
}

type planReferences struct {
	foreach        map[filterKey][]itemSelection
	hosts          map[string]*config.Host
	hostIdx        map[string]int
	items          map[string]map[string]*config.Item
	itemsByKeyBase map[string][]itemSelection
}

func indexReferences(s *config.Snapshot) planReferences {
	refs := planReferences{
		foreach: make(map[filterKey][]itemSelection),
		hosts:   make(map[string]*config.Host, len(s.Hosts)),
		hostIdx: make(map[string]int, len(s.Hosts)),
		items:   make(map[string]map[string]*config.Item, len(s.Hosts)),
	}
	for i := range s.Hosts {
		h := &s.Hosts[i]
		refs.hosts[h.Name] = h
		refs.hostIdx[h.Name] = i
		items := make(map[string]*config.Item, len(h.Items))
		for j := range h.Items {
			item := &h.Items[j]
			if !item.HostObjectItem {
				items[item.Key] = item
			}
		}
		refs.items[h.Name] = items
	}
	return refs
}

func (index *planReferences) selectForeach(s *config.Snapshot, filter itemFilter) []itemSelection {
	if filter.host != "*" {
		hi, ok := index.hostIdx[filter.host]
		if !ok {
			return []itemSelection{}
		}
		h := &s.Hosts[hi]
		if !config.Active(h.Enabled) {
			return []itemSelection{}
		}
		selected := []itemSelection{}
		for ii := range h.Items {
			it := &h.Items[ii]
			if !it.HostObjectItem && filter.matchesPtr(h, it) {
				selected = append(selected, itemSelection{hi, ii})
			}
		}
		return selected
	}
	if index.itemsByKeyBase == nil {
		index.itemsByKeyBase = make(map[string][]itemSelection)
		for hi := range s.Hosts {
			h := &s.Hosts[hi]
			if !config.Active(h.Enabled) {
				continue
			}
			for ii := range h.Items {
				it := &h.Items[ii]
				if !it.HostObjectItem && config.Active(it.Enabled) {
					base := itemKeyBase(it.Key)
					index.itemsByKeyBase[base] = append(index.itemsByKeyBase[base], itemSelection{hi, ii})
				}
			}
		}
	}
	candidates := index.itemsByKeyBase[filter.key]
	if len(candidates) == 0 {
		return []itemSelection{}
	}
	selected := make([]itemSelection, 0, len(candidates))
	for _, cand := range candidates {
		h := &s.Hosts[cand.host]
		it := &h.Items[cand.item]
		if filter.matchesPtr(h, it) {
			selected = append(selected, cand)
		}
	}
	return selected
}
func triggerKey(host, id string) string { return host + "\x00" + id }
func expressionRefs(x *expr, host string, s *config.Snapshot, calculated bool, allowMissing ...bool) (map[int64]bool, bool, error) {
	refs := indexReferences(s)
	return refs.expressionRefs(x, host, s, calculated, allowMissing...)
}
func (index *planReferences) expressionRefs(x *expr, host string, s *config.Snapshot, calculated bool, allowMissing ...bool) (map[int64]bool, bool, error) {
	refs := map[int64]bool{}
	timer := false
	profile, zone := "", ""
	if owner := index.hosts[host]; owner != nil {
		profile, zone = owner.SemanticsVersion, owner.Timezone
	}
	var walk func(*expr) error
	walk = func(x *expr) error {
		if x == nil {
			return nil
		}
		if x.op == "trigger_value" {
			if calculated || len(allowMissing) > 0 {
				return fmt.Errorf("{TRIGGER.VALUE} requires a trigger expression")
			}
			return nil
		}
		if x.op == "count" && x.values != nil && len(x.values) > 1 && profile == "6.0" {
			return fmt.Errorf("count vector matching parameters require 7.x semantics")
		}
		if profile == "6.0" && (x.op == "jsonpath" || x.op == "xmlxpath") {
			return fmt.Errorf("%s expression function requires 7.x semantics", x.op)
		}
		if x.op == "histogram_quantile" && !calculated {
			return fmt.Errorf("histogram_quantile is supported only in calculated items")
		}
		if timeFunctions[x.op] {
			timer = true
		}
		if isForeach(x.op) {
			if !calculated {
				return fmt.Errorf("foreach is supported only in calculated items")
			}
			filter, err := validateForeach(x.op, x.args, host, profile)
			if err != nil {
				return err
			}
			key := filterKey{host, x.args[0]}
			selected, ok := index.foreach[key]
			if !ok {
				selected = index.selectForeach(s, filter)
				index.foreach[key] = selected
			}
			if x.op != "exists_foreach" && x.op != "item_count" {
				for _, target := range selected {
					refs[s.Hosts[target.host].Items[target.item].ID] = true
				}
			}
			return nil
		}
		if x.args != nil {
			if profile != "" && profile != "7.4" && (x.op == "logtimestamp" || x.op == "lastclock" || x.op == "firstclock") {
				return fmt.Errorf("%s requires Zabbix 7.4 semantics", x.op)
			}
			if len(x.args) == 0 {
				return fmt.Errorf("missing %s parameters", x.op)
			}
			reference := x.args[0]
			if !strings.HasPrefix(reference, "/") {
				return fmt.Errorf("%s requires an item reference", x.op)
			}
			parts := strings.SplitN(reference[1:], "/", 2)
			if len(parts) != 2 {
				return fmt.Errorf("invalid item reference %s", reference)
			}
			name := parts[0]
			if name == "" {
				name = host
			}
			item := index.items[name][parts[1]]
			if item == nil {
				if calculated || len(allowMissing) > 0 && allowMissing[0] {
					return nil
				}
				return fmt.Errorf("unresolved item reference %s", reference)
			}
			refs[item.ID] = true
			valueType := item.ValueType
			regexps := index.hosts[name].RegularExpressions
			if x.op == "trendstl" {
				if valueType != "uint" && valueType != "float" {
					return fmt.Errorf("trendstl requires a numeric item")
				}
				if _, err := stlParameters(x.args); err != nil {
					return err
				}
				timer = true
				return nil
			}
			if baselineFunctions[x.op] {
				if valueType != "uint" && valueType != "float" {
					return fmt.Errorf("%s requires a numeric item", x.op)
				}
				if _, err := baselineParameters(x.args); err != nil {
					return err
				}
				timer = true
				return nil
			}
			if trendFunctions[x.op] {
				if len(x.args) != 2 {
					return fmt.Errorf("trend function requires period and shift")
				}
				if _, _, err := trendWindow(x.args[1], 1700000000, zone); err != nil {
					return err
				}
				timer = true
				return nil
			}
			if x.op == "nodata" {
				timer = true
			}
			if _, err := parseHistoryWindow(x.op, x.args, 1700000000, 0); err != nil {
				return err
			}

			if (x.op == "count" || x.op == "find" || x.op == "countunique") && len(x.args) > 2 {
				switch argumentString(x.args[2]) {
				case "", "eq", "ne", "gt", "ge", "lt", "le", "like", "regexp", "iregexp", "bitand":
				default:
					return fmt.Errorf("unsupported history match operator %s", x.args[2])
				}
			}
			pattern := ""
			if (x.op == "count" || x.op == "countunique" || x.op == "find") && len(x.args) > 3 {
				pattern = argumentString(x.args[3])
			}
			if (x.op == "logsource" || x.op == "logeventid") && len(x.args) > 2 {
				pattern = argumentString(x.args[2])
			}
			if strings.HasPrefix(pattern, "@") {
				if _, err := config.MatchRegularExpression(regexps, pattern, "", false); err != nil {
					return err
				}
			}

			if err := validateHistoryParameters(x.op, x.args); err != nil {
				return err
			}
		}
		if e := walk(x.left); e != nil {
			return e
		}
		for _, value := range x.values {
			if err := walk(value); err != nil {
				return err
			}
		}
		return walk(x.right)
	}
	e := walk(x)
	return refs, timer, e
}
func buildPlan(s *config.Snapshot) (*executionPlan, error) {
	p := &executionPlan{
		targets:    map[int64]itemSelection{},
		stateKeys:  map[int64]string{},
		dependents: map[int64][]config.Item{},
		metrics:    map[int64]metricOutput{},
		formulas:   map[int64]*expr{},
		noHistory:  map[int64]bool{},
	}
	// Validation also runs before Store.Apply, when durable IDs have not been assigned.
	// Assign private temporary IDs without mutating the candidate snapshot.
	copySnap := *s
	copySnap.Hosts = append([]config.Host(nil), s.Hosts...)
	var next int64
	for _, h := range s.Hosts {
		for _, it := range h.Items {
			if it.ID > next {
				next = it.ID
			}
		}
	}
	for i := range copySnap.Hosts {
		h := &copySnap.Hosts[i]
		detached := false
		for j := range h.Items {
			if h.Items[j].ID == 0 {
				if !detached {
					h.Items = append([]config.Item(nil), h.Items...)
					detached = true
				}
				next++
				h.Items[j].ID = next
			}
		}
	}
	s = &copySnap
	p.lookup = indexReferences(s)
	for _, rule := range s.Correlations {
		if !rule.Active() {
			continue
		}
		compiled, err := compileCorrelation(rule)
		if err != nil {
			return nil, err
		}
		p.correlations = append(p.correlations, compiled)
		for _, condition := range rule.Filter.Conditions {
			switch condition.Type {
			case "0", "3", "4":
				p.correlationNeedsOld = true
			}
		}
		for _, op := range rule.Operations {
			if op.Type == "0" {
				p.correlationNeedsOld = true
			}
		}
	}
	if len(p.correlations) > 0 {
		p.correlationTargets = make(map[string]correlationTarget)
		for hi := range s.Hosts {
			h := &s.Hosts[hi]
			for ti := range h.Triggers {
				key := "trigger:" + config.HostIdentity(*h) + ":" + h.Triggers[ti].ID
				p.correlationTargets[key] = correlationTarget{hi, ti}
				p.correlationKeys = append(p.correlationKeys, key)
			}
		}
	}
	items := map[int64]store.CalculatedCheck{}
	edges := map[int64][]int64{}
	allTriggers := map[string]*triggerPlan{}
	var triggerKeys []string
	protoCache := map[hostProtoValidationKey]bool{}
	for hi, h := range s.Hosts {
		if !config.Active(h.Enabled) {
			continue
		}
		keys := map[string]int64{}
		location, _ := config.LoadLocation(h.Timezone)
		for ii, it := range h.Items {
			p.targets[it.ID] = itemSelection{hi, ii}
			p.stateKeys[it.ID] = "item:" + strconv.FormatInt(it.ID, 10)
			if it.ValueType == "float" || it.ValueType == "uint" {
				p.metrics[it.ID] = compileMetricOutput(&h, it)
			}
			if !it.HostObjectItem {
				keys[it.Key] = it.ID
			}
			p.noHistory[it.ID] = it.History == "0"
			interval, _ := config.ParseInterval(it.Delay)
			fp := ""
			if it.Mode == "calculated" || it.Mode == "internal" {
				fp = store.CalculatedFingerprint(it.Formula, it.Delay, h.Timezone)
			}
			items[it.ID] = store.CalculatedCheck{Host: h.Name, Item: it, Interval: interval, Timezone: h.Timezone, Location: location, Fingerprint: fp}
		}
		for _, it := range h.Items {
			if e := validateItemWithCache(h, it, protoCache); e != nil {
				return nil, e
			}
			if it.Mode == "dependent" {
				id, ok := keys[it.Master]
				if !ok {
					return nil, fmt.Errorf("host %s key %s: unresolved master %s", h.Name, it.Key, it.Master)
				}
				p.dependents[id] = append(p.dependents[id], it)
				edges[it.ID] = append(edges[it.ID], id)
			}
			if it.Mode == "calculated" {
				if it.Formula == "" {
					return nil, fmt.Errorf("host %s calculated key %s: formula required", h.Name, it.Key)
				}
				tree, e := parseExpression(it.Formula)
				if e != nil {
					return nil, fmt.Errorf("host %s calculated key %s: %w", h.Name, it.Key, e)
				}
				refs, _, e := p.lookup.expressionRefs(tree, h.Name, s, true)
				if e != nil {
					return nil, fmt.Errorf("host %s calculated key %s: %w", h.Name, it.Key, e)
				}
				p.formulas[it.ID] = tree
				for id := range refs {
					edges[it.ID] = append(edges[it.ID], id)
				}
			}
		}
		for _, t := range h.Triggers {
			if t.Severity < 0 || t.Severity > 5 {
				return nil, fmt.Errorf("host %s trigger %s: invalid severity %d", h.Name, t.Name, t.Severity)
			}
			if t.EventMode != "" && t.EventMode != "SINGLE" && t.EventMode != "MULTIPLE" {
				return nil, fmt.Errorf("trigger %s: invalid event mode %s", t.Name, t.EventMode)
			}
			key := triggerKey(h.Name, t.ID)
			if _, ok := allTriggers[key]; ok {
				return nil, fmt.Errorf("host %s duplicate trigger %s", h.Name, t.ID)
			}
			if !config.Active(t.Enabled) {
				allTriggers[key] = &triggerPlan{ownerHostIdx: hi, host: h.Name, stateHost: config.HostIdentity(h), trigger: t, refs: map[int64]bool{}}
				triggerKeys = append(triggerKeys, key)
				continue
			}
			tree, e := parseExpression(t.Expression)
			if e != nil {
				return nil, fmt.Errorf("host %s trigger %s: %w", h.Name, t.Name, e)
			}
			refs, timer, e := p.lookup.expressionRefs(tree, h.Name, s, false)
			if e != nil {
				return nil, fmt.Errorf("host %s trigger %s: %w", h.Name, t.Name, e)
			}
			tp := &triggerPlan{ownerHostIdx: hi, host: h.Name, stateHost: config.HostIdentity(h), trigger: t, expression: tree, refs: refs, timer: timer}
			tp.groups = append([]string(nil), h.Groups...)
			tp.eventRefs = expressionReferences(tree)
			tp.tags = config.MergeTags(h.Tags, t.Tags)
			for _, ref := range tp.eventRefs {
				owner, key, ok := strings.Cut(strings.TrimPrefix(ref, "/"), "/")
				if !ok {
					continue
				}
				if owner == "" {
					owner = h.Name
				}
				visible := owner
				endpoint := eventInterface{"*UNKNOWN*", "*UNKNOWN*", "*UNKNOWN*", "*UNKNOWN*"}
				if host := p.lookup.hosts[owner]; host != nil {
					if owner != h.Name {
						tp.groups = append(tp.groups, host.Groups...)
					}
					endpoint = eventEndpoint(*host, config.Item{})
					if host.VisibleName != "" {
						visible = host.VisibleName
					}
					tp.tags = config.MergeTags(tp.tags, host.Tags)
					if item := p.lookup.items[owner][key]; item != nil {
						endpoint = eventEndpoint(*host, *item)
						tp.eventItems = append(tp.eventItems, *item)
						tp.tags = config.MergeTags(tp.tags, item.Tags)
					}
				}
				tp.eventVisible = append(tp.eventVisible, visible)
				tp.eventInterfaces = append(tp.eventInterfaces, endpoint)
			}
			tp.tagNames = slices.Sorted(maps.Keys(tp.tags))
			name := t.EventName
			if name == "" {
				name = t.Name
			}

			if t.Recovery != "" {
				tp.recovery, e = parseExpression(t.Recovery)
				if e != nil {
					return nil, e
				}
				more, tm, e := p.lookup.expressionRefs(tp.recovery, h.Name, s, false)
				if e != nil {
					return nil, e
				}
				for id := range more {
					refs[id] = true
				}
				tp.timer = tp.timer || tm
			}
			tp.eventName, e = compileEventName(name, &h, s, tp, p.lookup)
			if e != nil {
				return nil, fmt.Errorf("host %s trigger %s event_name: %w", h.Name, t.Name, e)
			}
			needsFunctions := false
			for key, entries := range tp.tags {
				tp.needsInventory = tp.needsInventory || strings.Contains(key, "{INVENTORY.")
				for _, value := range entries {
					tp.needsInventory = tp.needsInventory || strings.Contains(value, "{INVENTORY.")
				}
			}
			for _, part := range tp.eventName {
				needsFunctions = needsFunctions || strings.Contains(part.text, "{FUNCTION.VALUE")
			}
			if needsFunctions {
				tp.functionSlots = expressionFunctions(tp.expression)
			}
			tp.trendWindows = onlyTrendWindows(tp.expression, tp.recovery)
			allTriggers[key] = tp
			triggerKeys = append(triggerKeys, key)
		}
	}
	marks := map[int64]int{}
	var visit func(int64) error
	visit = func(id int64) error {
		if marks[id] == 1 {
			return locatedFailure(items[id].Host, items[id].Item.Key, "formula", fmt.Errorf("calculated/dependent item cycle at %s/%s", items[id].Host, items[id].Item.Key))
		}
		if marks[id] == 2 {
			return nil
		}
		marks[id] = 1
		for _, dep := range edges[id] {
			if e := visit(dep); e != nil {
				return e
			}
		}
		marks[id] = 2
		if (items[id].Item.Mode == "calculated" || items[id].Item.Mode == "internal") && config.Active(items[id].Item.Enabled) {
			p.calculated = append(p.calculated, items[id])
		}
		return nil
	}
	var ids []int64
	for id := range items {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if e := visit(id); e != nil {
			return nil, e
		}
	}
	bySource := make(map[string][]string)
	byExpression := make(map[string][]string)
	for _, key := range triggerKeys {
		tp := allTriggers[key]
		byExpression[tp.trigger.Expression] = append(byExpression[tp.trigger.Expression], key)
		if id := tp.trigger.SourceID; id != "" {
			ref := triggerKey(tp.host, id)
			bySource[ref] = append(bySource[ref], key)
		}
		if id := tp.trigger.APISourceID; id != "" && id != tp.trigger.SourceID {
			ref := triggerKey(tp.host, id)
			bySource[ref] = append(bySource[ref], key)
		}
	}
	for _, key := range triggerKeys {
		tp := allTriggers[key]
		for _, dep := range tp.trigger.Dependencies {
			resolved := ""
			sameHost := triggerKey(tp.host, dep)
			if _, ok := allTriggers[sameHost]; ok {
				resolved = sameHost
			} else if candidates := bySource[sameHost]; len(candidates) > 0 {
				if len(candidates) > 1 {
					return nil, fmt.Errorf("ambiguous trigger dependency %s", dep)
				}
				resolved = candidates[0]
			}
			if resolved == "" {
				expression := dep
				if strings.HasPrefix(dep, "\x00") {
					if parts := strings.Split(dep, "\x00"); len(parts) == 4 {
						expression = parts[2]
					}
				}
				for _, key := range byExpression[expression] {
					if config.TriggerDependencyMatches(dep, allTriggers[key].trigger) {
						if resolved != "" {
							return nil, fmt.Errorf("ambiguous trigger dependency %s", dep)
						}
						resolved = key
					}
				}
			}
			if resolved == "" {
				return nil, locatedFailure(tp.host, tp.trigger.ID, "dependencies", fmt.Errorf("host %s trigger %s: unresolved dependency %s", tp.host, tp.trigger.Name, dep))
			}
			tp.dependencies = append(tp.dependencies, resolved)
		}
	}
	tm := map[string]int{}
	var visitTrigger func(string) error
	visitTrigger = func(key string) error {
		if tm[key] == 1 {
			tp := allTriggers[key]
			return locatedFailure(tp.host, tp.trigger.ID, "dependencies", fmt.Errorf("host %s trigger %s: trigger dependency cycle", tp.host, tp.trigger.Name))
		}
		if tm[key] == 2 {
			return nil
		}
		tm[key] = 1
		for _, dep := range allTriggers[key].dependencies {
			if e := visitTrigger(dep); e != nil {
				return e
			}
		}
		tm[key] = 2
		p.triggers = append(p.triggers, allTriggers[key])
		return nil
	}
	for _, key := range triggerKeys {
		if e := visitTrigger(key); e != nil {
			return nil, e
		}
	}
	// Parent plans precede children, so transitive dependencies can be flattened once.
	for _, tp := range p.triggers {
		seen := map[string]bool{}
		var expanded []string
		for _, dep := range tp.dependencies {
			if !config.Active(allTriggers[dep].trigger.Enabled) {
				continue
			}
			for _, key := range append([]string{dep}, allTriggers[dep].dependencies...) {
				if !seen[key] {
					seen[key] = true
					expanded = append(expanded, key)
				}
			}
		}
		tp.dependencies = expanded
	}
	for _, tp := range p.triggers {
		for i, dep := range tp.dependencies {
			owner := allTriggers[dep]
			tp.dependencies[i] = "trigger:" + owner.stateHost + ":" + owner.trigger.ID
		}
	}

	p.byItem = map[int64][]int{}
	for index, tp := range p.triggers {
		if !config.Active(tp.trigger.Enabled) {
			continue
		}
		if len(tp.refs) == 0 {
			p.always = append(p.always, index)
		}
		if tp.timer {
			p.timed = append(p.timed, index)
		}
		for id := range tp.refs {
			p.byItem[id] = append(p.byItem[id], index)
		}
	}
	// A root can execute a dependent's script or publish a discovery revision.
	// Find those boundaries once, including indirect dependents.
	p.singleCommit = make(map[int64]bool, len(items))
	var singleCommit func(int64) bool
	singleCommit = func(id int64) bool {
		if single, ok := p.singleCommit[id]; ok {
			return single
		}
		item := items[id].Item
		single := item.Discovery != nil
		for _, step := range item.Preprocessing {
			single = single || step.Type == "JAVASCRIPT"
		}
		for _, dependent := range p.dependents[id] {
			single = single || singleCommit(dependent.ID)
		}
		p.singleCommit[id] = single
		return single
	}
	for id := range items {
		singleCommit(id)
	}

	return p, nil
}

type hostProtoValidationKey struct {
	id, hostName, hostAddr, hostTransport, hostSemVer, hostTZ, protoTZ string
	tls                                                                config.TLS
	templatesPtr                                                       *config.Template
	templatesLen                                                       int
	itemsPtr                                                           *config.Item
	itemsLen                                                           int
	hostTplsPtr                                                        *string
	hostTplsLen                                                        int
	allowedPtr                                                         *string
	allowedLen                                                         int
	macrosPtr, hostMacrosPtr, regexPtr                                 unsafe.Pointer
	macrosLen, hostMacrosLen                                           int
	hostEnabledNil, hostEnabledVal                                     bool
}

func makeHostProtoValidationKey(p config.HostPrototype, regex map[string][]config.RegularExpression) (hostProtoValidationKey, bool) {
	if len(p.Host.AgentInterfaces) != 0 || len(p.Host.SNMPInterfaces) != 0 ||
		len(p.Host.Triggers) != 0 || len(p.Host.Tags) != 0 || len(p.Host.Groups) != 0 ||
		len(p.Host.TLSAccept) != 0 || len(p.Host.Inventory) != 0 || p.Host.DiscoveryDefinition != nil ||
		p.Host.PSKIdentity != "" || p.Host.PSKFile != "" || p.Host.Issuer != "" || p.Host.Subject != "" ||
		p.Host.TLSConnect != "" || p.Host.InventoryMode != "" || p.Host.VisibleName != "" {
		return hostProtoValidationKey{}, false
	}
	var mPtr, hmPtr, rPtr unsafe.Pointer
	if len(p.Macros) > 0 {
		mPtr = reflect.ValueOf(p.Macros).UnsafePointer()
	}
	if len(p.Host.Macros) > 0 {
		hmPtr = reflect.ValueOf(p.Host.Macros).UnsafePointer()
	}
	if len(regex) > 0 {
		rPtr = reflect.ValueOf(regex).UnsafePointer()
	}
	k := hostProtoValidationKey{
		id:             p.ID,
		hostName:       p.Host.Name,
		hostAddr:       p.Host.Address,
		hostTransport:  p.Host.Transport,
		hostSemVer:     p.Host.SemanticsVersion,
		hostTZ:         p.Host.Timezone,
		protoTZ:        p.Timezone,
		tls:            p.TLS,
		templatesPtr:   unsafe.SliceData(p.Templates),
		templatesLen:   len(p.Templates),
		itemsPtr:       unsafe.SliceData(p.Host.Items),
		itemsLen:       len(p.Host.Items),
		hostTplsPtr:    unsafe.SliceData(p.Host.Templates),
		hostTplsLen:    len(p.Host.Templates),
		allowedPtr:     unsafe.SliceData(p.Host.Allowed),
		allowedLen:     len(p.Host.Allowed),
		macrosPtr:      mPtr,
		hostMacrosPtr:  hmPtr,
		regexPtr:       rPtr,
		macrosLen:      len(p.Macros),
		hostMacrosLen:  len(p.Host.Macros),
		hostEnabledNil: p.Host.Enabled == nil,
	}
	if p.Host.Enabled != nil {
		k.hostEnabledVal = *p.Host.Enabled
	}
	return k, true
}

func validateItem(h config.Host, it config.Item) error {
	return validateItemWithCache(h, it, nil)
}

func validateItemWithCache(h config.Host, it config.Item, protoCache map[hostProtoValidationKey]bool) error {
	if it.SemanticsVersion == "" {
		it.SemanticsVersion = h.SemanticsVersion
	}

	if it.Mode != "" && it.Mode != "active" && it.Mode != "passive" && it.Mode != "dependent" && it.Mode != "calculated" && it.Mode != "internal" && it.Mode != "nested" && it.Mode != "snmp" && it.Mode != "snmptrap" && it.Mode != "icmp" {
		return fmt.Errorf("key %s: unsupported mode %s", it.Key, it.Mode)
	}
	if it.Mode == "nested" && (it.Discovery == nil || it.SemanticsVersion != "7.4") {
		return fmt.Errorf("nested discovery requires a discovery rule and 7.4 semantics")
	}

	if it.Mode == "internal" && it.Key != "zabbix[host,agent,available]" && it.Key != "zabbix[host,active_agent,available]" && it.Key != "zabbix[host,snmp,available]" {
		return fmt.Errorf("unsupported internal item %s", it.Key)
	}
	if it.Mode == "icmp" {
		if _, err := config.ICMPEndpoint(h, it); err != nil {
			return err
		}
	}
	if it.Mode == "passive" {
		a, err := config.AgentForItem(h, it)
		if err != nil {
			return err
		}
		if a.Address == "" {
			return fmt.Errorf("key %s: passive Agent address required", it.Key)
		}
	}
	if it.Mode == "snmp" || it.Mode == "snmptrap" {
		if _, err := config.SNMPForItem(h, it); err != nil {
			return err
		}
		if it.Mode == "snmp" && !strings.Contains(it.SNMPOID, "{#") {
			spec, err := snmp.ParseSpec(it.SNMPOID)
			if err != nil {
				return fmt.Errorf("key %s: %w", it.Key, err)
			}
			if it.SemanticsVersion == "6.0" && (spec.Kind == "walk" || spec.Kind == "get") {
				return fmt.Errorf("key %s: walk/get OIDs require 7.x semantics", it.Key)
			}
		}
		if it.Mode == "snmptrap" {
			name, args, err := snmp.Parameters(it.Key)
			if err != nil || !(name == "snmptrap.fallback" && args == nil || name == "snmptrap" && len(args) == 1) {
				return fmt.Errorf("key %s: invalid SNMP trap key", it.Key)
			}
			if name == "snmptrap" {
				if _, err := config.MatchRegularExpression(h.RegularExpressions, args[0], "", false); err != nil {
					return fmt.Errorf("key %s: invalid trap regular expression", it.Key)
				}
			}
		}
	}
	for index, duration := range []string{it.Delay, it.Timeout, it.History, it.Trends} {
		if duration == "0" && (index >= 2 || index == 0 && (it.Mode == "dependent" || it.Mode == "nested" || it.Mode == "snmptrap")) {
			continue
		}
		if duration != "" && !strings.Contains(duration, "{#") && !strings.Contains(duration, "{$") {
			if index == 0 {
				if _, err := config.ParseInterval(duration); err != nil {
					return fmt.Errorf("key %s: %w", it.Key, err)
				}
				continue
			}
			d, e := config.Duration(duration)
			if e != nil || d <= 0 {
				return fmt.Errorf("key %s: invalid duration %s", it.Key, duration)
			}
		}
	}
	if it.ValueType == "log" {
		if _, _, err := logDestination(&h, it); err != nil {
			return fmt.Errorf("key %s: %w", it.Key, err)
		}
	}
	for _, step := range it.Preprocessing {
		if strings.HasPrefix(step.Type, "SNMP_") && it.SemanticsVersion == "6.0" {
			return fmt.Errorf("key %s: SNMP preprocessing requires 7.x semantics", it.Key)
		}
		if !supportedSteps[step.Type] {
			return fmt.Errorf("host %s key %s: unsupported preprocessing %s", h.Name, it.Key, step.Type)
		}
		if step.Type == "CHECK_NOT_SUPPORTED" {
			if len(step.Params) > 2 {
				return fmt.Errorf("key %s: unsupported-value scope required", it.Key)
			}
			scope := "-1"
			if len(step.Params) > 0 {
				scope = step.Params[0]
			}
			if scope != "-1" && scope != "0" && scope != "1" {
				return fmt.Errorf("key %s: invalid unsupported-value scope", it.Key)
			}
			if scope != "-1" && len(step.Params) != 2 {
				return fmt.Errorf("key %s: unsupported-value pattern required", it.Key)
			}
		}
	}
	if it.Discovery != nil {
		if _, _, err := config.DiscoveryLifetimes(it); err != nil {
			return fmt.Errorf("key %s: %w", it.Key, err)
		}
		if err := validateOverrides(&h, it.Discovery.Overrides); err != nil {
			return fmt.Errorf("key %s: %w", it.Key, err)
		}
		for macro := range it.Discovery.MacroPaths {
			if !strings.HasPrefix(macro, "{#") || !strings.HasSuffix(macro, "}") {
				return fmt.Errorf("invalid LLD macro %s", macro)
			}
		}
		dummy := map[string]string{}
		if it.Discovery.Filter != nil {
			for _, c := range it.Discovery.Filter.Conditions {
				dummy[c.Macro] = ""
			}
			if _, e := discoveryFilter(&h, it.Discovery.Filter, dummy); e != nil {
				return fmt.Errorf("host %s LLD %s filter: %w", h.Name, it.Key, e)
			}
		}
		for _, prototype := range it.Discovery.Hosts {
			var cacheKey hostProtoValidationKey
			var cacheable bool
			if protoCache != nil {
				cacheKey, cacheable = makeHostProtoValidationKey(prototype, h.RegularExpressions)
				if cacheable && protoCache[cacheKey] {
					continue
				}
			}
			catalog := config.Config{Templates: prototype.Templates, Macros: prototype.Macros, Timezone: prototype.Timezone, TLS: prototype.TLS, RegularExpressions: h.RegularExpressions}
			expanded, err := catalog.ExpandHost(prototype.Host)
			if err != nil {
				return err
			}
			if err = catalog.PrepareHostPrototypes(&expanded); err != nil {
				return err
			}
			for _, template := range prototype.Templates {
				var discItems []config.Item
				for _, item := range template.Items {
					if item.Discovery != nil {
						discItems = append(discItems, item)
					} else if err := validateItemWithCache(expanded, item, protoCache); err != nil {
						return fmt.Errorf("host prototype %s template %s: %w", prototype.Host.Name, template.Name, err)
					}
				}
				if len(discItems) > 0 {
					probe := expanded
					probe.Items = discItems
					if err := catalog.PrepareHostPrototypes(&probe); err != nil {
						return err
					}
					for _, item := range probe.Items {
						if err := validateItemWithCache(probe, item, protoCache); err != nil {
							return fmt.Errorf("host prototype %s template %s: %w", prototype.Host.Name, template.Name, err)
						}
					}
				}
			}
			for _, item := range expanded.Items {
				if err := validateItemWithCache(expanded, item, protoCache); err != nil {
					return err
				}
			}
			if cacheable {
				protoCache[cacheKey] = true
			}
		}
		for _, proto := range it.Discovery.Prototypes {
			if e := validateItemWithCache(h, proto, protoCache); e != nil {
				return e
			}
		}
	}
	return nil
}
