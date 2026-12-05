package gateway

import (
	"container/heap"
	"fmt"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
)

// The outer heaps select a runnable batch; each batch has its own heap of
// item deadlines. Saturating one worker pool never hides another pool's work.
type pollTime struct {
	at           time.Time
	order, index int
}

func (t *pollTime) clock() *pollTime { return t }

type pollHeap[T interface{ clock() *pollTime }] []T

func (h pollHeap[T]) Len() int { return len(h) }
func (h pollHeap[T]) Less(i, j int) bool {
	a, b := h[i].clock(), h[j].clock()
	if a.at.Equal(b.at) {
		return a.order < b.order
	}
	return a.at.Before(b.at)
}
func (h pollHeap[T]) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].clock().index = i
	h[j].clock().index = j
}
func (h *pollHeap[T]) Push(x any) {
	e := x.(T)
	e.clock().index = len(*h)
	*h = append(*h, e)
}
func (h *pollHeap[T]) Pop() any {
	i := len(*h) - 1
	e := (*h)[i]
	var zero T
	(*h)[i] = zero
	*h = (*h)[:i]
	e.clock().index = -1
	return e
}
func (h *pollHeap[T]) update(e T, enabled bool) {
	index := e.clock().index
	switch {
	case index < 0 && enabled:
		heap.Push(h, e)
	case index >= 0 && !enabled:
		heap.Remove(h, index)
	case index >= 0:
		heap.Fix(h, index)
	}
}

const (
	networkPoll = iota
	icmpPoll
	objectPoll
)

type pollItem struct {
	pollTime
	item     *config.Item
	interval *config.Interval
	group    *pollGroup
}
type pollGroup struct {
	icmp icmpTarget
	pollTime
	lane       int
	host       *config.Host
	slot       string
	zone       *time.Location
	items      pollHeap[*pollItem]
	device     snmpObjectTarget
	objectNext time.Time
}
type pollJob struct {
	icmp       icmpTarget
	snap       *config.Snapshot
	host       *config.Host
	items      []config.Item
	agent      string
	release    func()
	device     snmpObjectTarget
	namespace  string
	interval   time.Duration
	lane       int
	recheck    bool
	pooled     bool
	objectNext time.Time
}
type pollBusy struct {
	ids      map[int64]bool
	slots    map[string]int
	count    [3]int
	itemPool [][]config.Item
}
type pollPlan struct {
	snap      *config.Snapshot
	byID      map[int64]*pollItem
	bySlot    map[string][]*pollGroup
	first     map[string]*pollItem
	objects   map[string]*pollGroup
	ready     [3]pollHeap[*pollGroup]
	states    map[string]store.PassiveAvailability
	held      map[string]bool
	busy      *pollBusy
	namespace string
	interval  time.Duration
}

