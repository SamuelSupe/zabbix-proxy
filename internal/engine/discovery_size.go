package engine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"zabbix-proxy/internal/config"
)

type lldSizeField struct {
	index, keyBytes int
	optional        bool
}

var (
	lldSizeFields sync.Map // reflect.Type -> []lldSizeField
	tagsType      = reflect.TypeFor[config.Tags]()
)

func getLLDSizeFields(t reflect.Type) []lldSizeField {
	if cached, ok := lldSizeFields.Load(t); ok {
		return cached.([]lldSizeField)
	}
	var fields []lldSizeField
	for i := range t.NumField() {
		field := t.Field(i)
		key, option, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || key == "-" {
			continue
		}
		if key == "" {
			key = field.Name
		}
		fields = append(fields, lldSizeField{i, len(key) + 3, option == "omitempty"})
	}
	cached, _ := lldSizeFields.LoadOrStore(t, fields)
	return cached.([]lldSizeField)
}

func lldWireSize(object any) (int, error) {
	switch v := object.(type) {
	case *config.Item:
		if v == nil {
			return 4, nil
		}
		return lldItemWireSize(v, maxPreprocessBytes)
	case config.Item:
		return lldItemWireSize(&v, maxPreprocessBytes)
	case *config.Trigger:
		if v == nil {
			return 4, nil
		}
		return lldTriggerWireSize(v, maxPreprocessBytes)
	case config.Trigger:
		return lldTriggerWireSize(&v, maxPreprocessBytes)
	case *config.Host:
		if v == nil {
			return 4, nil
		}
		return lldHostWireSize(v, maxPreprocessBytes)
	case config.Host:
		return lldHostWireSize(&v, maxPreprocessBytes)
	default:
		return lldValueSize(reflect.ValueOf(object), maxPreprocessBytes)
	}
}

func lldIntSize(v int64) int {
	var digits [20]byte
	return len(strconv.AppendInt(digits[:0], v, 10))
}

func lldBoolSize(v bool) int {
	if v {
		return 4
	}
	return 5
}

func lldAddField(size *int, keyBytes, valSize int) {
	if *size > 2 {
		*size++
	}
	*size += keyBytes + valSize
}

func lldAddOptStr(size *int, keyBytes int, v string, limit int) {
	if v == "" {
		return
	}
	lldAddField(size, keyBytes, jsonStringSize(v, limit-*size))
}

func lldAddReqStr(size *int, keyBytes int, v string, limit int) {
	lldAddField(size, keyBytes, jsonStringSize(v, limit-*size))
}

func lldAddOptBoolPtr(size *int, keyBytes int, p *bool) {
	if p == nil {
		return
	}
	lldAddField(size, keyBytes, lldBoolSize(*p))
}

func lldAddOptIntPtr(size *int, keyBytes int, p *int) {
	if p == nil {
		return
	}
	lldAddField(size, keyBytes, lldIntSize(int64(*p)))
}

func lldStringSliceSize(s []string, limit int) int {
	if s == nil {
		return 4
	}
	size := 2
	for i, item := range s {
		if i != 0 {
			size++
		}
		size += jsonStringSize(item, limit-size)
		if size > limit {
			return size
		}
	}
	return size
}

func lldStringMapSize(m map[string]string, limit int) int {
	if m == nil {
		return 4
	}
	size := 2
	first := true
	for k, v := range m {
		if !first {
			size++
		}
		first = false
		size += jsonStringSize(k, limit-size) + 1
		size += jsonStringSize(v, limit-size)
		if size > limit {
			return size
		}
	}
	return size
}

func lldIntMapSize(m map[string]int, limit int) int {
	if m == nil {
		return 4
	}
	size := 2
	first := true
	for k, v := range m {
		if !first {
			size++
		}
		first = false
		size += jsonStringSize(k, limit-size) + 1 + lldIntSize(int64(v))
		if size > limit {
			return size
		}
	}
	return size
}

