package assessment

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"zabbix-proxy/internal/engine"

	"zabbix-proxy/internal/config"
)

type FieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}
type Change struct {
	Ref    string        `json:"ref"`
	Kind   string        `json:"kind"`
	Host   string        `json:"host"`
	Object string        `json:"object"`
	Action string        `json:"action"`
	Fields []FieldChange `json:"fields,omitempty"`
}
type Preview struct {
	NoChanges        bool                     `json:"no_changes,omitempty"`
	TemplateChanges  []Change                 `json:"template_changes,omitempty"`
	DatawayChange    *DatawayChange           `json:"dataway_change,omitempty"`
	CanHotReload     bool                     `json:"can_hot_reload"`
	Error            string                   `json:"error,omitempty"`
	SourcesChanged   bool                     `json:"sources_changed"`
	Report           Report                   `json:"report"`
	Baseline         string                   `json:"baseline"`
	Revision         int64                    `json:"active_revision"`
	PlanHash         string                   `json:"plan_hash"`
	Changes          []Change                 `json:"changes"`
	RestartRequired  []string                 `json:"restart_required"`
	DynamicReset     int                      `json:"discovered_objects_reset"`
	DynamicRetained  int                      `json:"discovered_objects_retained"`
	DiscoveryChanges []config.DiscoveryChange `json:"discovery_changes,omitempty"`
}

type DatawayChange struct {
	Before   config.Dataway `json:"before"`
	After    config.Dataway `json:"after"`
	Retarget bool           `json:"retarget"`
}

func Runtime(c *config.Config) map[string]any {
	return map[string]any{"console": c.Console, "reload_mode": c.ReloadMode, "listen": c.Listen, "admin": c.Admin, "state_dir": c.StateDir, "max_pending": c.MaxPending, "max_frame": c.MaxFrame, "workers": c.Workers, "tls": c.TLS, "snmp_traps": c.SNMPTraps}
}
func RestartFields(current, next *config.Config) []string {
	if current == nil || next == nil {
		return nil
	}
	a, b := Runtime(current), Runtime(next)
	var fields []string
	for k, v := range a {
		if Hash(v) != Hash(b[k]) {
			fields = append(fields, k)
		}
	}
	sort.Strings(fields)
	return fields
}

type objectKey struct{ kind, host, key string }

type comparableObject struct {
	key   objectKey
	value any
}

type diffField struct {
	index     int
	name      string
	omitEmpty bool
}

var diffTypeFields sync.Map

func jsonFields(t reflect.Type) []diffField {
	if cached, ok := diffTypeFields.Load(t); ok {
		return cached.([]diffField)
	}
	fields := make([]diffField, 0, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, flags, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields = append(fields, diffField{i, name, strings.Contains(flags, "omitempty")})
	}
	diffTypeFields.Store(t, fields)
	return fields
}

func (f diffField) value(v reflect.Value) reflect.Value {
	value := v.Field(f.index)
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
		if value.IsNil() {
			return reflect.Value{}
		}
		if f.omitEmpty && (value.Kind() == reflect.Slice || value.Kind() == reflect.Map) && value.Len() == 0 {
			return reflect.Value{}
		}
	default:
		if f.omitEmpty && value.IsZero() {
			return reflect.Value{}
		}
	}
	return value
}

func diffValue(v reflect.Value) any {
	if v.IsValid() {
		return v.Interface()
	}
	return nil
}

