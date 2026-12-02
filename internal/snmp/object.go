package snmp

import (
	"context"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

const (
	ifTable  = ".1.3.6.1.2.1.2.2.1"
	ifXTable = ".1.3.6.1.2.1.31.1.1.1"
	ipTable  = ".1.3.6.1.2.1.4.20.1"
)

type DeviceObservation struct {
	IP, Name, Description, ObjectID, Location string
	Uptime, InterfaceCount                    *float64
	Interfaces                                []DeviceInterface
	Addresses                                 []DeviceAddress
}

type DeviceInterface struct {
	Index                         int32
	Name, Alias, Description, MAC string
	AdminStatus, OperStatus, Type int32
	Fields                        map[string]float64
}

type DeviceAddress struct {
	Index     int32
	IP        string
	PrefixLen int
}

// CollectDevice reads standard MIB inventory through the configured endpoint.
// A successful scalar read can refresh the device even if an optional table is unavailable.
func CollectDevice(ctx context.Context, iface config.SNMPInterface, maxBytes int) *DeviceObservation {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	x, err := Client(ctx, iface, "3s")
	if err != nil {
		return nil
	}
	if x.Connect() != nil || x.Conn == nil {
		x.Close()
		return nil
	}
	defer x.Close()
	defer watchSession(x)()
	peer, _, err := net.SplitHostPort(x.Conn.RemoteAddr().String())
	ip, parseErr := netip.ParseAddr(peer)
	if err != nil || parseErr != nil {
		return nil
	}
	oids := []string{".1.3.6.1.2.1.1.1.0", ".1.3.6.1.2.1.1.2.0", ".1.3.6.1.2.1.1.3.0", ".1.3.6.1.2.1.1.5.0", ".1.3.6.1.2.1.1.6.0", ".1.3.6.1.2.1.2.1.0"}
	values := make([]Result, len(oids))
	if config.Active(iface.Combined) {
		getMany(x, oids, values, 0)
	} else {
		for i := range oids {
			getMany(x, oids[i:i+1], values[i:i+1], 0)
			if !values[i].Reachable {
				return nil
			}
		}
	}
	var reachable, hasValue bool
	for _, v := range values {
		reachable = reachable || v.Reachable
		hasValue = hasValue || v.Err == nil
	}
	if !reachable {
		return nil
	}
	d := &DeviceObservation{
		IP: ip.Unmap().WithZone("").String(), Name: values[3].Value, Description: values[0].Value,
		ObjectID: strings.TrimPrefix(values[1].Value, "."), Location: values[4].Value,
	}
	if ticks, err := strconv.ParseUint(values[2].Value, 10, 32); err == nil {
		seconds := float64(ticks / 100)
		d.Uptime = &seconds
	}
	if count, err := strconv.ParseUint(values[5].Value, 10, 32); err == nil {
		number := float64(count)
		d.InterfaceCount = &number
	}
	remaining := min(maxBytes, 512<<10)
	bulk := config.Active(iface.Combined)
	readColumns := func(table string, first, last int) []gosnmp.SnmpPDU {
		if remaining <= 0 || ctx.Err() != nil || x.Conn == nil {
			return nil
		}
		start, end := table+"."+strconv.Itoa(first), table+"."+strconv.Itoa(last+1)
		rows, size, _ := collectWalk(x, table, start, end, remaining, bulk, inventoryPDUSize)
		remaining -= size
		return rows
	}
	base := readColumns(ifTable, 2, 8)
	extended := append(readColumns(ifXTable, 1, 1), readColumns(ifXTable, 15, 15)...)
	extended = append(extended, readColumns(ifXTable, 18, 18)...)
	d.Interfaces = deviceInterfaces(base, extended)
	if len(d.Interfaces) > 0 {
		d.Addresses = deviceAddresses(readColumns(ipTable, 2, 3))
	}
	if !hasValue && len(d.Interfaces) == 0 {
		return nil
	}
	return d
}

func inventoryPDUSize(p gosnmp.SnmpPDU) (int, error) {
	size := len(p.Name) + 32
	switch v := p.Value.(type) {
	case string:
		size += len(v)
	case []byte:
		size += len(v)
	}
	return size, nil
}

func deviceInterfaces(base, extended []gosnmp.SnmpPDU) []DeviceInterface {
	rows := map[int32]*DeviceInterface{}
	for _, table := range []struct {
		root string
		pdus []gosnmp.SnmpPDU
	}{
		{ifTable, base}, {ifXTable, extended},
	} {
		for _, p := range table.pdus {
			column, suffix, ok := strings.Cut(strings.TrimPrefix(p.Name, table.root+"."), ".")
			index, err := strconv.ParseInt(suffix, 10, 32)
			if !ok || err != nil || index <= 0 {
				continue
			}
			id := int32(index)
			row := rows[id]
			if row == nil {
				row = &DeviceInterface{Index: id, Fields: map[string]float64{}}
				rows[id] = row
			}
			if table.root == ifXTable {
				switch column {
				case "1":
					row.Name, _ = PlainValue(p)
				case "15":
					addInterfaceNumber(row, "ifHighSpeed", p)
				case "18":
					row.Alias, _ = PlainValue(p)
				}
				continue
			}
			switch column {
			case "2":
				row.Description, _ = PlainValue(p)
			case "3":
				row.Type = addInterfaceNumber(row, "ifType", p)
			case "4":
				addInterfaceNumber(row, "ifMtu", p)
			case "5":
				addInterfaceNumber(row, "ifSpeed", p)
			case "6":
				if raw, ok := p.Value.([]byte); ok && len(raw) > 0 {
					row.MAC = net.HardwareAddr(raw).String()
				}
			case "7":
				row.AdminStatus = addInterfaceNumber(row, "ifAdminStatus", p)
			case "8":
				row.OperStatus = addInterfaceNumber(row, "ifOperStatus", p)
			}
		}
	}
	var result []DeviceInterface
	for _, row := range rows {
		if row.Name == "" {
			row.Name = row.Description
		}
		if row.Name != "" {
			result = append(result, *row)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Index < result[j].Index })
	return result
}

func addInterfaceNumber(row *DeviceInterface, name string, p gosnmp.SnmpPDU) int32 {
	value, err := PlainValue(p)
	n, parseErr := strconv.ParseUint(value, 10, 32)
	if err != nil || parseErr != nil {
		return 0
	}
	row.Fields[name] = float64(n)
	return int32(n)
}

func deviceAddresses(pdus []gosnmp.SnmpPDU) []DeviceAddress {
	indexes, prefixes := map[string]int32{}, map[string]int{}
	for _, p := range pdus {
		column, address, ok := strings.Cut(strings.TrimPrefix(p.Name, ipTable+"."), ".")
		if !ok || net.ParseIP(address).To4() == nil {
			continue
		}
		value, err := PlainValue(p)
		if err != nil {
			continue
		}
		switch column {
		case "2":
			if index, err := strconv.ParseInt(value, 10, 32); err == nil && index > 0 {
				indexes[address] = int32(index)
			}
		case "3":
			if mask := net.ParseIP(value).To4(); mask != nil {
				prefixes[address], _ = net.IPMask(mask).Size()
			}
		}
	}
	var out []DeviceAddress
	for address, index := range indexes {
		out = append(out, DeviceAddress{Index: index, IP: address, PrefixLen: prefixes[address]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}
