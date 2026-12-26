package store

import (
	"context"
	"maps"
	"os"
	"sync/atomic"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

type agentAdmission struct {
	ctx             context.Context
	snap            *config.Snapshot
	host, session   string
	statusField     string
	frequency       int64
	values          []wire.Value
	collectAdmitted bool
	admitted        []wire.Value
	done            chan struct{}
	claimed         bool
	canceled        bool
	accepted        int
	failed          int
	err             error
}

type agentAdmissionGroup struct {
	tx   transaction
	seen map[string]map[uint64]bool
}

func (g *agentAdmissionGroup) add(t transaction) {
	g.tx.Inputs = append(g.tx.Inputs, t.Inputs...)
	g.tx.Outputs = append(g.tx.Outputs, t.Outputs...)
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

func (s *Store) enqueueAgentAdmission(request *agentAdmission) (int, int, error) {
	if err := request.ctx.Err(); err != nil {
		return 0, 0, err
	}
	request.done = make(chan struct{})
	s.agentMu.Lock()
	if s.agentClosed {
		s.agentMu.Unlock()
		return 0, 0, os.ErrClosed
	}
	s.agentQueue = append(s.agentQueue, request)
	if !s.agentWriting {
		s.agentWriting = true
		done := make(chan struct{})
		s.agentDone = done
		go s.writeAgentAdmissions(done)
	}
	s.agentMu.Unlock()
	select {
	case <-request.done:
		return request.accepted, request.failed, request.err
	case <-request.ctx.Done():
		s.agentMu.Lock()
		if !request.claimed {
			request.canceled = true
			s.agentMu.Unlock()
			return 0, 0, request.ctx.Err()
		}
		s.agentMu.Unlock()
		// Once claimed by the group committer, wait for the real commit outcome so
		// the caller does not race on request.values or unpin its snapshot early.
		<-request.done
		return request.accepted, request.failed, request.err
	}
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

func (s *Store) writeAgentAdmissions(done chan struct{}) {
	defer close(done)
	for {
		s.agentMu.Lock()
		if len(s.agentQueue) == 0 {
			s.agentQueue = nil
			s.agentWriting = false
			s.agentDone = nil
			s.agentMu.Unlock()
			return
		}
		var group []*agentAdmission
		bytes := 0
		consumed := 0
		for _, request := range s.agentQueue {
			if request.canceled {
				consumed++
				continue
			}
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
			request.claimed = true
			group = append(group, request)
			consumed++
		}
		clear(s.agentQueue[:consumed])
		s.agentQueue = s.agentQueue[consumed:]
		s.agentMu.Unlock()
		if len(group) > 0 {
			s.commitAgentAdmissions(group)
		}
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
	// Derive the group commit context from the active callers so caller
	// cancellations propagate immediately and deadlines stay bounded at 60s.
	now := time.Now()
	defaultDeadline := now.Add(10 * time.Second)
	maxAllowed := now.Add(60 * time.Second)
	var ctx context.Context
	var cancel context.CancelFunc
	if len(requests) == 1 {
		rctx := requests[0].ctx
		if d, ok := rctx.Deadline(); ok && !d.After(maxAllowed) {
			ctx = rctx
		} else {
			d = defaultDeadline
			if rd, ok := rctx.Deadline(); ok && rd.After(maxAllowed) {
				d = maxAllowed
			}
			ctx, cancel = context.WithDeadline(rctx, d)
			defer cancel()
		}
	} else {
		var maxDeadline time.Time
		for _, r := range requests {
			d, ok := r.ctx.Deadline()
			if !ok {
				d = defaultDeadline
			}
			if d.After(maxDeadline) {
				maxDeadline = d
			}
		}
		if maxDeadline.After(maxAllowed) {
			maxDeadline = maxAllowed
		}
		ctx, cancel = context.WithDeadline(context.Background(), maxDeadline)
		defer cancel()
		var remaining atomic.Int64
		remaining.Store(int64(len(requests)))
		var stops [16]func() bool
		nStops := 0
		for _, r := range requests {
			if r.ctx.Done() == nil {
				continue
			}
			stops[nStops] = context.AfterFunc(r.ctx, func() {
				if remaining.Add(-1) == 0 {
					cancel()
				}
			})
			nStops++
		}
		defer func() {
			for i := 0; i < nStops; i++ {
				stops[i]()
			}
		}()
	}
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
				var admitted *[]wire.Value
				if request.collectAdmitted {
					admitted = &request.admitted
				}
				request.accepted, request.failed, request.err = s.acceptLocked(ctx, request.snap, request.host, request.session, request.values, nil, "", nil, true, group, admitted)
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
			request.admitted = nil
		}
		close(request.done)
	}
}