func equivalentFields(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	switch a.Kind() {
	case reflect.Pointer, reflect.Interface:
		return equivalentFields(a.Elem(), b.Elem())
	case reflect.Struct:
		for _, field := range jsonFields(a.Type()) {
			if !equivalentFields(field.value(a), field.value(b)) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !equivalentFields(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a.Interface(), b.Interface())
	}
}

func (old comparableObject) changedFields(next comparableObject) []FieldChange {
	if reflect.DeepEqual(old.value, next.value) {
		return nil
	}
	a, b := reflect.ValueOf(old.value).Elem(), reflect.ValueOf(next.value).Elem()
	var changes []FieldChange
	for _, f := range jsonFields(a.Type()) {
		switch f.name {
		case "id", "original_key", "discovery_seen", "discovery_parent", "discovery_key", "discovery_macros",
			"discovery_prototype", "auto_id", "manual_enabled", "declared_macro_keys", "discovery_definition",
			"discovery_identity", "state_identity", "api_selection_name":
			continue
		case "api_source_id":
			if old.key.kind == "host" {
				continue
			}
		}
		before, after := f.value(a), f.value(b)
		if !equivalentFields(before, after) {
			changes = append(changes, FieldChange{f.name, SafeValue(f.name, diffValue(before)), SafeValue(f.name, diffValue(after))})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Field < changes[j].Field })
	return changes
}

func Diff(current, next *config.Snapshot) []Change {
	return diff(current, next, newPreviewRedactor(current, next, nil))
}

func diff(current, next *config.Snapshot, redact *previewRedactor) []Change {
	var out []Change
	add := func(old, next comparableObject, action string) {
		v := next
		if action == "remove" {
			v = old
		}
		var fields []FieldChange
		if action == "update" {
			fields = old.changedFields(next)
			if len(fields) == 0 {
				return
			}
		} else if v.key.kind == "correlation" {
			rule := v.value.(*config.Correlation)
			for _, f := range []FieldChange{{Field: "filter", After: rule.Filter}, {Field: "operations", After: rule.Operations}, {Field: "status", After: rule.Status}} {
				if action == "remove" {
					f.Before, f.After = f.After, nil
				}
				fields = append(fields, f)
			}
		}
		kind, host, key := v.key.kind, v.key.host, v.key.key
		change := Change{Ref: Hash([]string{kind, host, key})[:24], Kind: kind, Host: host, Object: SafeKey(key), Action: action, Fields: fields}
		redact.change(&change, old.key, next.key)
		out = append(out, change)
	}
	diffService := func(name string, oldVal, nextVal any, oldPresent, nextPresent bool) {
		k := objectKey{"service", "", name}
		switch {
		case oldPresent && nextPresent:
			add(comparableObject{k, oldVal}, comparableObject{k, nextVal}, "update")
		case oldPresent:
			add(comparableObject{k, oldVal}, comparableObject{}, "remove")
		case nextPresent:
			add(comparableObject{}, comparableObject{k, nextVal}, "add")
		}
	}
	var oldCorrs, nextCorrs []config.Correlation
	var oldHosts, nextHosts []config.Host
	if current != nil {
		oldCorrs, oldHosts = current.Correlations, current.Hosts
	}
	if next != nil {
		nextCorrs, nextHosts = next.Correlations, next.Hosts
	}
	if len(oldCorrs) > 0 || len(nextCorrs) > 0 {
		oldMap := make(map[string]*config.Correlation, len(oldCorrs))
		for i := range oldCorrs {
			oldMap[oldCorrs[i].Name] = &oldCorrs[i]
		}
		nextMap := make(map[string]*config.Correlation, len(nextCorrs))
		for i := range nextCorrs {
			nextMap[nextCorrs[i].Name] = &nextCorrs[i]
		}
		for name, oldRule := range oldMap {
			k := objectKey{"correlation", "", name}
			if nextRule, ok := nextMap[name]; ok {
				add(comparableObject{k, oldRule}, comparableObject{k, nextRule}, "update")
			} else {
				add(comparableObject{k, oldRule}, comparableObject{}, "remove")
			}
		}
		for name, nextRule := range nextMap {
			if _, ok := oldMap[name]; !ok {
				add(comparableObject{}, comparableObject{objectKey{"correlation", "", name}, nextRule}, "add")
			}
		}
	}
	diffService("host_objects", func() any {
		if current != nil {
			return current.HostObjects
		}
		return nil
	}(), func() any {
		if next != nil {
			return next.HostObjects
		}
		return nil
	}(), current != nil && current.HostObjects != nil, next != nil && next.HostObjects != nil)
	diffService("snmp_objects", func() any {
		if current != nil {
			return current.SNMPObjects
		}
		return nil
	}(), func() any {
		if next != nil {
			return next.SNMPObjects
		}
		return nil
	}(), current != nil && current.SNMPObjects != nil, next != nil && next.SNMPObjects != nil)

	hostMetaObj := func(h *config.Host) comparableObject {
		metadata := *h
		metadata.Items, metadata.Triggers = nil, nil
		metadata.DiscoveryDefinition = nil
		return comparableObject{objectKey{"host", h.Name, h.Name}, &metadata}
	}
	itemKey := func(it *config.Item) string {
		if it.OriginalKey != "" {
			return it.OriginalKey
		}
		return it.Key
	}
	type itemID struct {
		indexKey string
		id       int64
	}
	itemIdentity := func(it *config.Item) (itemID, string) {
		key := itemKey(it)
		if it.ID != 0 {
			return itemID{id: it.ID}, key
		}
		return itemID{indexKey: key}, key
	}
	emitHostAll := func(h *config.Host, action string) {
		obj := hostMetaObj(h)
		if action == "remove" {
			add(obj, comparableObject{}, "remove")
		} else {
			add(comparableObject{}, obj, "add")
		}
		for i := range h.Items {
			it := &h.Items[i]
			if it.HostObjectItem {
				continue
			}
			co := comparableObject{objectKey{"item", h.Name, itemKey(it)}, it}
			if action == "remove" {
				add(co, comparableObject{}, "remove")
			} else {
				add(comparableObject{}, co, "add")
			}
		}
		for i := range h.Triggers {
			tr := &h.Triggers[i]
			co := comparableObject{objectKey{"trigger", h.Name, tr.ID}, tr}
			if action == "remove" {
				add(co, comparableObject{}, "remove")
			} else {
				add(comparableObject{}, co, "add")
			}
		}
	}
	diffHostPair := func(oldH, nextH *config.Host) {
		if !equalHostDiffMetadata(oldH, nextH) {
			add(hostMetaObj(oldH), hostMetaObj(nextH), "update")
		}
		// Positional fast path for items (skipping HostObjectItem), fused into one pass.
		aligned := true
		outStart := len(out)
		oi, ni := 0, 0
		for {
			for oi < len(oldH.Items) && oldH.Items[oi].HostObjectItem {
				oi++
			}
			for ni < len(nextH.Items) && nextH.Items[ni].HostObjectItem {
				ni++
			}
			if oi == len(oldH.Items) || ni == len(nextH.Items) {
				if oi != len(oldH.Items) || ni != len(nextH.Items) {
					aligned = false
				}
				break
			}
			oldIt, nextIt := &oldH.Items[oi], &nextH.Items[ni]
			oid, _ := itemIdentity(oldIt)
			nid, _ := itemIdentity(nextIt)
			if oid != nid {
				aligned = false
				break
			}
			if !equalItemDiff(oldIt, nextIt) {
				add(
					comparableObject{objectKey{"item", oldH.Name, itemKey(oldIt)}, oldIt},
					comparableObject{objectKey{"item", nextH.Name, itemKey(nextIt)}, nextIt},
					"update",
				)
			}
			oi++
			ni++
		}
		if !aligned {
			out = out[:outStart]
			oldMap := make(map[itemID]*config.Item, len(oldH.Items))
			for i := range oldH.Items {
				it := &oldH.Items[i]
				if it.HostObjectItem {
					continue
				}
				id, _ := itemIdentity(it)
				oldMap[id] = it
			}
			nextMap := make(map[itemID]*config.Item, len(nextH.Items))
			for i := range nextH.Items {
				it := &nextH.Items[i]
				if it.HostObjectItem {
					continue
				}
				id, _ := itemIdentity(it)
				nextMap[id] = it
			}
			for id, oldIt := range oldMap {
				oldCO := comparableObject{objectKey{"item", oldH.Name, itemKey(oldIt)}, oldIt}
				if nextIt, ok := nextMap[id]; ok {
					if !equalItemDiff(oldIt, nextIt) {
						add(oldCO, comparableObject{objectKey{"item", nextH.Name, itemKey(nextIt)}, nextIt}, "update")
					}
				} else {
					add(oldCO, comparableObject{}, "remove")
				}
			}
			for id, nextIt := range nextMap {
				if _, ok := oldMap[id]; !ok {
					add(comparableObject{}, comparableObject{objectKey{"item", nextH.Name, itemKey(nextIt)}, nextIt}, "add")
				}
			}
		}
		// Positional fast path for triggers, fused into one pass.
		trAligned := len(oldH.Triggers) == len(nextH.Triggers)
		trOutStart := len(out)
		if trAligned {
			for i := range oldH.Triggers {
				oldTr, nextTr := &oldH.Triggers[i], &nextH.Triggers[i]
				if oldTr.ID != nextTr.ID {
					trAligned = false
					break
				}
				if !equalTriggerDiff(oldTr, nextTr) {
					add(
						comparableObject{objectKey{"trigger", oldH.Name, oldTr.ID}, oldTr},
						comparableObject{objectKey{"trigger", nextH.Name, nextTr.ID}, nextTr},
						"update",
					)
				}
			}
		}
		if !trAligned {
			out = out[:trOutStart]
			oldTrMap := make(map[string]*config.Trigger, len(oldH.Triggers))
			for i := range oldH.Triggers {
				oldTrMap[oldH.Triggers[i].ID] = &oldH.Triggers[i]
			}
			nextTrMap := make(map[string]*config.Trigger, len(nextH.Triggers))
			for i := range nextH.Triggers {
				nextTrMap[nextH.Triggers[i].ID] = &nextH.Triggers[i]
			}
			for id, oldTr := range oldTrMap {
				oldCO := comparableObject{objectKey{"trigger", oldH.Name, id}, oldTr}
				if nextTr, ok := nextTrMap[id]; ok {
					if !equalTriggerDiff(oldTr, nextTr) {
						add(oldCO, comparableObject{objectKey{"trigger", nextH.Name, id}, nextTr}, "update")
					}
				} else {
					add(oldCO, comparableObject{}, "remove")
				}
			}
			for id, nextTr := range nextTrMap {
				if _, ok := oldTrMap[id]; !ok {
					add(comparableObject{}, comparableObject{objectKey{"trigger", nextH.Name, id}, nextTr}, "add")
				}
			}
		}
	}

	hostsAligned := len(oldHosts) == len(nextHosts)
	if hostsAligned {
		for i := range oldHosts {
			if config.HostIdentity(oldHosts[i]) != config.HostIdentity(nextHosts[i]) {
				hostsAligned = false
				break
			}
		}
	}
	if hostsAligned {
		for i := range oldHosts {
			diffHostPair(&oldHosts[i], &nextHosts[i])
		}
	} else {
		oldByID := make(map[string]*config.Host, len(oldHosts))
		for i := range oldHosts {
			oldByID[config.HostIdentity(oldHosts[i])] = &oldHosts[i]
		}
		nextByID := make(map[string]*config.Host, len(nextHosts))
		for i := range nextHosts {
			nextByID[config.HostIdentity(nextHosts[i])] = &nextHosts[i]
		}
		for id, oldH := range oldByID {
			if nextH, ok := nextByID[id]; ok {
				diffHostPair(oldH, nextH)
			} else {
				emitHostAll(oldH, "remove")
			}
		}
		for id, nextH := range nextByID {
			if _, ok := oldByID[id]; !ok {
				emitHostAll(nextH, "add")
			}
		}
	}
	for _, name := range []string{"agent_availability", "snmp_availability"} {
		beforePolicy, afterPolicy := config.AgentAvailability{}, config.AgentAvailability{}
		if current != nil {
			beforePolicy = current.AgentAvailability
			if name == "snmp_availability" {
				beforePolicy = current.SNMPAvailability
			}
		}
		if next != nil {
			afterPolicy = next.AgentAvailability
			if name == "snmp_availability" {
				afterPolicy = next.SNMPAvailability
			}
		}
		bp, br, bu, _ := beforePolicy.Durations()
		ap, ar, au, _ := afterPolicy.Durations()
		policyChange := Change{Ref: Hash([]string{"service", "", name})[:24], Kind: "service", Object: name, Action: "update"}
		for _, field := range []struct {
			name          string
			before, after int64
		}{{"unreachable_period", bp, ap}, {"unreachable_delay", br, ar}, {"unavailable_delay", bu, au}} {
			if field.before != field.after {
				policyChange.Fields = append(policyChange.Fields, FieldChange{field.name, fmt.Sprintf("%ds", field.before), fmt.Sprintf("%ds", field.after)})
			}
		}
		if len(policyChange.Fields) > 0 {
			redact.change(&policyChange, objectKey{}, objectKey{})
			out = append(out, policyChange)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		left, right := a.Kind+a.Host+a.Object+a.Action, b.Kind+b.Host+b.Object+b.Action
		if left == right {
			return a.Ref < b.Ref
		}
		return left < right
	})
	return out
}

func diffBoolPtrEq(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func diffIntPtrEq(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func diffStrSliceEq(a, b []string, omitEmpty bool) bool {
	if len(a) != len(b) {
		return false
	}
	if !omitEmpty && (a == nil) != (b == nil) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func diffStrMapEq(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func diffIntMapEq(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func diffTagsEq(a, b config.Tags) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || !diffStrSliceEq(v, bv, false) {
			return false
		}
	}
	return true
}

func equalHostDiffMetadata(a, b *config.Host) bool {
	if a.PreviousName != b.PreviousName || a.SourceID != b.SourceID ||
		a.DiscoveryOwner != b.DiscoveryOwner || a.DiscoveryDisabled != b.DiscoveryDisabled ||
		a.InventoryMode != b.InventoryMode || a.Timezone != b.Timezone ||
		a.SemanticsVersion != b.SemanticsVersion || a.Name != b.Name || a.VisibleName != b.VisibleName ||
		a.Address != b.Address || a.TLSConnect != b.TLSConnect || a.Transport != b.Transport ||
		a.PSKIdentity != b.PSKIdentity || a.PSKFile != b.PSKFile || a.Issuer != b.Issuer || a.Subject != b.Subject {
		return false
	}
	if !diffBoolPtrEq(a.Enabled, b.Enabled) ||
		!diffIntMapEq(a.MacroPriority, b.MacroPriority) ||
		!diffStrMapEq(a.Inventory, b.Inventory) ||
		!diffStrSliceEq(a.Groups, b.Groups, true) ||
		!diffStrSliceEq(a.TLSAccept, b.TLSAccept, true) ||
		!diffStrSliceEq(a.Allowed, b.Allowed, false) ||
		!diffStrMapEq(a.Macros, b.Macros) ||
		!diffTagsEq(a.Tags, b.Tags) ||
		!diffStrSliceEq(a.Templates, b.Templates, true) {
		return false
	}
	if len(a.AgentInterfaces) != len(b.AgentInterfaces) {
		return false
	}
	for i := range a.AgentInterfaces {
		x, y := &a.AgentInterfaces[i], &b.AgentInterfaces[i]
		if x.ID != y.ID || x.Address != y.Address || x.IP != y.IP || x.DNS != y.DNS ||
			!diffBoolPtrEq(x.UseIP, y.UseIP) || !diffBoolPtrEq(x.Main, y.Main) {
			return false
		}
	}
	if len(a.SNMPInterfaces) != len(b.SNMPInterfaces) {
		return false
	}
	for i := range a.SNMPInterfaces {
		x, y := &a.SNMPInterfaces[i], &b.SNMPInterfaces[i]
		if x.ID != y.ID || x.Address != y.Address || x.IP != y.IP || x.DNS != y.DNS ||
			x.Version != y.Version || x.Community != y.Community || x.CommunityFile != y.CommunityFile ||
			x.SecurityName != y.SecurityName || x.SecurityLevel != y.SecurityLevel ||
			x.AuthProtocol != y.AuthProtocol || x.AuthPassphrase != y.AuthPassphrase ||
			x.AuthPassphraseFile != y.AuthPassphraseFile || x.PrivProtocol != y.PrivProtocol ||
			x.PrivPassphrase != y.PrivPassphrase || x.PrivPassphraseFile != y.PrivPassphraseFile ||
			x.ContextName != y.ContextName || x.MaxRepetitions != y.MaxRepetitions ||
			x.Transport != y.Transport ||
			!diffBoolPtrEq(x.UseIP, y.UseIP) || !diffBoolPtrEq(x.Main, y.Main) ||
			!diffBoolPtrEq(x.Combined, y.Combined) || !diffIntPtrEq(x.Retries, y.Retries) ||
			!diffStrSliceEq(x.TrapSources, y.TrapSources, true) {
			return false
		}
	}
	if !diffRegexMapEq(a.RegularExpressions, b.RegularExpressions) {
		return false
	}
	return true
}

func diffRegexMapEq(a, b map[string][]config.RegularExpression) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || (av == nil) != (bv == nil) || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if av[i].Expression != bv[i].Expression || av[i].Type != bv[i].Type ||
				av[i].Delimiter != bv[i].Delimiter || !diffBoolPtrEq(av[i].CaseSensitive, bv[i].CaseSensitive) {
				return false
			}
		}
	}
	return true
}

func equalItemDiff(a, b *config.Item) bool {
	return equalItemDiffWithoutDiscovery(a, b) && equalDiscoveryDiff(a.Discovery, b.Discovery, 0)
}

func equalDiscoveryFilterDiff(a, b *config.DiscoveryFilter) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.EvalType != b.EvalType || a.Formula != b.Formula || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for i := range a.Conditions {
		if a.Conditions[i] != b.Conditions[i] {
			return false
		}
	}
	return true
}