func lldTagsSize(t config.Tags, limit int) (int, error) {
	if _, bad := t[""]; bad {
		return 0, fmt.Errorf("tag name must not be empty")
	}
	size := 2
	first := true
	for name, values := range t {
		if len(values) == 0 {
			continue
		}
		if !first {
			size++
		}
		first = false
		size += jsonStringSize(name, limit-size) + 1
		if len(values) == 1 {
			size += jsonStringSize(values[0], limit-size)
		} else {
			size += 2
			for i, val := range values {
				if i != 0 {
					size++
				}
				size += jsonStringSize(val, limit-size)
				if size > limit {
					return size, nil
				}
			}
		}
		if size > limit {
			return size, nil
		}
	}
	return size, nil
}

func lldStepSize(s *config.Step, limit int) int {
	size := 2
	lldAddReqStr(&size, len("type")+3, s.Type, limit)
	lldAddField(&size, len("parameters")+3, lldStringSliceSize(s.Params, limit-size))
	lldAddOptStr(&size, len("on_fail")+3, s.OnFail, limit)
	lldAddOptStr(&size, len("error_value")+3, s.ErrorValue, limit)
	return size
}

func lldValueMapSize(vm *config.ValueMap, limit int) int {
	size := 2
	lldAddReqStr(&size, len("name")+3, vm.Name, limit)
	ms := 4
	if vm.Mappings != nil {
		ms = 2
		for i := range vm.Mappings {
			if i != 0 {
				ms++
			}
			m := &vm.Mappings[i]
			e := 2
			lldAddOptStr(&e, len("type")+3, m.Type, limit-size-ms)
			lldAddOptStr(&e, len("value")+3, m.Value, limit-size-ms)
			lldAddReqStr(&e, len("newvalue")+3, m.NewValue, limit-size-ms)
			ms += e
			if size+ms > limit {
				break
			}
		}
	}
	lldAddField(&size, len("mappings")+3, ms)
	return size
}

