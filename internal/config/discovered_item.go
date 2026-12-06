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

// itemPrototypeIndex indexes a discovery rule's item prototypes for O(1) lookup
// during configuration projection (avoiding O(N_discovered * P_prototypes) scans).
type itemPrototypeIndex struct {
	bySource map[string][]*Item
	byKey    map[string][]*Item
}

func indexItemPrototypes(rule Item) *itemPrototypeIndex {
	if rule.Discovery == nil || len(rule.Discovery.Prototypes) == 0 {
		return &itemPrototypeIndex{}
	}
	n := len(rule.Discovery.Prototypes)
	idx := &itemPrototypeIndex{
		bySource: make(map[string][]*Item, n),
		byKey:    make(map[string][]*Item, n),
	}
	for i := range rule.Discovery.Prototypes {
		p := &rule.Discovery.Prototypes[i]
		if p.SourceID != "" {
			idx.bySource[p.SourceID] = append(idx.bySource[p.SourceID], p)
		}
		idx.byKey[p.Key] = append(idx.byKey[p.Key], p)
	}
	return idx
}

func (idx *itemPrototypeIndex) find(item Item) *Item {
	if idx == nil {
		return nil
	}
	if item.SourceID != "" {
		if ps := idx.bySource[item.SourceID]; len(ps) > 0 {
			return ps[0]
		}
		return nil
	}
	if item.DiscoveryKey != "" {
		if ps := idx.byKey[item.DiscoveryKey]; len(ps) > 0 {
			return ps[0]
		}
	}
	if ps := idx.byKey[item.Key]; len(ps) > 0 {
		return ps[0]
	}
	return nil
}

func (idx *itemPrototypeIndex) exists(prototype Item) bool {
	if idx == nil {
		return false
	}
	priorID := nativeObjectID(prototype.APISourceID, prototype.SourceID, "item-prototype")
	var candidates []*Item
	if prototype.SourceID != "" {
		candidates = idx.bySource[prototype.SourceID]
	} else {
		candidates = idx.byKey[prototype.Key]
	}
	for _, next := range candidates {
		nextID := nativeObjectID(next.APISourceID, next.SourceID, "item-prototype")
		if priorID != "" && nextID != "" && priorID != nextID {
			continue
		}
		return true
	}
	return false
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

type discoveredItemFamily struct {
	parent  int64
	source  string
	pattern string
}

type discoveredItemPattern struct {
	key, version string
	first        int
	byKey        map[string]int
}

// DiscoveredItems indexes the prior graph. A renamed prototype can have
// several definitions, but each definition only needs one expansion per row.
type DiscoveredItems struct {
	byID     map[[2]int64]int
	byKey    map[string]int
	patterns map[discoveredItemFamily][]discoveredItemPattern
	legacy   map[discoveredItemFamily]map[string]int
}

func IndexDiscoveredItems(items []Item) *DiscoveredItems {
	d := &DiscoveredItems{
		byID: make(map[[2]int64]int, len(items)), byKey: make(map[string]int, len(items)),
		patterns: make(map[discoveredItemFamily][]discoveredItemPattern),
		legacy:   make(map[discoveredItemFamily]map[string]int),
	}
	type definition struct{ key, version string }
	positions := make(map[discoveredItemFamily]map[definition]int)
	for i, old := range items {
		d.byKey[old.Key] = i
		if old.DiscoveryParent == 0 {
			continue
		}
		if old.ID != 0 {
			d.byID[[2]int64{old.DiscoveryParent, old.ID}] = i
		}
		family := discoveredItemFamily{parent: old.DiscoveryParent, source: old.SourceID}
		if old.DiscoveryKey == "" {
			if d.legacy[family] == nil {
				d.legacy[family] = make(map[string]int)
			}
			d.legacy[family][old.Key] = i
			continue
		}
		if old.SourceID == "" {
			family.pattern = old.DiscoveryKey
		}
		if positions[family] == nil {
			positions[family] = make(map[definition]int)
		}
		key := definition{old.DiscoveryKey, old.SemanticsVersion}
		position, exists := positions[family][key]
		if !exists {
			position = len(d.patterns[family])
			positions[family][key] = position
			d.patterns[family] = append(d.patterns[family], discoveredItemPattern{key.key, key.version, i, make(map[string]int)})
		}
		index := d.patterns[family][position].byKey
		keyValue := originalKey(old)
		if _, exists := index[keyValue]; !exists {
			index[keyValue] = i
		}
	}
	return d
}

// Match finds the previous instance before applying changes to the graph.
func (d *DiscoveredItems) Match(fresh Item) (int, error) {
	if i, ok := d.byID[[2]int64{fresh.DiscoveryParent, fresh.ID}]; ok {
		return i, nil
	}
	family := discoveredItemFamily{parent: fresh.DiscoveryParent, source: fresh.SourceID}
	match, ok := d.legacy[family][fresh.Key]
	if !ok {
		match = -1
	}
	if fresh.SourceID == "" {
		family.pattern = fresh.DiscoveryKey
	}
	for _, pattern := range d.patterns[family] {
		if match >= 0 && pattern.first >= match {
			break
		}
		key, err := ExpandLLD(pattern.key, fresh.DiscoveryMacros, false, pattern.version)
		if err != nil {
			return -1, err
		}
		if i, ok := pattern.byKey[key]; ok && (match < 0 || i < match) {
			match = i
		}
	}
	return match, nil
}

func (d *DiscoveredItems) Collides(key string, index int) bool {
	i, ok := d.byKey[key]
	return ok && i != index
}

func (d *DiscoveredItems) ReplaceKey(before, after string, index int) {
	if before != after {
		delete(d.byKey, before)
	}
	d.byKey[after] = index
}
