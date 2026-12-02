package store

import (
	"context"
	"maps"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

type agentAdmission struct {
	ctx           context.Context
	snap          *config.Snapshot
	host, session string
	statusField   string
	frequency     int64
	values        []wire.Value
	done          chan struct{}
	accepted      int
	failed        int
	err           error
}

type agentAdmissionGroup struct {
	tx   transaction
	seen map[string]map[uint64]bool
}

func (g *agentAdmissionGroup) add(t transaction) {
	g.tx.Inputs = append(g.tx.Inputs, t.Inputs...)
	maps.Copy(g.tx.Cursors, t.Cursors)
	for host, status := range t.Hosts {
		if g.tx.Hosts[host] == nil {
			g.tx.Hosts[host] = make(map[string]int64, len(status))
		}
		maps.Copy(g.tx.Hosts[host], status)
	}
	if t.Receipt == nil {
		return
	}
	g.tx.Receipts = append(g.tx.Receipts, *t.Receipt)
	seen := g.seen[t.Receipt.Session]
	if seen == nil {
		seen = make(map[uint64]bool, len(t.Receipt.IDs))
		g.seen[t.Receipt.Session] = seen
	}
	for _, id := range t.Receipt.IDs {
		seen[id] = true
	}
}

func (s *Store) enqueueAgentAdmission(request *agentAdmission) {
	request.done = make(chan struct{})
	s.agentMu.Lock()
	s.agentQueue = append(s.agentQueue, request)
	if !s.agentWriting {
		s.agentWriting = true
		go s.writeAgentAdmissions()
	}
	s.agentMu.Unlock()
	<-request.done
}

func (s *Store) stageAgentStatus(request *agentAdmission, group *agentAdmissionGroup) {
	host := request.host
	if view, err := s.admission(0); err == nil {
		if known, ok := view.hosts[host]; ok {
			host = config.HostIdentity(known.agent)
		}
	}
	get := func(field string) int64 {
		if value, ok := group.tx.Hosts[host][field]; ok {
			return value
		}
		return s.data.Hosts[host][field]
	}
	now := time.Now().Unix()
	if get(request.statusField) == now && (request.frequency == 0 || get("heartbeat_freq") == request.frequency) {
		return
	}
	if group.tx.Hosts[host] == nil {
		group.tx.Hosts[host] = make(map[string]int64)
	}
	group.tx.Hosts[host][request.statusField] = now
	if request.frequency != 0 {
		group.tx.Hosts[host]["heartbeat_freq"] = request.frequency
	}
}

func (s *Store) writeAgentAdmissions() {
	for {
		s.agentMu.Lock()
		if len(s.agentQueue) == 0 {
			s.agentQueue = nil
			s.agentWriting = false
			s.agentMu.Unlock()
			return
		}
		var group []*agentAdmission
		bytes := 0
		for _, request := range s.agentQueue {
			estimate := len(request.values) * 512
			for _, value := range request.values {
				estimate += 6 * (len(value.Key) + len(value.Host) + len(value.Source))
				if value.Value != nil {
					estimate += 6 * len(*value.Value)
				}
			}
			if len(group) == 16 || len(group) != 0 && bytes+estimate > 4<<20 {
				break
			}
			bytes += estimate
			group = append(group, request)
		}
		clear(s.agentQueue[:len(group)])
		s.agentQueue = s.agentQueue[len(group):]
		s.agentMu.Unlock()
		s.commitAgentAdmissions(group)
	}
}

func (s *Store) commitAgentAdmissions(requests []*agentAdmission) {
	active := requests[:0]
	for _, r := range requests {
		if err := r.ctx.Err(); err != nil {
			r.err = err
			close(r.done)
		} else {
			active = append(active, r)
		}
	}
	requests = active
	if len(requests) == 0 {
		return
	}
	// A canceled caller must not change whether other requests in this group
	// commit. The deadline bounds admission waits and remote WAL replication.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.mu.Lock()
	err := s.ready(ctx)
	if err == nil {
		group := &agentAdmissionGroup{tx: transaction{Cursors: map[int64]LogCursor{}, Hosts: map[string]map[string]int64{}}, seen: map[string]map[uint64]bool{}}
		for _, request := range requests {
			if request.err = request.ctx.Err(); request.err != nil {
				continue
			}
			if request.statusField != "" {
				s.stageAgentStatus(request, group)
			} else {
				request.accepted, request.failed, request.err = s.acceptLocked(ctx, request.snap, request.host, request.session, request.values, nil, "", nil, true, group)
			}
		}
		if len(group.tx.Inputs)+len(group.tx.Hosts) != 0 {
			if len(group.tx.Receipts) == 1 {
				group.tx.Receipt = &group.tx.Receipts[0]
				group.tx.Receipts = nil
			}
			err = s.append(ctx, group.tx)
		}
	}
	s.mu.Unlock()
	for _, request := range requests {
		if err != nil && request.err == nil {
			request.err = err
			request.accepted, request.failed = 0, 0
		}
		close(request.done)
	}
}
