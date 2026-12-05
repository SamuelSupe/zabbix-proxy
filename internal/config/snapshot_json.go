package config

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"unsafe"
)

type snapshotJSON Snapshot

type snapshotWire struct {
	*snapshotJSON
	Pools *snapshotPools `json:"definition_pools,omitempty"`
}

type snapshotPools struct {
	Regexps   []map[string][]RegularExpression `json:"regular_expressions,omitempty"`
	Templates []json.RawMessage                `json:"templates,omitempty"`
	Catalogs  [][]int                          `json:"catalogs,omitempty"`
	Bindings  [][3]int                         `json:"bindings"`
}

type templateStructuralKey struct {
	name         string
	sourceID     string
	itemsPtr     *Item
	itemsLen     int
	triggersPtr  *Trigger
	triggersLen  int
	templatesPtr *string
	templatesLen int
	macrosPtr    unsafe.Pointer
	macrosLen    int
	tagsPtr      unsafe.Pointer
	tagsLen      int
}

func templateKey(t *Template) templateStructuralKey {
	var macrosPtr, tagsPtr unsafe.Pointer
	if len(t.Macros) > 0 {
		macrosPtr = reflect.ValueOf(t.Macros).UnsafePointer()
	}
	if len(t.Tags) > 0 {
		tagsPtr = reflect.ValueOf(t.Tags).UnsafePointer()
	}
	return templateStructuralKey{
		name:         t.Name,
		sourceID:     t.SourceID,
		itemsPtr:     unsafe.SliceData(t.Items),
		itemsLen:     len(t.Items),
		triggersPtr:  unsafe.SliceData(t.Triggers),
		triggersLen:  len(t.Triggers),
		templatesPtr: unsafe.SliceData(t.Templates),
		templatesLen: len(t.Templates),
		macrosPtr:    macrosPtr,
		macrosLen:    len(t.Macros),
		tagsPtr:      tagsPtr,
		tagsLen:      len(t.Tags),
	}
}