func lldItemWireSize(it *config.Item, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	size := 2
	lldAddOptBoolPtr(&size, len("manual_enabled")+3, it.ManualEnabled)
	lldAddOptStr(&size, len("previous_key")+3, it.PreviousKey, limit)
	lldAddOptStr(&size, len("inventory_link")+3, it.InventoryLink, limit)
	lldAddOptStr(&size, len("units")+3, it.Units, limit)
	if it.ValueMap != nil {
		lldAddField(&size, len("value_map")+3, lldValueMapSize(it.ValueMap, limit-size))
	}
	if it.HostObjectItem {
		lldAddField(&size, len("host_object_item")+3, 4)
	}
	lldAddOptStr(&size, len("source")+3, it.Source, limit)
	lldAddOptStr(&size, len("service")+3, it.Service, limit)
	lldAddOptStr(&size, len("log_time_format")+3, it.LogTimeFormat, limit)
	lldAddOptStr(&size, len("snmp_oid")+3, it.SNMPOID, limit)
	lldAddOptStr(&size, len("icmp_interface")+3, it.ICMPInterface, limit)
	lldAddOptStr(&size, len("agent_interface")+3, it.AgentInterface, limit)
	lldAddOptStr(&size, len("snmp_interface")+3, it.SNMPInterface, limit)
	lldAddOptStr(&size, len("semantics_version")+3, it.SemanticsVersion, limit)
	lldAddOptStr(&size, len("discovery_key")+3, it.DiscoveryKey, limit)
	if len(it.DiscoveryMacros) > 0 {
		lldAddField(&size, len("discovery_macros")+3, lldStringMapSize(it.DiscoveryMacros, limit-size))
	}
	if it.DiscoveryParent != 0 {
		lldAddField(&size, len("discovery_parent")+3, lldIntSize(it.DiscoveryParent))
	}
	if it.DiscoverySeen != 0 {
		lldAddField(&size, len("discovery_seen")+3, lldIntSize(it.DiscoverySeen))
	}
	if it.DiscoveryDisabled {
		lldAddField(&size, len("discovery_disabled")+3, 4)
	}
	lldAddField(&size, len("id")+3, lldIntSize(it.ID))
	lldAddOptStr(&size, len("source_id")+3, it.SourceID, limit)
	lldAddOptStr(&size, len("api_source_id")+3, it.APISourceID, limit)
	lldAddReqStr(&size, len("key")+3, it.Key, limit)
	lldAddReqStr(&size, len("original_key")+3, it.OriginalKey, limit)
	lldAddReqStr(&size, len("name")+3, it.Name, limit)
	lldAddReqStr(&size, len("mode")+3, it.Mode, limit)
	lldAddReqStr(&size, len("value_type")+3, it.ValueType, limit)
	lldAddReqStr(&size, len("delay")+3, it.Delay, limit)
	lldAddReqStr(&size, len("timeout")+3, it.Timeout, limit)
	lldAddReqStr(&size, len("history")+3, it.History, limit)
	lldAddOptStr(&size, len("trends")+3, it.Trends, limit)
	lldAddOptBoolPtr(&size, len("enabled")+3, it.Enabled)
	lldAddOptBoolPtr(&size, len("discover")+3, it.Discover)
	lldAddOptStr(&size, len("master")+3, it.Master, limit)
	lldAddOptStr(&size, len("measurement")+3, it.Measurement, limit)
	lldAddOptStr(&size, len("formula")+3, it.Formula, limit)
	lldAddOptStr(&size, len("field")+3, it.Field, limit)
	if size > limit {
		return size, nil
	}
	if len(it.Tags) > 0 {
		tn, err := lldTagsSize(it.Tags, limit-size)
		if err != nil {
			return 0, err
		}
		lldAddField(&size, len("tags")+3, tn)
		if size > limit {
			return size, nil
		}
	}
	if len(it.Preprocessing) > 0 {
		ps := 2
		for i := range it.Preprocessing {
			if i != 0 {
				ps++
			}
			ps += lldStepSize(&it.Preprocessing[i], limit-size-ps)
			if size+ps > limit {
				return size + ps, nil
			}
		}
		lldAddField(&size, len("preprocessing")+3, ps)
	}
	if it.Discovery != nil {
		dn, err := lldDiscoveryWireSize(it.Discovery, limit-size)
		if err != nil {
			return 0, err
		}
		lldAddField(&size, len("discovery")+3, dn)
	}
	return size, nil
}

func lldTriggerWireSize(tr *config.Trigger, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	size := 2
	lldAddOptBoolPtr(&size, len("manual_enabled")+3, tr.ManualEnabled)
	lldAddOptStr(&size, len("source_id")+3, tr.SourceID, limit)
	lldAddOptStr(&size, len("api_source_id")+3, tr.APISourceID, limit)
	if tr.AutoID {
		lldAddField(&size, len("auto_id")+3, 4)
	}
	lldAddOptStr(&size, len("correlation_mode")+3, tr.CorrelationMode, limit)
	lldAddOptStr(&size, len("correlation_tag")+3, tr.CorrelationTag, limit)
	if tr.ManualClose {
		lldAddField(&size, len("manual_close")+3, 4)
	}
	if len(tr.Tags) > 0 {
		tn, err := lldTagsSize(tr.Tags, limit-size)
		if err != nil {
			return 0, err
		}
		lldAddField(&size, len("tags")+3, tn)
		if size > limit {
			return size, nil
		}
	}
	lldAddOptStr(&size, len("event_mode")+3, tr.EventMode, limit)
	lldAddOptStr(&size, len("discovery_prototype")+3, tr.DiscoveryPrototype, limit)
	if tr.DiscoveryParent != 0 {
		lldAddField(&size, len("discovery_parent")+3, lldIntSize(tr.DiscoveryParent))
	}
	if tr.DiscoveryDisabled {
		lldAddField(&size, len("discovery_disabled")+3, 4)
	}
	lldAddOptBoolPtr(&size, len("discover")+3, tr.Discover)
	lldAddOptBoolPtr(&size, len("enabled")+3, tr.Enabled)
	lldAddOptStr(&size, len("recovery_mode")+3, tr.RecoveryMode, limit)
	if len(tr.Dependencies) > 0 {
		lldAddField(&size, len("dependencies")+3, lldStringSliceSize(tr.Dependencies, limit-size))
	}
	lldAddReqStr(&size, len("id")+3, tr.ID, limit)
	lldAddReqStr(&size, len("name")+3, tr.Name, limit)
	lldAddOptStr(&size, len("event_name")+3, tr.EventName, limit)
	lldAddReqStr(&size, len("expression")+3, tr.Expression, limit)
	lldAddOptStr(&size, len("recovery_expression")+3, tr.Recovery, limit)
	lldAddField(&size, len("severity")+3, lldIntSize(int64(tr.Severity)))
	return size, nil
}