func equalDiscoveryOverrideDiff(a, b *config.DiscoveryOverride) bool {
	if a.Name != b.Name || a.Step != b.Step || a.Stop != b.Stop || !equalDiscoveryFilterDiff(a.Filter, b.Filter) {
		return false
	}
	if (a.Operations == nil) != (b.Operations == nil) || len(a.Operations) != len(b.Operations) {
		return false
	}
	for i := range a.Operations {
		x, y := &a.Operations[i], &b.Operations[i]
		if x.Object != y.Object || x.Operator != y.Operator || x.Value != y.Value {
			return false
		}
		if (x.Status == nil) != (y.Status == nil) || (x.Status != nil && x.Status.Value != y.Status.Value) ||
			(x.Discover == nil) != (y.Discover == nil) || (x.Discover != nil && x.Discover.Value != y.Discover.Value) ||
			(x.Period == nil) != (y.Period == nil) || (x.Period != nil && x.Period.Value != y.Period.Value) ||
			(x.History == nil) != (y.History == nil) || (x.History != nil && x.History.Value != y.History.Value) ||
			(x.Severity == nil) != (y.Severity == nil) || (x.Severity != nil && x.Severity.Value != y.Severity.Value) ||
			(x.Trends == nil) != (y.Trends == nil) || (x.Trends != nil && x.Trends.Value != y.Trends.Value) ||
			(x.Inventory == nil) != (y.Inventory == nil) || (x.Inventory != nil && x.Inventory.Mode != y.Inventory.Mode) {
			return false
		}
		if len(x.Tags) != len(y.Tags) {
			return false
		}
		for j := range x.Tags {
			if x.Tags[j] != y.Tags[j] {
				return false
			}
		}
		if len(x.Templates) != len(y.Templates) {
			return false
		}
		for j := range x.Templates {
			if x.Templates[j] != y.Templates[j] {
				return false
			}
		}
	}
	return true
}