func newPollPlan(g *Gateway, snap *config.Snapshot, old *pollPlan, busy *pollBusy, now time.Time) *pollPlan {
	p := &pollPlan{snap: snap, byID: map[int64]*pollItem{}, bySlot: map[string][]*pollGroup{}, first: map[string]*pollItem{}, objects: map[string]*pollGroup{}, held: map[string]bool{}, busy: busy}
	legacy := map[string]bool{}
	credentials := map[string]bool{}
	order := 0
	for i := range snap.Hosts {
		h := &snap.Hosts[i]
		if !config.Active(h.Enabled) {
			continue
		}
		if h.PSKFile != "" {
			credentials[h.PSKFile] = true
		}
		for _, iface := range h.SNMPInterfaces {
			for _, path := range []string{iface.CommunityFile, iface.AuthPassphraseFile, iface.PrivPassphraseFile} {
				if path != "" {
					credentials[path] = true
				}
			}
		}
		zone, err := config.LoadLocation(h.Timezone)
		if err != nil {
			zone = time.UTC
		}
		groups := map[string]*pollGroup{}
		for j := range h.Items {
			it := &h.Items[j]
			if !config.Active(it.Enabled) {
				continue
			}
			key := fmt.Sprint(it.ID)
			slot := ""
			lane := networkPoll
			var icmp icmpTarget
			switch it.Mode {
			case "icmp":
				a, err := config.ICMPEndpoint(*h, *it)
				icmp = icmpTarget{a.Address, err}
				lane, key = icmpPoll, "icmp:"+a.Address
			case "passive":
				a, err := config.AgentForItem(*h, *it)
				if err != nil {
					continue
				}
				slot = "agent\x00" + h.Name + "\x00" + a.ID
				legacy[legacyKey(*h, a.Address)] = true
			case "snmp":
				a, err := config.SNMPForItem(*h, *it)
				if err != nil {
					continue
				}
				slot = "snmp\x00" + h.Name + "\x00" + a.ID
				spec, err := snmp.ParseSpec(it.SNMPOID)
				if err == nil && spec.Kind == "scalar" && config.Active(a.Combined) {
					key = "snmp:" + a.ID + "\x00" + it.Timeout
				}
			default:
				continue
			}
			interval, err := config.ParseInterval(it.Delay)
			if err != nil {
				continue
			}
			group := groups[key]
			if group == nil {
				group = &pollGroup{icmp: icmp, pollTime: pollTime{index: -1, order: order}, lane: lane, host: h, slot: slot, zone: zone}
				groups[key] = group
				if slot != "" {
					p.bySlot[slot] = append(p.bySlot[slot], group)
				}
			}
			e := &pollItem{pollTime: pollTime{index: -1, order: order}, item: it, group: group, interval: interval}
			order++
			if old != nil && old.byID[it.ID] != nil && old.byID[it.ID].item.Delay == it.Delay && old.byID[it.ID].group.host.Timezone == h.Timezone {
				e.at = old.byID[it.ID].at
			} else if interval.Custom() {
				e.at = interval.Next(now.In(zone), uint64(it.ID))
			}
			p.byID[it.ID] = e
			if p.first[slot] == nil {
				p.first[slot] = e
			}
			p.enqueueItem(e)
		}
		for _, group := range groups {
			p.update(group)
		}
	}
	g.pruneLegacy(legacy)
	g.files.entries.Range(func(key, _ any) bool {
		if !credentials[key.(string)] {
			g.files.entries.Delete(key)
		}
		return true
	})
	enabled, interval, namespace, err := snap.SNMPObjects.Settings()
	if err == nil && enabled {
		p.interval, p.namespace = interval, namespace
		for slot, target := range snmpObjectTargets(snap) {
			group := &pollGroup{pollTime: pollTime{index: -1, order: order}, slot: slot, device: target, lane: objectPoll}
			order++
			if old != nil && old.interval == interval && old.namespace == namespace {
				if prev := old.objects[slot]; prev != nil && config.SameSNMPObjectSource(prev.device.host, prev.device.iface, target.host, target.iface) {
					group.objectNext = prev.objectNext
				}
			}
			p.objects[slot] = group
			p.update(group)
		}
	}
	return p
}

func (p *pollPlan) enqueueItem(e *pollItem) {
	e.group.items.update(e, !p.busy.ids[e.item.ID] && !(e.at.IsZero() && e.interval.Custom()))
}
func (p *pollPlan) probe(slot string) *pollItem {
	e := p.byID[p.states[slot].ProbeItem]
	if e == nil || e.group.slot != slot {
		return p.first[slot]
	}
	return e
}

func (p *pollPlan) update(g *pollGroup) {
	enabled := false
	state, loaded := p.states[g.slot]
	switch {
	case g.lane == objectPoll:
		g.at, enabled = g.objectNext, p.busy.slots[g.slot] == 0
	case g.slot != "" && (!loaded || p.held[g.slot]):
	case state.ErrorsFrom != 0:
		probe := p.probe(g.slot)
		enabled = probe != nil && probe.group == g && p.busy.slots[g.slot] == 0 && !p.busy.ids[probe.item.ID]
		g.at = time.Unix(state.DisableUntil, 0)
	case len(g.items) > 0:
		g.at, enabled = g.items[0].at, true
		if state.DisableUntil != 0 && g.at.Unix() < state.DisableUntil {
			g.at = time.Unix(state.DisableUntil, 0)
		}
	}
	p.ready[g.lane].update(g, enabled)
}
func (p *pollPlan) refresh(states map[string]store.PassiveAvailability) {
	old := p.states
	p.states = states
	for slot, groups := range p.bySlot {
		before, was := old[slot]
		after, is := states[slot]
		if was == is && before.ErrorsFrom == after.ErrorsFrom && before.DisableUntil == after.DisableUntil && before.ProbeItem == after.ProbeItem && !p.held[slot] {
			continue
		}
		delete(p.held, slot)
		if before.ErrorsFrom != 0 && after.ErrorsFrom != 0 {
			if previous := p.byID[before.ProbeItem]; previous != nil {
				p.update(previous.group)
			}
			if first := p.first[slot]; first != nil {
				p.update(first.group)
			}
			if current := p.probe(slot); current != nil {
				p.update(current.group)
			}
			continue
		}
		for _, g := range groups {
			p.update(g)
		}
	}
}