func lldDiscoveryFilterSize(f *config.DiscoveryFilter, limit int) int {
	size := 2
	lldAddOptStr(&size, len("evaltype")+3, f.EvalType, limit)
	lldAddOptStr(&size, len("formula")+3, f.Formula, limit)
	if len(f.Conditions) > 0 {
		cs := 2
		for i := range f.Conditions {
			if i != 0 {
				cs++
			}
			c := &f.Conditions[i]
			e := 2
			lldAddReqStr(&e, len("macro")+3, c.Macro, limit-size-cs)
			lldAddOptStr(&e, len("operator")+3, c.Operator, limit-size-cs)
			lldAddOptStr(&e, len("value")+3, c.Value, limit-size-cs)
			lldAddOptStr(&e, len("formulaid")+3, c.ID, limit-size-cs)
			cs += e
			if size+cs > limit {
				break
			}
		}
		lldAddField(&size, len("conditions")+3, cs)
	}
	return size
}

func lldDiscoveryWireSize(d *config.Discovery, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	size := 2
	if len(d.Context) > 0 {
		lldAddField(&size, len("lld_context")+3, lldStringMapSize(d.Context, limit-size))
	}
	if len(d.Hosts) > 0 {
		hs := 2
		for i := range d.Hosts {
			if i != 0 {
				hs++
			}
			n, err := lldHostPrototypeWireSize(&d.Hosts[i], limit-size-hs)
			if err != nil {
				return 0, err
			}
			hs += n
			if size+hs > limit {
				return size + hs, nil
			}
		}
		lldAddField(&size, len("host_prototypes")+3, hs)
	}
	if len(d.MacroPaths) > 0 {
		lldAddField(&size, len("macro_paths")+3, lldStringMapSize(d.MacroPaths, limit-size))
	}
	if d.Filter != nil {
		lldAddField(&size, len("filter")+3, lldDiscoveryFilterSize(d.Filter, limit-size))
	}
	if d.Prototypes == nil {
		lldAddField(&size, len("item_prototypes")+3, 4)
	} else {
		ps := 2
		for i := range d.Prototypes {
			if i != 0 {
				ps++
			}
			n, err := lldItemWireSize(&d.Prototypes[i], limit-size-ps)
			if err != nil {
				return 0, err
			}
			ps += n
			if size+ps > limit {
				return size + ps, nil
			}
		}
		lldAddField(&size, len("item_prototypes")+3, ps)
	}
	lldAddReqStr(&size, len("lifetime")+3, d.Lifetime, limit)
	lldAddOptStr(&size, len("lifetime_type")+3, d.LifetimeType, limit)
	lldAddOptStr(&size, len("enabled_lifetime")+3, d.EnabledLifetime, limit)
	lldAddOptStr(&size, len("enabled_lifetime_type")+3, d.EnabledLifetimeType, limit)
	if len(d.Triggers) > 0 {
		ts := 2
		for i := range d.Triggers {
			if i != 0 {
				ts++
			}
			n, err := lldTriggerWireSize(&d.Triggers[i], limit-size-ts)
			if err != nil {
				return 0, err
			}
			ts += n
			if size+ts > limit {
				return size + ts, nil
			}
		}
		lldAddField(&size, len("trigger_prototypes")+3, ts)
	}
	if len(d.Overrides) > 0 {
		n, err := lldValueSize(reflect.ValueOf(d.Overrides), limit-size)
		if err != nil {
			return 0, err
		}
		lldAddField(&size, len("overrides")+3, n)
	}
	return size, nil
}

