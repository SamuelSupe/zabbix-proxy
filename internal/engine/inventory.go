package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func inventoryKey(s *config.Snapshot, h *config.Host, field string) string {
	return store.InventoryStateKey(config.HostIdentity(*h), field, s.InventoryEpochs[h.Name][field])
}

func (e *Engine) updateInventory(s *config.Snapshot, h *config.Host, item config.Item, value string, r *store.Result) error {
	if h.InventoryMode != "AUTOMATIC" || item.InventoryLink == "" || item.ValueType == "log" {
		return nil
	}
	if n := strings.IndexByte(value, 0); n >= 0 {
		value = value[:n]
	}
	value = inventoryBuffer(value)
	value, err := formatItemValue(item, value, h.Timezone)
	if err != nil {
		return err
	}
	// Zabbix first copies the processed value into its fixed UTF-8 buffer.
	value = inventoryBuffer(value)
	for _, field := range config.InventoryFields {
		if field.Key != item.InventoryLink {
			continue
		}
		if n := strings.IndexByte(value, 0); n >= 0 {
			value = value[:n]
		}
		runes := []rune(value)
		if len(runes) > field.Limit {
			value = string(runes[:field.Limit])
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		r.State[inventoryKey(s, h, field.Key)] = string(encoded)
		return nil
	}
	return fmt.Errorf("unknown compiled inventory field %q", item.InventoryLink)
}

func inventoryBuffer(value string) string {
	if len(value) > 65535 {
		value = value[:65535]
		for i, r := range value {
			if r == utf8.RuneError {
				if _, size := utf8.DecodeRuneInString(value[i:]); size == 1 {
					return value[:i]
				}
			}
		}
	}
	return value
}

func (e *Engine) hostInventory(ctx context.Context, s *config.Snapshot, h *config.Host, r *store.Result) (map[string]string, error) {
	out := map[string]string{}
	if h.InventoryMode == "DISABLED" || h.InventoryMode == "" {
		return out, nil
	}
	keys := make([]string, len(config.InventoryFields))
	for i, field := range config.InventoryFields {
		keys[i] = inventoryKey(s, h, field.Key)
	}
	values, err := e.stateValues(ctx, keys, r.State)
	if err != nil {
		return nil, err
	}
	for i, field := range config.InventoryFields {
		stored := values[i]
		value := h.Inventory[field.Key]
		if stored != "" {
			if err := json.Unmarshal([]byte(stored), &value); err != nil {
				return nil, fmt.Errorf("inventory %s/%s: %w", h.Name, field.Key, err)
			}
		}
		out[field.Key] = value
	}
	return out, nil
}
