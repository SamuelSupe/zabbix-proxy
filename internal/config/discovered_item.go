package config

// ItemPrototype returns the source declaration of a discovered instance. Older
// checkpoints without enough binding data remain intact until rediscovery.
func ItemPrototype(rule, item Item) *Item {
	if rule.Discovery == nil {
		return nil
	}
	for i := range rule.Discovery.Prototypes {
		p := &rule.Discovery.Prototypes[i]
		if item.SourceID != "" && item.SourceID == p.SourceID || item.SourceID == "" && (item.DiscoveryKey == p.Key || item.Key == p.Key) {
			return p
		}
	}
	return nil
}

func prototypeDefinition(rule, item Item) Item {
	if p := ItemPrototype(rule, item); p != nil {
		return *p
	}
	return item
}

func ItemPrototypeExists(rule, prototype Item) bool {
	return matchingItemPrototype(rule, prototype) != nil
}

func matchingItemPrototype(rule, prototype Item) *Item {
	if rule.Discovery == nil {
		return nil
	}
	for i := range rule.Discovery.Prototypes {
		next := &rule.Discovery.Prototypes[i]
		priorID := nativeObjectID(prototype.APISourceID, prototype.SourceID, "item-prototype")
		nextID := nativeObjectID(next.APISourceID, next.SourceID, "item-prototype")
		if priorID != "" && nextID != "" && priorID != nextID {
			continue
		}
		if prototype.SourceID != "" {
			if next.SourceID == prototype.SourceID {
				return next
			}
		} else if next.Key == prototype.Key {
			return next
		}
	}
	return nil
}

// RediscoveredEnabled preserves instance status. The prototype supplies the
// initial status, while rediscovery only reverses LLD's own lost-resource disable.
func RediscoveredEnabled(previous *bool, disabledByDiscovery bool) *bool {
	if disabledByDiscovery && !Active(previous) {
		enabled := true
		return &enabled
	}
	return previous
}

// DiscoveredItemIndex matches the original key pattern against the current row,
// so editing a UUID-backed prototype key keeps the instance's history identity.
func DiscoveredItemIndex(items []Item, fresh Item) (int, error) {
	for i, old := range items {
		if old.DiscoveryParent != fresh.DiscoveryParent {
			continue
		}
		if fresh.ID != 0 && fresh.ID == old.ID {
			return i, nil
		}
		if old.SourceID != fresh.SourceID || old.SourceID == "" && old.DiscoveryKey != "" && old.DiscoveryKey != fresh.DiscoveryKey {
			continue
		}
		if old.DiscoveryKey != "" {
			key, err := ExpandLLD(old.DiscoveryKey, fresh.DiscoveryMacros, false, old.SemanticsVersion)
			if err != nil {
				return -1, err
			}
			if key == old.Key {
				return i, nil
			}
		} else if old.Key == fresh.Key {
			return i, nil
		}
	}
	return -1, nil
}