func lldTemplateWireSize(t *config.Template, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	size := 2
	lldAddOptStr(&size, len("source_id")+3, t.SourceID, limit)
	if len(t.Tags) > 0 {
		tn, err := lldTagsSize(t.Tags, limit-size)
		if err != nil {
			return 0, err
		}
		lldAddField(&size, len("tags")+3, tn)
	}
	lldAddReqStr(&size, len("name")+3, t.Name, limit)
	if len(t.Templates) > 0 {
		lldAddField(&size, len("templates")+3, lldStringSliceSize(t.Templates, limit-size))
	}
	if len(t.Macros) > 0 {
		lldAddField(&size, len("macros")+3, lldStringMapSize(t.Macros, limit-size))
	}
	if t.Items == nil {
		lldAddField(&size, len("items")+3, 4)
	} else {
		is := 2
		for i := range t.Items {
			if i != 0 {
				is++
			}
			n, err := lldItemWireSize(&t.Items[i], limit-size-is)
			if err != nil {
				return 0, err
			}
			is += n
			if size+is > limit {
				return size + is, nil
			}
		}
		lldAddField(&size, len("items")+3, is)
	}
	if len(t.Triggers) > 0 {
		ts := 2
		for i := range t.Triggers {
			if i != 0 {
				ts++
			}
			n, err := lldTriggerWireSize(&t.Triggers[i], limit-size-ts)
			if err != nil {
				return 0, err
			}
			ts += n
			if size+ts > limit {
				return size + ts, nil
			}
		}
		lldAddField(&size, len("triggers")+3, ts)
	}
	return size, nil
}

func lldHostPrototypeWireSize(hp *config.HostPrototype, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	size := 2
	lldAddOptStr(&size, len("source_id")+3, hp.SourceID, limit)
	lldAddReqStr(&size, len("id")+3, hp.ID, limit)
	hn, err := lldHostWireSize(&hp.Host, limit-size)
	if err != nil {
		return 0, err
	}
	lldAddField(&size, len("configuration")+3, hn)
	lldAddField(&size, len("custom_interfaces")+3, lldBoolSize(hp.CustomInterfaces))
	lldAddOptBoolPtr(&size, len("discover")+3, hp.Discover)
	tlsSize := 2
	lldAddOptStr(&tlsSize, len("crl")+3, hp.TLS.CRL, limit-size)
	lldAddReqStr(&tlsSize, len("ca")+3, hp.TLS.CA, limit-size)
	lldAddReqStr(&tlsSize, len("cert")+3, hp.TLS.Cert, limit-size)
	lldAddReqStr(&tlsSize, len("key")+3, hp.TLS.Key, limit-size)
	lldAddField(&size, len("tls")+3, tlsSize)
	lldAddReqStr(&size, len("timezone")+3, hp.Timezone, limit)
	lldAddOptStr(&size, len("base")+3, hp.Base, limit)
	if size > limit {
		return size, nil
	}
	if len(hp.Templates) > 0 {
		ts := 2
		for i := range hp.Templates {
			if i != 0 {
				ts++
			}
			n, err := lldTemplateWireSize(&hp.Templates[i], limit-size-ts)
			if err != nil {
				return 0, err
			}
			ts += n
			if size+ts > limit {
				return size + ts, nil
			}
		}
		lldAddField(&size, len("template_catalog")+3, ts)
	}
	if len(hp.Macros) > 0 {
		lldAddField(&size, len("global_macros")+3, lldStringMapSize(hp.Macros, limit-size))
	}
	return size, nil
}

