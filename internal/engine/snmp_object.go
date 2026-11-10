package engine

import (
	"encoding/json"
	"sort"
	"strconv"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
)

func SNMPObject(host config.Host, namespace string, d *snmp.DeviceObservation, now time.Time) (store.Output, error) {
	id := namespace + ":" + d.IP
	name := namespace + "_" + d.IP
	tags := host.Tags.PointTags()
	for _, key := range []string{"device_meta", "interfaces", "uptime", "ifNumber", "device_hostname", "snmp_host", "snmp_device"} {
		delete(tags, key)
	}
	if d.Name != "" {
		name += "_" + d.Name
		tags["device_hostname"], tags["snmp_host"] = d.Name, d.Name
	}
	tags["name"], tags["ip"], tags["host"] = name, d.IP, d.IP
	tags["device_namespace"], tags["zabbix_host"] = namespace, host.Name
	if tags["device_type"] == "" {
		tags["device_type"] = "other"
	}
	idTags := []string{"device_namespace:" + namespace, "snmp_device:" + d.IP}
	metaTags := append([]string(nil), idTags...)
	for key, value := range tags {
		if key != "device_namespace" && key != "snmp_device" {
			metaTags = append(metaTags, key+":"+value)
		}
	}
	sort.Strings(metaTags)
	device := map[string]any{
		"id": id, "id_tags": idTags, "tags": metaTags, "ip_address": d.IP, "status": 1, "type": tags["device_type"],
	}
	for key, value := range map[string]string{
		"name": d.Name, "description": d.Description, "sys_object_id": d.ObjectID, "location": d.Location,
		"vendor": tags["device_vendor"], "profile": tags["snmp_profile"],
	} {
		if value != "" {
			device[key] = value
		}
	}
	fields := point.NewTags(tags)
	if d.Uptime != nil {
		device["uptime"] = *d.Uptime
		fields = fields.Add("uptime", *d.Uptime)
	}
	if d.InterfaceCount != nil {
		fields = fields.Add("ifNumber", *d.InterfaceCount)
	}
	meta := map[string]any{
		"namespace": namespace, "subnet": "", "collect_timestamp": now.Unix(), "devices": []any{device},
	}
	interfaces := make([]map[string]any, 0, len(d.Interfaces))
	metadata := make([]map[string]any, 0, len(d.Interfaces))
	known := make(map[int32]bool, len(d.Interfaces))
	for _, iface := range d.Interfaces {
		known[iface.Index] = true
		interfaces = append(interfaces, map[string]any{
			"interface": iface.Name, "interface_index": strconv.FormatInt(int64(iface.Index), 10),
			"interface_alias": iface.Alias, "fields": iface.Fields,
		})
		entry := map[string]any{
			"device_id": id, "id_tags": []string{"interface:" + iface.Name}, "index": iface.Index, "name": iface.Name,
		}
		for key, value := range map[string]string{"alias": iface.Alias, "description": iface.Description, "mac_address": iface.MAC} {
			if value != "" {
				entry[key] = value
			}
		}
		if iface.Type != 0 {
			entry["type"] = iface.Type
			entry["is_physical"] = iface.Type == 6 || iface.Type == 62 || iface.Type == 69 || iface.Type == 117
		}
		if iface.AdminStatus != 0 {
			entry["admin_status"] = iface.AdminStatus
		}
		if iface.OperStatus != 0 {
			entry["oper_status"] = iface.OperStatus
		}
		metadata = append(metadata, entry)
	}
	if len(metadata) != 0 {
		meta["interfaces"] = metadata
	}
	var addresses []map[string]any
	for _, address := range d.Addresses {
		if known[address.Index] {
			entry := map[string]any{"interface_id": id + ":" + strconv.FormatInt(int64(address.Index), 10), "ip_address": address.IP}
			if address.PrefixLen != 0 {
				entry["prefixlen"] = address.PrefixLen
			}
			addresses = append(addresses, entry)
		}
	}
	if len(addresses) != 0 {
		meta["ip_addresses"] = addresses
	}
	deviceMeta, err := json.Marshal(meta)
	if err != nil {
		return store.Output{}, err
	}
	interfaceJSON, err := json.Marshal(interfaces)
	if err != nil {
		return store.Output{}, err
	}
	fields = fields.Add("device_meta", string(deviceMeta)).Add("interfaces", string(interfaceJSON))
	out, err := encode("object", "snmp_object", fields, now.UnixNano())
	out.Stream = "snmp:" + id
	return out, err
}
