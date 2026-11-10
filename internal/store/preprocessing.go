package store

import (
	"reflect"
	"zabbix-proxy/internal/config"
)

// Each immutable configuration carries cache generations, so A -> B -> A cannot
// revive A's old counter even when no value was collected under B. Queued old
// revisions retain their own generation; unrelated changes preserve the cache.
func (s *Store) preprocessingEpochs(next *config.Snapshot) error {
	old, err := s.snapshot(0)
	if err != nil && err != ErrEmpty {
		return err
	}
	previous := map[int64]config.Item{}
	if old != nil {
		for _, host := range old.Hosts {
			for _, item := range host.Items {
				previous[item.ID] = item
			}
		}
	}
	epochs := map[int64]int64{}
	for _, host := range next.Hosts {
		for _, item := range host.Items {
			epoch := next.Revision
			if before, ok := previous[item.ID]; ok && before.ValueType == item.ValueType && before.SemanticsVersion == item.SemanticsVersion {
				same := reflect.DeepEqual(before.Preprocessing, item.Preprocessing)
				// 6.0 retains the surviving prefix's cache when trailing steps are removed.
				shorter := item.SemanticsVersion == "6.0" && len(item.Preprocessing) < len(before.Preprocessing) && reflect.DeepEqual(before.Preprocessing[:len(item.Preprocessing)], item.Preprocessing)
				if same || shorter {
					epoch = old.PreprocessingEpochs[item.ID]
				}
			}
			epochs[item.ID] = epoch
		}
	}
	next.PreprocessingEpochs = epochs
	s.inventoryEpochs(next, old)
	s.snmpEpochs(next, old)
	previousHosts := map[string]config.Host{}
	if old != nil {
		for _, h := range old.Hosts {
			previousHosts[config.HostIdentity(h)] = h
		}
	}
	next.AgentAvailabilityEpochs = map[string]int64{}
	next.AgentInterfaceEpochs = map[string]map[string]int64{}
	for _, h := range next.Hosts {
		epochs := map[string]int64{}
		interfaces := h.AgentInterfaces
		if len(interfaces) == 0 {
			interfaces = []config.AgentInterface{{Address: h.Address}}
		}
		for _, a := range interfaces {
			epoch := next.Revision
			before, found := previousHosts[config.HostIdentity(h)]
			if found && config.HasPassiveInterfaceItems(before, a.ID) && config.HasPassiveInterfaceItems(h, a.ID) {
				prior, err := config.AgentForItem(before, config.Item{AgentInterface: a.ID})
				oldHost, newHost := before, h
				oldHost.Address, newHost.Address = prior.Address, a.Address
				if err == nil && passiveEndpoint(oldHost) == passiveEndpoint(newHost) {
					epoch = passiveEpoch(old, before, prior)
				}
			}
			epochs[a.ID] = epoch
		}
		next.AgentInterfaceEpochs[h.Name] = epochs
		main, _ := config.AgentForItem(h, config.Item{})
		next.AgentAvailabilityEpochs[h.Name] = epochs[main.ID]
	}
	return nil
}

func (s *Store) inventoryEpochs(next, old *config.Snapshot) {
	previous := map[string]config.Host{}
	if old != nil {
		for _, host := range old.Hosts {
			previous[config.HostIdentity(host)] = host
		}
	}
	next.InventoryEpochs = map[string]map[string]int64{}
	for _, host := range next.Hosts {
		if host.InventoryMode == "DISABLED" {
			continue
		}
		fields := map[string]int64{}
		before, found := previous[config.HostIdentity(host)]
		for _, field := range config.InventoryFields {
			epoch := next.Revision
			// Manual/automatic switches retain collected inventory. Re-enabling a
			// disabled inventory or changing a field starts a fresh generation.
			if found && before.InventoryMode != "DISABLED" && host.Inventory[field.Key] == before.Inventory[field.Key] {
				if n, ok := old.InventoryEpochs[before.Name][field.Key]; ok {
					epoch = n
				}
			}
			fields[field.Key] = epoch
		}
		next.InventoryEpochs[host.Name] = fields
	}
}