func (p *pollPlan) releaseHeld() {
	for slot := range p.held {
		delete(p.held, slot)
		for _, g := range p.bySlot[slot] {
			p.update(g)
		}
	}
}

func (p *pollPlan) take(g *pollGroup, now time.Time, maxBatch int) pollJob {
	j := pollJob{icmp: g.icmp, snap: p.snap, host: g.host, agent: g.slot, lane: g.lane, device: g.device, namespace: p.namespace, interval: p.interval}
	retry := p.states[g.slot].ErrorsFrom != 0
	j.recheck = retry
	if g.lane != objectPoll && maxBatch > 0 {
		capHint := 1
		if !retry {
			capHint = min(maxBatch, len(g.items))
		}
		if capHint > 0 {
			if n := len(p.busy.itemPool); n > 0 {
				buf := p.busy.itemPool[n-1]
				p.busy.itemPool[n-1] = nil
				p.busy.itemPool = p.busy.itemPool[:n-1]
				if cap(buf) >= capHint {
					j.items = buf[:0]
				} else {
					j.items = make([]config.Item, 0, capHint)
				}
			} else {
				j.items = make([]config.Item, 0, capHint)
			}
			j.pooled = true
		}
	}
	for g.lane != objectPoll && len(j.items) < maxBatch {
		var e *pollItem
		if retry {
			e = p.probe(g.slot)
			g.items.update(e, false)
		} else {
			if len(g.items) == 0 || g.items[0].at.After(now) {
				break
			}
			e = heap.Pop(&g.items).(*pollItem)
		}
		j.items = append(j.items, *e.item)
		p.busy.ids[e.item.ID] = true
		e.at = e.interval.Next(now.In(g.zone), uint64(e.item.ID))
		if retry {
			break
		}
	}
	p.busy.count[g.lane]++
	if g.slot != "" {
		p.busy.slots[g.slot]++
	}
	p.update(g)
	return j
}

func (p *pollPlan) complete(j pollJob) {
	p.busy.count[j.lane]--
	if j.agent != "" {
		p.busy.slots[j.agent]--
		if p.busy.slots[j.agent] == 0 {
			delete(p.busy.slots, j.agent)
		}
	}
	if j.lane == objectPoll {
		if g := p.objects[j.agent]; g != nil {
			if p.interval == j.interval && p.namespace == j.namespace && config.SameSNMPObjectSource(j.device.host, j.device.iface, g.device.host, g.device.iface) {
				g.objectNext = j.objectNext
			}
			p.update(g)
		}
		return
	}
	if j.snap.Revision == p.snap.Revision && j.recheck && !p.held[j.agent] {
		p.held[j.agent] = true
		// Other groups on a newly failed interface must wait for the
		// committed probe selection before another dispatch.
		if p.states[j.agent].ErrorsFrom == 0 {
			for _, g := range p.bySlot[j.agent] {
				p.update(g)
			}
		}
	}
	var lastGroup *pollGroup
	for _, it := range j.items {
		delete(p.busy.ids, it.ID)
		if e := p.byID[it.ID]; e != nil {
			p.enqueueItem(e)
			if e.group != lastGroup {
				if lastGroup != nil {
					p.update(lastGroup)
				}
				lastGroup = e.group
			}
		}
	}
	if lastGroup != nil {
		p.update(lastGroup)
	}
	if p.states[j.agent].ErrorsFrom != 0 {
		if e := p.probe(j.agent); e != nil {
			p.update(e.group)
		}
	}
	if j.pooled && cap(j.items) > 0 && cap(j.items) <= 128 && len(p.busy.itemPool) < 64 {
		clear(j.items)
		p.busy.itemPool = append(p.busy.itemPool, j.items[:0])
	}
}
func (p *pollPlan) next(now time.Time, workers, icmpWorkers int) *pollGroup {
	var first *pollGroup
	for lane, q := range p.ready {
		if len(q) == 0 || q[0].at.After(now) {
			continue
		}
		if lane == icmpPoll {
			if p.busy.count[lane] >= icmpWorkers {
				continue
			}
		} else if p.busy.count[networkPoll]+p.busy.count[objectPoll] >= workers || lane == objectPoll && p.busy.count[lane] >= max(1, workers/4) {
			continue
		}
		if first == nil || q[0].at.Before(first.at) || lane == objectPoll && q[0].at.Equal(first.at) {
			first = q[0]
		}
	}
	return first
}