func equalItemNestedDiff(a, b *config.Item, depth int) bool {
	if a.ID != b.ID || a.OriginalKey != b.OriginalKey || a.DiscoveryKey != b.DiscoveryKey ||
		a.DiscoveryParent != b.DiscoveryParent || a.DiscoverySeen != b.DiscoverySeen ||
		!diffBoolPtrEq(a.ManualEnabled, b.ManualEnabled) || !diffStrMapEq(a.DiscoveryMacros, b.DiscoveryMacros) {
		return false
	}
	if !equalItemDiffWithoutDiscovery(a, b) {
		return false
	}
	return equalDiscoveryDiff(a.Discovery, b.Discovery, depth)
}

func equalItemDiffWithoutDiscovery(a, b *config.Item) bool {
	if a.PreviousKey != b.PreviousKey || a.InventoryLink != b.InventoryLink || a.Units != b.Units ||
		a.HostObjectItem != b.HostObjectItem || a.Source != b.Source || a.Service != b.Service ||
		a.LogTimeFormat != b.LogTimeFormat || a.SNMPOID != b.SNMPOID ||
		a.ICMPInterface != b.ICMPInterface || a.AgentInterface != b.AgentInterface ||
		a.SNMPInterface != b.SNMPInterface || a.SemanticsVersion != b.SemanticsVersion ||
		a.DiscoveryDisabled != b.DiscoveryDisabled || a.SourceID != b.SourceID ||
		a.APISourceID != b.APISourceID || a.Key != b.Key || a.Name != b.Name ||
		a.Mode != b.Mode || a.ValueType != b.ValueType || a.Delay != b.Delay ||
		a.Timeout != b.Timeout || a.History != b.History || a.Trends != b.Trends ||
		a.Master != b.Master || a.Measurement != b.Measurement || a.Formula != b.Formula ||
		a.Field != b.Field {
		return false
	}
	if !diffBoolPtrEq(a.Enabled, b.Enabled) || !diffBoolPtrEq(a.Discover, b.Discover) ||
		!diffTagsEq(a.Tags, b.Tags) {
		return false
	}
	if a.ValueMap != b.ValueMap {
		if a.ValueMap == nil || b.ValueMap == nil || a.ValueMap.Name != b.ValueMap.Name ||
			len(a.ValueMap.Mappings) != len(b.ValueMap.Mappings) ||
			(a.ValueMap.Mappings == nil) != (b.ValueMap.Mappings == nil) {
			return false
		}
		for i := range a.ValueMap.Mappings {
			if a.ValueMap.Mappings[i] != b.ValueMap.Mappings[i] {
				return false
			}
		}
	}
	if len(a.Preprocessing) != len(b.Preprocessing) {
		return false
	}
	for i := range a.Preprocessing {
		x, y := &a.Preprocessing[i], &b.Preprocessing[i]
		if x.Type != y.Type || x.OnFail != y.OnFail || x.ErrorValue != y.ErrorValue ||
			!diffStrSliceEq(x.Params, y.Params, false) {
			return false
		}
	}
	return true
}

