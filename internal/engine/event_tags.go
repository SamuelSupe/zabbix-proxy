package engine

import (
	"context"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func (e *Engine) eventValues(ctx context.Context, s *config.Snapshot, h *config.Host, tp *triggerPlan, in *store.Input, r *store.Result, evaluate func(string, []string) val) (map[string]string, error) {
	values := map[string]string{"{HOST.HOST}": h.Name, "{TRIGGER.ID}": tp.trigger.ID}
	inventories := map[string]map[string]string{}

	for i, reference := range tp.eventRefs {
		owner, _, ok := strings.Cut(strings.TrimPrefix(reference, "/"), "/")
		if !ok {
			continue
		}
		if owner == "" {
			owner = h.Name
		}
		visible := owner
		if i < len(tp.eventVisible) {
			visible = tp.eventVisible[i]
		}
		hostValues := map[string]string{"HOST.HOST": owner, "HOST.NAME": visible}
		if i < len(tp.eventInterfaces) {
			a := tp.eventInterfaces[i]
			hostValues["HOST.CONN"], hostValues["HOST.PORT"] = a.Connection, a.Port
			hostValues["HOST.IP"], hostValues["HOST.DNS"] = a.IP, a.DNS
		}
		for name, value := range hostValues {
			values[fmt.Sprintf("{%s%d}", name, i+1)] = value
			if i == 0 {
				values["{"+name+"}"] = value
			}
		}
		if i >= len(tp.eventItems) {
			continue
		}
		if tp.needsInventory {
			refHost := ctx.Value(executionPlanKey{}).(*executionPlan).lookup.hosts[owner]
			inventory, cached := inventories[owner]
			if !cached {
				var err error
				inventory, err = e.hostInventory(ctx, s, refHost, r)
				if err != nil {
					return nil, err
				}
				// Native history synchronization exposes the current formatted value
				// to event macros before the database inventory column truncates it.
				if refHost.InventoryMode == "AUTOMATIC" {
					for _, item := range refHost.Items {
						if item.InventoryLink == "" || item.ValueType == "log" {
							continue
						}
						for _, sample := range r.History {
							if sample.ItemID != item.ID {
								continue
							}
							raw := sample.Value
							if n := strings.IndexByte(raw, 0); n >= 0 {
								raw = raw[:n]
							}
							value, err := formatItemValue(item, inventoryBuffer(raw), refHost.Timezone)
							if err != nil {
								return nil, err
							}
							value = inventoryBuffer(value)
							if n := strings.IndexByte(value, 0); n >= 0 {
								value = value[:n]
							}
							inventory[item.InventoryLink] = value
						}
					}
				}
				inventories[owner] = inventory
			}
			for _, field := range config.InventoryFields {
				value := inventory[field.Key]
				if refHost.InventoryMode == "DISABLED" || refHost.InventoryMode == "" {
					value = "*UNKNOWN*"
				}
				values[fmt.Sprintf("{%s%d}", field.Macro, i+1)] = value
				if i == 0 {
					values["{"+field.Macro+"}"] = value
				}
			}
		}
		item := &tp.eventItems[i]
		zone, _ := config.LoadLocation(h.Timezone)
		if zone == nil {
			zone = time.UTC
		}
		put := func(name, value string) {
			values[fmt.Sprintf("{%s%d}", name, i+1)] = value
			if i == 0 {
				values["{"+name+"}"] = value
			}
		}
		current, hasCurrent, err := e.eventSample(ctx, item.ID, in, r, false)
		if err != nil {
			return nil, err
		}
		for _, prefix := range []string{"ITEM.VALUE", "ITEM.LASTVALUE"} {
			for _, suffix := range []string{"", ".TIMESTAMP", ".DATE", ".TIME"} {
				put(prefix+suffix, "*UNKNOWN*")
			}
			sample, found := current, hasCurrent
			if prefix == "ITEM.LASTVALUE" {
				sample, found, err = e.eventSample(ctx, item.ID, in, r, true)
				if err != nil {
					return nil, err
				}
			}
			if !found {
				put(prefix, "*UNKNOWN*")
				continue
			}
			put(prefix, sample.Value)
			stamp := time.Unix(sample.Clock, 0).In(zone)
			put(prefix+".TIMESTAMP", strconv.FormatInt(sample.Clock, 10))
			put(prefix+".DATE", stamp.Format("2006.01.02"))
			put(prefix+".TIME", stamp.Format("15:04:05"))
		}
		for _, name := range []string{"ITEM.LOG.SOURCE", "ITEM.LOG.EVENTID", "ITEM.LOG.NSEVERITY", "ITEM.LOG.SEVERITY", "ITEM.LOG.TIMESTAMP", "ITEM.LOG.DATE", "ITEM.LOG.TIME"} {
			put(name, "*UNKNOWN*")
		}
		if item.ValueType == "log" && hasCurrent && current.Log != nil {
			log := current.Log
			if strings.HasPrefix(item.Key, "eventlog[") {
				put("ITEM.LOG.SOURCE", log.Source)
				put("ITEM.LOG.EVENTID", strconv.FormatInt(log.EventID, 10))
				put("ITEM.LOG.NSEVERITY", strconv.Itoa(log.Severity))
				severity := map[int]string{0: "Unknown", 1: "Information", 2: "Warning", 4: "Error", 7: "Failure Audit", 8: "Success Audit", 9: "Critical", 10: "Verbose"}[log.Severity]
				if severity == "" {
					severity = "unknown"
				}
				put("ITEM.LOG.SEVERITY", severity)
			}
			stamp := time.Unix(log.Timestamp, 0).In(zone)
			put("ITEM.LOG.TIMESTAMP", strconv.FormatInt(log.Timestamp, 10))
			put("ITEM.LOG.DATE", stamp.Format("2006.01.02"))
			put("ITEM.LOG.TIME", stamp.Format("15:04:05"))
		}

	}
	for i := len(tp.eventRefs) + 1; i <= 9; i++ {
		values[fmt.Sprintf("{HOST.CONN%d}", i)] = "*UNKNOWN*"
		if h.SemanticsVersion == "6.0" {
			for _, name := range []string{"HOST.IP", "HOST.DNS", "HOST.PORT"} {
				values[fmt.Sprintf("{%s%d}", name, i)] = "*UNKNOWN*"
			}
		}
	}
	for i, call := range tp.functionSlots {
		v := call.evalWithRegex(evaluate, h.RegularExpressions)
		if first, _ := ctx.Value(evaluationReadErrorKey{}).(*error); first != nil && *first != nil {
			return nil, *first
		}
		text := "*UNKNOWN*"
		if v.known && !v.vector {
			text = valueString(v)
		}
		values[fmt.Sprintf("{FUNCTION.VALUE%d}", i+1)] = text
		if i == 0 {
			values["{FUNCTION.VALUE}"] = text
		}
	}
	return values, nil
}
func (e *Engine) eventTags(h *config.Host, tp *triggerPlan, values map[string]string) config.Tags {
	tags := config.Tags{}

	keyValues := map[string]string{}
	tagValues := map[string]string{}
	for token, v := range values {
		if !strings.HasPrefix(token, "{FUNCTION.") {
			tagValues[token] = v
			if token != "{TRIGGER.ID}" {
				keyValues[token] = v
			}
		}
	}
	// Native 7.x event names preserve out-of-range IP/DNS/PORT tokens, while
	// event tag names and values resolve those indexed tokens as Unknown.
	for i := len(tp.eventRefs) + 1; i <= 9; i++ {
		for _, name := range []string{"HOST.IP", "HOST.DNS", "HOST.PORT"} {
			token := fmt.Sprintf("{%s%d}", name, i)
			tagValues[token] = "*UNKNOWN*"
			keyValues[token] = "*UNKNOWN*"
		}
	}
	// Leave room in even a single retained fault for its title, identity and recovery.
	const tagBudget = maxFaultBytes / 2
	used := 0
	for _, name := range tp.tagNames {
		key := expandEventField(name, keyValues, h, 255)
		if key == "" {
			continue
		}
		for _, value := range tp.tags[name] {
			text := expandEventField(value, tagValues, h, 255)
			if tags.Has(key, text) {
				continue
			}
			if len(tags[key]) == 0 {
				used += jsonSize(key, tagBudget-used) + 8
			}
			used += jsonSize(text, tagBudget-used) + 8
			if used > tagBudget {
				e.warnRetention(tp.trigger.ID, "event tag byte limit reached", used)
				return tags
			}
			tags.Add(key, text)
		}
	}
	return tags
}

func tagsIntersect(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func (e *Engine) eventSample(ctx context.Context, item int64, in *store.Input, r *store.Result, latest bool) (store.Sample, bool, error) {
	until, ns := in.Value.Clock, in.Value.NS
	if latest {
		until = math.MaxInt64
		ns = 999999999
	}
	history, err := e.readHistory(ctx, item, 0, until, ns, 1)
	if err != nil {
		return store.Sample{}, false, err
	}
	var sample store.Sample
	found := len(history) > 0
	if found {
		sample = history[0]
	}
	for _, v := range r.History {
		if v.ItemID == item && (v.Clock < until || v.Clock == until && v.NS <= ns) && (!found || v.Clock > sample.Clock || v.Clock == sample.Clock && v.NS >= sample.NS) {
			sample = v
			found = true
		}
	}
	return sample, found, nil
}

type eventInterface struct{ Connection, Port, IP, DNS string }

func eventEndpoint(h config.Host, item config.Item) eventInterface {
	a, _ := config.AgentForItem(h, item)
	if item.Mode == "icmp" {
		a, _ = config.ICMPEndpoint(h, item)
	}
	address, ip, dns := a.Address, a.IP, a.DNS
	if item.Mode == "snmp" || item.Mode == "snmptrap" || address == "" {
		if a, err := config.SNMPForItem(h, item); err == nil {
			address, ip, dns = a.Address, a.IP, a.DNS
		}
	}
	name, port, err := net.SplitHostPort(address)
	if err != nil || name == "" || port == "" {
		return eventInterface{"*UNKNOWN*", "*UNKNOWN*", "*UNKNOWN*", "*UNKNOWN*"}
	}
	// Legacy snapshots lack separate IP/DNS metadata. Infer only the selected
	// address, never the unconfigured alternative or a resolved network value.
	if ip == "" && dns == "" {
		if net.ParseIP(name) != nil {
			ip = name
		} else {
			dns = name
		}
	}
	return eventInterface{name, port, ip, dns}
}