// The binding order is the preorder of hosts in the runtime graph (including
// prototype hosts and discovery definitions). Pool references are one-based;
// zero leaves the inline field alone when reading legacy or mixed snapshots.
func (s Snapshot) MarshalJSON() ([]byte, error) {
	pools := &snapshotPools{}
	regexByMap, regexByValue := map[unsafe.Pointer]int{}, map[string]int{}
	templateByKey, templateByValue := map[templateStructuralKey]int{}, map[string]int{}
	catalogBySlice, catalogByValue := map[catalogIdentity]int{}, map[string]int{}
	var catKeyBuf [64]byte
	putRegex := func(regex map[string][]RegularExpression) (int, error) {
		ptr := reflect.ValueOf(regex).UnsafePointer()
		if id := regexByMap[ptr]; id != 0 {
			return id, nil
		}
		body, err := json.Marshal(regex)
		if err != nil {
			return 0, err
		}
		id := regexByValue[string(body)]
		if id == 0 {
			pools.Regexps = append(pools.Regexps, regex)
			id = len(pools.Regexps)
			regexByValue[string(body)] = id
		}
		regexByMap[ptr] = id
		return id, nil
	}
	putCatalog := func(templates []Template) (int, error) {
		ptr := catalogIdentity{&templates[0], len(templates)}
		if id := catalogBySlice[ptr]; id != 0 {
			return id, nil
		}
		ids := make([]int, len(templates))
		catKey := catKeyBuf[:0]
		for i := range templates {
			t := &templates[i]
			tk := templateKey(t)
			id := templateByKey[tk]
			if id == 0 {
				body, err := json.Marshal(t)
				if err != nil {
					return 0, err
				}
				id = templateByValue[string(body)]
				if id == 0 {
					pools.Templates = append(pools.Templates, body)
					id = len(pools.Templates)
					templateByValue[string(body)] = id
				}
				templateByKey[tk] = id
			}
			ids[i] = id
			catKey = binary.AppendUvarint(catKey, uint64(id))
		}
		id := catalogByValue[string(catKey)]
		if id == 0 {
			pools.Catalogs = append(pools.Catalogs, ids)
			id = len(pools.Catalogs)
			catalogByValue[string(catKey)] = id
		}
		catalogBySlice[ptr] = id
		return id, nil
	}
	ordinal := 0
	copy := snapshotJSON(s)
	copy.Hosts = slices.Clone(s.Hosts)
	err := walkSnapshotHosts(copy.Hosts, true, func(h *Host, prototype *HostPrototype) error {
		ordinal++
		binding := [3]int{ordinal, 0, 0}
		if len(h.RegularExpressions) != 0 {
			var err error
			binding[1], err = putRegex(h.RegularExpressions)
			if err != nil {
				return err
			}
			h.RegularExpressions = nil
		}
		if prototype != nil && len(prototype.Templates) != 0 {
			var err error
			binding[2], err = putCatalog(prototype.Templates)
			if err != nil {
				return err
			}
			prototype.Templates = nil
		}
		if binding[1] != 0 || binding[2] != 0 {
			pools.Bindings = append(pools.Bindings, binding)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pools.Bindings) == 0 {
		pools = nil
	}
	return json.Marshal(snapshotWire{snapshotJSON: &copy, Pools: pools})
}

func (s *Snapshot) UnmarshalJSON(b []byte) error {
	decoded := snapshotJSON(*s)
	wire := snapshotWire{snapshotJSON: &decoded}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	if p := wire.Pools; p != nil {
		templates := make([]Template, len(p.Templates))
		for i, t := range p.Templates {
			if err := json.Unmarshal(t, &templates[i]); err != nil {
				return err
			}
		}
		catalogs := make([][]Template, len(p.Catalogs))
		for i, ids := range p.Catalogs {
			catalogs[i] = make([]Template, len(ids))
			for j, id := range ids {
				if id <= 0 || id > len(templates) {
					return fmt.Errorf("invalid snapshot template pool reference %d", id)
				}
				catalogs[i][j] = templates[id-1]
			}
		}
		bindings := p.Bindings
		ordinal := 0
		err := walkSnapshotHosts(decoded.Hosts, false, func(h *Host, prototype *HostPrototype) error {
			ordinal++
			if len(bindings) == 0 || bindings[0][0] > ordinal {
				return nil
			}
			b := bindings[0]
			if b[0] != ordinal || b[1] < 0 || b[1] > len(p.Regexps) ||
				b[2] < 0 || b[2] > len(catalogs) || b[2] != 0 && prototype == nil {
				return fmt.Errorf("invalid snapshot definition binding at host %d", ordinal)
			}
			if b[1] != 0 {
				h.RegularExpressions = p.Regexps[b[1]-1]
			}
			if b[2] != 0 {
				prototype.Templates = catalogs[b[2]-1]
			}
			bindings = bindings[1:]
			return nil
		})
		if err != nil {
			return err
		}
		if len(bindings) != 0 {
			return fmt.Errorf("snapshot definition binding has no host")
		}
	}
	*s = Snapshot(decoded)
	return nil
}

// On write, detach only the structural paths that can contain pool fields.
func walkSnapshotHosts(hosts []Host, detach bool, visit func(*Host, *HostPrototype) error) error {
	var walkHost func(*Host, *HostPrototype) error
	var walkItems func([]Item) error
	var activeDisc map[*Discovery]bool
	var activeHost map[*Host]bool
	var discSlab []Discovery
	var hostSlab []Host
	var itemSlab []Item
	var hpSlab []HostPrototype
	if detach {
		activeDisc = map[*Discovery]bool{}
		activeHost = map[*Host]bool{}
	}
	walkItems = func(items []Item) error {
		for i := range items {
			d := items[i].Discovery
			if d == nil {
				continue
			}
			if activeDisc[d] {
				return fmt.Errorf("cyclic snapshot discovery definition")
			}
			if detach {
				activeDisc[d] = true
				if len(discSlab) == cap(discSlab) {
					discSlab = make([]Discovery, 0, 64)
				}
				idx := len(discSlab)
				discSlab = append(discSlab, *d)
				copyDisc := &discSlab[idx]
				if len(d.Hosts) > 0 {
					if len(hpSlab)+len(d.Hosts) > cap(hpSlab) {
						hpSlab = make([]HostPrototype, 0, max(64, len(d.Hosts)))
					}
					s := len(hpSlab)
					hpSlab = append(hpSlab, d.Hosts...)
					copyDisc.Hosts = hpSlab[s:len(hpSlab):len(hpSlab)]
				}
				if len(d.Prototypes) > 0 {
					copyDisc.Prototypes = slices.Clone(d.Prototypes)
				}
				items[i].Discovery = copyDisc
			}
			owned := items[i].Discovery
			for j := range owned.Hosts {
				if err := walkHost(&owned.Hosts[j].Host, &owned.Hosts[j]); err != nil {
					return err
				}
			}
			if err := walkItems(owned.Prototypes); err != nil {
				return err
			}
			if detach {
				delete(activeDisc, d)
			}
		}
		return nil
	}
	walkHost = func(h *Host, prototype *HostPrototype) error {
		if err := visit(h, prototype); err != nil {
			return err
		}
		if detach {
			hasDisc := false
			for i := range h.Items {
				if h.Items[i].Discovery != nil {
					hasDisc = true
					break
				}
			}
			if hasDisc {
				if len(itemSlab)+len(h.Items) > cap(itemSlab) {
					itemSlab = make([]Item, 0, max(128, len(h.Items)))
				}
				s := len(itemSlab)
				itemSlab = append(itemSlab, h.Items...)
				h.Items = itemSlab[s:len(itemSlab):len(itemSlab)]
			}
		}
		if err := walkItems(h.Items); err != nil {
			return err
		}
		if prior := h.DiscoveryDefinition; prior != nil {
			if activeHost[prior] {
				return fmt.Errorf("cyclic snapshot host definition")
			}
			if detach {
				activeHost[prior] = true
				if len(hostSlab) == cap(hostSlab) {
					hostSlab = make([]Host, 0, 64)
				}
				idx := len(hostSlab)
				hostSlab = append(hostSlab, *prior)
				h.DiscoveryDefinition = &hostSlab[idx]
			}
			err := walkHost(h.DiscoveryDefinition, nil)
			if detach {
				delete(activeHost, prior)
			}
			return err
		}
		return nil
	}
	for i := range hosts {
		if err := walkHost(&hosts[i], nil); err != nil {
			return err
		}
	}
	return nil
}