func equalTriggerNestedDiff(a, b *config.Trigger) bool {
	if a.ID != b.ID || a.AutoID != b.AutoID || a.DiscoveryPrototype != b.DiscoveryPrototype ||
		a.DiscoveryParent != b.DiscoveryParent || !diffBoolPtrEq(a.ManualEnabled, b.ManualEnabled) {
		return false
	}
	return equalTriggerDiff(a, b)
}

func equalDiscoveryDiff(a, b *config.Discovery, depth int) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if depth > 8 {
		return equivalentFields(reflect.ValueOf(*a), reflect.ValueOf(*b))
	}
	if a.Lifetime != b.Lifetime || a.LifetimeType != b.LifetimeType ||
		a.EnabledLifetime != b.EnabledLifetime || a.EnabledLifetimeType != b.EnabledLifetimeType ||
		!diffStrMapEq(a.Context, b.Context) || !diffStrMapEq(a.MacroPaths, b.MacroPaths) ||
		!equalDiscoveryFilterDiff(a.Filter, b.Filter) {
		return false
	}
	if (a.Prototypes == nil) != (b.Prototypes == nil) || len(a.Prototypes) != len(b.Prototypes) {
		return false
	}
	for i := range a.Prototypes {
		if !equalItemNestedDiff(&a.Prototypes[i], &b.Prototypes[i], depth+1) {
			return false
		}
	}
	if len(a.Triggers) != len(b.Triggers) {
		return false
	}
	for i := range a.Triggers {
		if !equalTriggerNestedDiff(&a.Triggers[i], &b.Triggers[i]) {
			return false
		}
	}
	if len(a.Overrides) != len(b.Overrides) {
		return false
	}
	for i := range a.Overrides {
		if !equalDiscoveryOverrideDiff(&a.Overrides[i], &b.Overrides[i]) {
			return false
		}
	}
	if len(a.Hosts) != len(b.Hosts) {
		return false
	}
	if len(a.Hosts) > 0 {
		return equivalentFields(reflect.ValueOf(a.Hosts), reflect.ValueOf(b.Hosts))
	}
	return true
}

