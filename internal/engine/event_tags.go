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

func (e *Engine) eventValues(ctx context.Context, s *config.Snapshot, h *config.Host, tp *triggerPlan, in *store.Input, r *store.Result, id string) (map[string]string, error) {
	values := map[string]string{"{HOST.HOST}": h.Name, "{TRIGGER.ID}": tp.trigger.ID}
	needsInventory := false
	needsFunctions := false
	for name, entries := range tp.tags {
		needsInventory = needsInventory || strings.Contains(name, "{INVENTORY.")
		for _, text := range entries {
			needsInventory = needsInventory || strings.Contains(text, "{INVENTORY.")
			needsFunctions = needsFunctions || strings.Contains(text, "{FUNCTION.")
		}
	}
	for _, part := range tp.eventName {
		needsFunctions = needsFunctions || strings.Contains(part.text, "{FUNCTION.")
	}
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
		for j := range s.Hosts {
			if !needsInventory {
				break
			}
			if s.Hosts[j].Name != owner {
				continue
			}
			inventory, cached := inventories[owner]
			if !cached {
				var err error
				inventory, err = e.hostInventory(ctx, s, &s.Hosts[j], r)
				if err != nil {
					return nil, err
				}
				// Native history synchronization exposes the current formatted value
				// to event macros before the database inventory column truncates it.
				if s.Hosts[j].InventoryMode == "AUTOMATIC" {
					for _, item := range s.Hosts[j].Items {
						if item.InventoryLink == "" {
							continue
						}
						for _, sample := range r.History {
							if sample.ItemID != item.ID {
								continue
							}
							value, err := formatItemValue(item, inventoryBuffer(sample.Value), s.Hosts[j].Timezone)
							if err != nil {
								return nil, err
							}
							inventory[item.InventoryLink] = inventoryBuffer(value)
						}
					}
				}
				inventories[owner] = inventory
			}
			for _, field := range config.InventoryFields {
				value := inventory[field.Key]
				if s.Hosts[j].InventoryMode == "DISABLED" || s.Hosts[j].InventoryMode == "" {
					value = "*UNKNOWN*"
				}
				values[fmt.Sprintf("{%s%d}", field.Macro, i+1)] = value
				if i == 0 {
					values["{"+field.Macro+"}"] = value
				}
			}
			break
		}
		item := &tp.eventItems[i]
		zone, _ := time.LoadLocation(h.Timezone)
		if zone == nil {
			zone = time.UTC
		}
		put := func(name, value string) {
			values[fmt.Sprintf("{%s%d}", name, i+1)] = value
			if i == 0 {
				values["{"+name+"}"] = value
			}
		}
		for _, prefix := range []string{"ITEM.VALUE", "ITEM.LASTVALUE"} {
			for _, suffix := range []string{"", ".TIMESTAMP", ".DATE", ".TIME"} {
				put(prefix+suffix, "*UNKNOWN*")
			}
			sample, found := e.eventSample(ctx, item.ID, in, r, prefix == "ITEM.LASTVALUE")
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
		sample, found := e.eventSample(ctx, item.ID, in, r, false)
		if item.ValueType == "log" && found && sample.Log != nil {
			log := sample.Log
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
	if !needsFunctions {
		return values, nil
	}
	for _, set := range []struct {
		prefix string
		tree   *expr
	}{{"FUNCTION.VALUE", tp.expression}, {"FUNCTION.RECOVERY.VALUE", tp.recovery}} {
		for i, call := range expressionFunctions(set.tree) {
			v := call.eval(func(fn string, args []string) val { return e.function(ctx, s, h, in, r, fn, args) })
			text := "*UNKNOWN*"
			if v.known && !v.vector {
				text = valueString(v)
			}
			values[fmt.Sprintf("{%s%d}", set.prefix, i+1)] = text
			if i == 0 {
				values["{"+set.prefix+"}"] = text
			}
		}
	}
	return values, nil
}
func (e *Engine) eventTags(s *config.Snapshot, h *config.Host, tp *triggerPlan, values map[string]string) (config.Tags, error) {
	tags := config.Tags{}
	sets := tp.tags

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
	for name, entries := range sets {
		for _, value := range entries {
			key, err := config.ExpandEventMacrosIn(name, keyValues, h.SemanticsVersion, h.Timezone)
			if err != nil {
				return nil, err
			}
			text, err := config.ExpandEventMacrosIn(value, tagValues, h.SemanticsVersion, h.Timezone)
			if err != nil {
				return nil, err
			}
			if len([]rune(key)) > 255 {
				key = string([]rune(key)[:255])
			}
			if len([]rune(text)) > 255 {
				text = string([]rune(text)[:255])
			}
			if key != "" {
				tags.Add(key, text)
			}
		}
	}
	return tags, nil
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

func (e *Engine) eventSample(ctx context.Context, item int64, in *store.Input, r *store.Result, latest bool) (store.Sample, bool) {
	until, ns := in.Value.Clock, in.Value.NS
	if latest {
		until = math.MaxInt64
		ns = 999999999
	}
	history, err := e.readHistory(ctx, item, 0, until, ns, 1)
	if err != nil {
		return store.Sample{}, false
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
	return sample, found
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