func lldHostWireSize(h *config.Host, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	size := 2
	lldAddOptStr(&size, len("api_source_id")+3, h.APISourceID, limit)
	lldAddOptStr(&size, len("api_selection_name")+3, h.APISelectionName, limit)
	lldAddOptStr(&size, len("previous_host")+3, h.PreviousName, limit)
	lldAddOptStr(&size, len("source_id")+3, h.SourceID, limit)
	lldAddOptStr(&size, len("state_identity")+3, h.StateIdentity, limit)
	lldAddOptStr(&size, len("discovery_identity")+3, h.DiscoveryIdentity, limit)
	if h.DiscoveryDefinition != nil {
		dn, err := lldHostWireSize(h.DiscoveryDefinition, limit-size)
		if err != nil {
			return 0, err
		}
		lldAddField(&size, len("discovery_definition")+3, dn)
		if size > limit {
			return size, nil
		}
	}
	if len(h.DeclaredMacroKeys) > 0 {
		lldAddField(&size, len("declared_macro_keys")+3, lldStringSliceSize(h.DeclaredMacroKeys, limit-size))
	}
	if len(h.MacroPriority) > 0 {
		lldAddField(&size, len("macro_priority")+3, lldIntMapSize(h.MacroPriority, limit-size))
	}
	if len(h.DiscoveryMacros) > 0 {
		lldAddField(&size, len("discovery_macros")+3, lldStringMapSize(h.DiscoveryMacros, limit-size))
	}
	lldAddOptStr(&size, len("discovery_owner")+3, h.DiscoveryOwner, limit)
	if h.DiscoveryParent != 0 {
		lldAddField(&size, len("discovery_parent")+3, lldIntSize(h.DiscoveryParent))
	}
	lldAddOptStr(&size, len("discovery_prototype")+3, h.DiscoveryPrototype, limit)
	if h.DiscoveryDisabled {
		lldAddField(&size, len("discovery_disabled")+3, 4)
	}
	lldAddOptStr(&size, len("inventory_mode")+3, h.InventoryMode, limit)
	if len(h.Inventory) > 0 {
		lldAddField(&size, len("inventory")+3, lldStringMapSize(h.Inventory, limit-size))
	}
	lldAddOptStr(&size, len("timezone")+3, h.Timezone, limit)
	if len(h.Groups) > 0 {
		lldAddField(&size, len("groups")+3, lldStringSliceSize(h.Groups, limit-size))
	}
	if len(h.AgentInterfaces) > 0 {
		as := 2
		for i := range h.AgentInterfaces {
			if i != 0 {
				as++
			}
			a := &h.AgentInterfaces[i]
			e := 2
			lldAddReqStr(&e, len("id")+3, a.ID, limit-size-as)
			lldAddOptBoolPtr(&e, len("main")+3, a.Main)
			lldAddReqStr(&e, len("address")+3, a.Address, limit-size-as)
			lldAddOptStr(&e, len("ip")+3, a.IP, limit-size-as)
			lldAddOptStr(&e, len("dns")+3, a.DNS, limit-size-as)
			lldAddOptBoolPtr(&e, len("use_ip")+3, a.UseIP)
			as += e
			if size+as > limit {
				return size + as, nil
			}
		}
		lldAddField(&size, len("agent_interfaces")+3, as)
	}
	if len(h.SNMPInterfaces) > 0 {
		ss := 2
		for i := range h.SNMPInterfaces {
			if i != 0 {
				ss++
			}
			s := &h.SNMPInterfaces[i]
			e := 2
			lldAddReqStr(&e, len("id")+3, s.ID, limit-size-ss)
			lldAddOptBoolPtr(&e, len("main")+3, s.Main)
			lldAddReqStr(&e, len("address")+3, s.Address, limit-size-ss)
			lldAddOptStr(&e, len("ip")+3, s.IP, limit-size-ss)
			lldAddOptStr(&e, len("dns")+3, s.DNS, limit-size-ss)
			lldAddOptBoolPtr(&e, len("use_ip")+3, s.UseIP)
			lldAddReqStr(&e, len("version")+3, s.Version, limit-size-ss)
			lldAddOptStr(&e, len("community")+3, s.Community, limit-size-ss)
			lldAddOptStr(&e, len("community_file")+3, s.CommunityFile, limit-size-ss)
			lldAddOptStr(&e, len("security_name")+3, s.SecurityName, limit-size-ss)
			lldAddOptStr(&e, len("security_level")+3, s.SecurityLevel, limit-size-ss)
			lldAddOptStr(&e, len("auth_protocol")+3, s.AuthProtocol, limit-size-ss)
			lldAddOptStr(&e, len("auth_passphrase")+3, s.AuthPassphrase, limit-size-ss)
			lldAddOptStr(&e, len("auth_passphrase_file")+3, s.AuthPassphraseFile, limit-size-ss)
			lldAddOptStr(&e, len("priv_protocol")+3, s.PrivProtocol, limit-size-ss)
			lldAddOptStr(&e, len("priv_passphrase")+3, s.PrivPassphrase, limit-size-ss)
			lldAddOptStr(&e, len("priv_passphrase_file")+3, s.PrivPassphraseFile, limit-size-ss)
			lldAddOptStr(&e, len("context_name")+3, s.ContextName, limit-size-ss)
			if s.MaxRepetitions != 0 {
				lldAddField(&e, len("max_repetitions")+3, lldIntSize(int64(s.MaxRepetitions)))
			}
			lldAddOptBoolPtr(&e, len("combined_requests")+3, s.Combined)
			lldAddOptIntPtr(&e, len("retries")+3, s.Retries)
			lldAddOptStr(&e, len("transport")+3, s.Transport, limit-size-ss)
			if len(s.TrapSources) > 0 {
				lldAddField(&e, len("trap_sources")+3, lldStringSliceSize(s.TrapSources, limit-size-ss))
			}
			ss += e
			if size+ss > limit {
				return size + ss, nil
			}
		}
		lldAddField(&size, len("snmp_interfaces")+3, ss)
	}
	lldAddOptStr(&size, len("semantics_version")+3, h.SemanticsVersion, limit)
	if len(h.RegularExpressions) > 0 {
		rs := 2
		first := true
		for k, list := range h.RegularExpressions {
			if !first {
				rs++
			}
			first = false
			rs += jsonStringSize(k, limit-size-rs) + 1
			if list == nil {
				rs += 4
			} else {
				ls := 2
				for i := range list {
					if i != 0 {
						ls++
					}
					re := &list[i]
					e := 2
					lldAddReqStr(&e, len("expression")+3, re.Expression, limit-size-rs-ls)
					lldAddField(&e, len("expression_type")+3, lldIntSize(int64(re.Type)))
					lldAddOptStr(&e, len("exp_delimiter")+3, re.Delimiter, limit-size-rs-ls)
					lldAddOptBoolPtr(&e, len("case_sensitive")+3, re.CaseSensitive)
					ls += e
					if size+rs+ls > limit {
						return size + rs + ls, nil
					}
				}
				rs += ls
			}
			if size+rs > limit {
				return size + rs, nil
			}
		}
		lldAddField(&size, len("regular_expressions")+3, rs)
	}
	lldAddReqStr(&size, len("host")+3, h.Name, limit)
	lldAddOptStr(&size, len("name")+3, h.VisibleName, limit)
	lldAddReqStr(&size, len("address")+3, h.Address, limit)
	lldAddOptBoolPtr(&size, len("enabled")+3, h.Enabled)
	lldAddOptStr(&size, len("tls_connect")+3, h.TLSConnect, limit)
	if len(h.TLSAccept) > 0 {
		lldAddField(&size, len("tls_accept")+3, lldStringSliceSize(h.TLSAccept, limit-size))
	}
	lldAddReqStr(&size, len("transport")+3, h.Transport, limit)
	lldAddField(&size, len("allowed_ips")+3, lldStringSliceSize(h.Allowed, limit-size))
	lldAddOptStr(&size, len("psk_identity")+3, h.PSKIdentity, limit)
	lldAddOptStr(&size, len("psk_file")+3, h.PSKFile, limit)
	lldAddOptStr(&size, len("issuer")+3, h.Issuer, limit)
	lldAddOptStr(&size, len("subject")+3, h.Subject, limit)
	if len(h.Macros) > 0 {
		lldAddField(&size, len("macros")+3, lldStringMapSize(h.Macros, limit-size))
	}
	if size > limit {
		return size, nil
	}
	if len(h.Tags) > 0 {
		tn, err := lldTagsSize(h.Tags, limit-size)
		if err != nil {
			return 0, err
		}
		lldAddField(&size, len("tags")+3, tn)
		if size > limit {
			return size, nil
		}
	}
	if len(h.Templates) > 0 {
		lldAddField(&size, len("templates")+3, lldStringSliceSize(h.Templates, limit-size))
	}
	if h.Items == nil {
		lldAddField(&size, len("items")+3, 4)
	} else {
		is := 2
		for i := range h.Items {
			if i != 0 {
				is++
			}
			n, err := lldItemWireSize(&h.Items[i], limit-size-is)
			if err != nil {
				return 0, err
			}
			is += n
			if size+is > limit {
				return size + is, nil
			}
		}
		lldAddField(&size, len("items")+3, is)
	}
	if len(h.Triggers) > 0 {
		ts := 2
		for i := range h.Triggers {
			if i != 0 {
				ts++
			}
			n, err := lldTriggerWireSize(&h.Triggers[i], limit-size-ts)
			if err != nil {
				return 0, err
			}
			ts += n
			if size+ts > limit {
				return size + ts, nil
			}
		}
		lldAddField(&size, len("triggers")+3, ts)
	}
	return size, nil
}