func equalTriggerDiff(a, b *config.Trigger) bool {
	if a.SourceID != b.SourceID || a.APISourceID != b.APISourceID ||
		a.CorrelationMode != b.CorrelationMode || a.CorrelationTag != b.CorrelationTag ||
		a.ManualClose != b.ManualClose || a.EventMode != b.EventMode ||
		a.DiscoveryDisabled != b.DiscoveryDisabled || a.RecoveryMode != b.RecoveryMode ||
		a.Name != b.Name || a.EventName != b.EventName ||
		a.Expression != b.Expression || a.Recovery != b.Recovery || a.Severity != b.Severity {
		return false
	}
	return diffBoolPtrEq(a.Discover, b.Discover) && diffBoolPtrEq(a.Enabled, b.Enabled) &&
		diffTagsEq(a.Tags, b.Tags) && diffStrSliceEq(a.Dependencies, b.Dependencies, true)
}
func BuildPreview(candidate *Candidate, current *config.Snapshot, boot *config.Config, baseline string) Preview {
	p := Preview{Report: candidate.Report, Baseline: baseline, Changes: []Change{}, RestartRequired: RestartFields(boot, candidate.Local)}
	if current != nil {
		p.SourcesChanged = Hash(current.Sources) != Hash(candidate.Report.Sources)
		p.Revision = current.Revision
	}
	if candidate.Error() == nil {
		p.CanHotReload = current != nil && len(p.RestartRequired) == 0
		next, impact, err := candidate.project(current)
		redact := newPreviewRedactor(current, next, candidate.Merged)
		if err != nil {
			d := config.Diagnostic{Severity: "error", Code: "projected_graph_invalid", Message: err.Error(), Action: "Correct the discovery/static object conflict or linked dependencies, then regenerate the preview."}
			var conflict *config.ProjectionConflict
			if errors.As(err, &conflict) {
				d.Code = "discovery_collision"
				d.Host = conflict.Host
				d.Object = conflict.Key
			}
			p.Report.Status = "blocked"
			p.Report.GraphValidation = "failed"
			p.Report.Diagnostics = append(append([]config.Diagnostic(nil), p.Report.Diagnostics...), d)
			redactReport(&p.Report, candidate.Merged)
			p.CanHotReload = false
			newPreviewRedactor(current, candidate.Snapshot, candidate.Merged).review(&p)
			return p
		}
		p.DynamicReset = impact.Reset
		p.DynamicRetained = impact.Retained
		for _, change := range impact.Rules {
			change.Rule = SafeKey(change.Rule)
			p.DiscoveryChanges = append(p.DiscoveryChanges, change)
		}
		p.Changes = diff(current, next, redact)
		if boot != nil {
			before := boot.Dataway
			if current != nil && current.Dataway != nil {
				before = *current.Dataway
			}
			after := candidate.Local.Dataway
			if before != after {
				p.DatawayChange = &DatawayChange{Before: before, After: after, Retarget: before.URL != after.URL || before.TokenFile != after.TokenFile}
				change := Change{Ref: Hash([]string{"service", "", "dataway"})[:24], Kind: "service", Object: "dataway", Action: "update"}
				for _, field := range []struct {
					name          string
					before, after any
				}{{"url", before.URL, after.URL}, {"token_file", before.TokenFile, after.TokenFile}, {"batch", before.Batch, after.Batch}} {
					if Hash(field.before) != Hash(field.after) {
						change.Fields = append(change.Fields, FieldChange{field.name, field.before, field.after})
					}
				}
				redact.change(&change, objectKey{}, objectKey{})
				p.Changes = append(p.Changes, change)
			}
		}
		if len(p.RestartRequired) > 0 {
			before, after := Runtime(boot), Runtime(candidate.Local)
			ch := Change{Ref: Hash([]string{"service", "", "runtime"})[:24], Kind: "service", Object: "runtime", Action: "update"}
			for _, field := range p.RestartRequired {
				ch.Fields = append(ch.Fields, FieldChange{Field: field, Before: SafeValue(field, before[field]), After: SafeValue(field, after[field])})
			}
			redact.change(&ch, objectKey{}, objectKey{})
			p.Changes = append(p.Changes, ch)
		}

		p.PlanHash = Hash(struct {
			Candidate string
			Revision  int64
			Baseline  string
		}{candidate.Report.CandidateHash, p.Revision, baseline})
		redact.review(&p)
	} else {
		newPreviewRedactor(current, candidate.Snapshot, candidate.Merged).review(&p)
	}
	return p
}

func (candidate *Candidate) project(current *config.Snapshot) (*config.Snapshot, config.ProjectionImpact, error) {
	if p := candidate.projection; p != nil && p.Snapshot != nil {
		if current == nil && p.Current == nil || current != nil && p.Current != nil &&
			current.Revision == p.Revision && current.Hash == p.Hash &&
			(current == p.Current || p.Revision != 0 && p.Hash != "") {
			return p.Snapshot, p.Impact, nil
		}
	}
	next, impact, err := config.ProjectConfiguration(current, candidate.Snapshot)
	if err == nil {
		err = engine.Validate(next)
	}
	return next, impact, err
}

func (p Preview) ValidationError() error {
	if p.Report.Status == "blocked" {
		return fmt.Errorf("preview blocked by %d diagnostic(s)", len(p.Report.Diagnostics))
	}
	return nil
}