func lldValueSize(value reflect.Value, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	if !value.IsValid() {
		return 4, nil
	}
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return 4, nil
		}
		value = value.Elem()
	}
	if value.Type() == tagsType {
		return lldTagsSize(value.Interface().(config.Tags), limit)
	}
	switch value.Kind() {
	case reflect.String:
		return jsonStringSize(value.String(), limit), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var digits [20]byte
		return len(strconv.AppendInt(digits[:0], value.Int(), 10)), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var digits [20]byte
		return len(strconv.AppendUint(digits[:0], value.Uint(), 10)), nil
	case reflect.Bool:
		if value.Bool() {
			return 4, nil
		}
		return 5, nil
	case reflect.Struct:
		fields := getLLDSizeFields(value.Type())
		size := 2
		for _, field := range fields {
			fv := value.Field(field.index)
			if field.optional {
				switch fv.Kind() {
				case reflect.Map, reflect.Slice:
					if fv.Len() == 0 {
						continue
					}
				case reflect.Pointer, reflect.Interface:
					if fv.IsNil() {
						continue
					}
				default:
					if fv.IsZero() {
						continue
					}
				}
			}
			if size > 2 {
				size++
			}
			size += field.keyBytes
			n, err := lldValueSize(fv, limit-size)
			if err != nil {
				return 0, err
			}
			size += n
			if size > limit {
				return size, nil
			}
		}
		return size, nil
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice && value.IsNil() {
			return 4, nil
		}
		size := 2
		for i := range value.Len() {
			if i != 0 {
				size++
			}
			n, err := lldValueSize(value.Index(i), limit-size)
			if err != nil {
				return 0, err
			}
			size += n
			if size > limit {
				return size, nil
			}
		}
		return size, nil
	case reflect.Map:
		if value.IsNil() {
			return 4, nil
		}
		size := 2
		iter := value.MapRange()
		first := true
		for iter.Next() {
			if !first {
				size++
			}
			first = false
			k := iter.Key()
			if k.Kind() == reflect.String {
				size += jsonStringSize(k.String(), limit-size) + 1
			} else {
				kn, err := lldValueSize(k, limit-size)
				if err != nil {
					return 0, err
				}
				size += kn + 1
			}
			vn, err := lldValueSize(iter.Value(), limit-size)
			if err != nil {
				return 0, err
			}
			size += vn
			if size > limit {
				return size, nil
			}
		}
		return size, nil
	default:
		body, err := json.Marshal(value.Interface())
		if err != nil {
			return 0, err
		}
		return len(body), nil
	}
}
