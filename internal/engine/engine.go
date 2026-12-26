package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
)

type Engine struct {
	javascript   [4]*native.JavaScriptRuntime
	Store        *store.Store
	eventClock   func() time.Time
	mu           sync.Mutex
	versions     [16]compiledVersion
	hotVersion   atomic.Pointer[compiledVersion]
	publishMu    sync.Mutex
	lastEviction atomic.Int64
}

func Validate(s *config.Snapshot) error { _, err := buildPlan(s); return err }

func (e *Engine) Schedule(ctx context.Context, snap *config.Snapshot, clock int64) error {
	p, err := e.compiled(snap)
	if err != nil {
		return err
	}
	return e.Store.QueueCalculated(ctx, snap, p.calculated, clock)
}
func (e *Engine) Run(ctx context.Context) error {
	defer e.Close()
	for {
		if ctx.Err() != nil {
			return nil
		}
		changed := e.Store.InboxChanged()
		err := e.processBatch(ctx)
		if errors.Is(err, store.ErrComputationChanged) {
			// A concurrent config publish or prune invalidated staged reads.
			// Process one fresh input so repeated changes cannot starve the queue.
			var in *store.Input
			in, err = e.Store.Next(ctx)
			if err == nil {
				err = e.processOne(ctx, in)
			}
		}
		if err == store.ErrEmpty {
			select {
			case <-ctx.Done():
				return nil
			case <-changed:
				continue
			}
		}
		if store.IsTransientReadError(err) {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return err
		}
	}
}
func (e *Engine) Process(ctx context.Context, in *store.Input) (store.Result, error) {
	snap, plan, err := e.processingPlan(ctx, in.Revision)
	if err != nil {
		return store.Result{}, err
	}
	return e.process(ctx, in, snap, plan)
}

type executionPlanKey struct{}

func (e *Engine) process(ctx context.Context, in *store.Input, snap *config.Snapshot, plan *executionPlan) (store.Result, error) {
	var r store.Result
	ensureState := func() map[string]string {
		if r.State == nil {
			r.State = map[string]string{}
		}
		return r.State
	}
	if in.Kind == "host-object" {
		return e.hostObject(ctx, snap, in, plan.lookup.hosts[in.Host])
	}
	if in.Kind == "manual-close" {
		ensureState()
		return e.closeProblem(ctx, plan.lookup.hosts[in.Host], in, r)
	}
	timer := in.Kind == "timer" || in.Kind == "" && in.Value.Key == "__proxy_timer__" && in.Value.Value == nil
	target, ok := plan.targets[in.ItemID]
	if !ok || snap.Hosts[target.host].Name != in.Host {
		return r, fmt.Errorf("input %d host %s item %d references missing immutable configuration revision %d", in.ID, in.Host, in.ItemID, in.Revision)
	}
	h := &snap.Hosts[target.host]
	it := &h.Items[target.item]
	if !timer && snap.HostObjects != nil && config.Active(snap.HostObjects.Enabled) && (it.Mode == "active" || it.Mode == "passive") {
		ensureState()
		if err := e.observeHost(ctx, in, *it, &r); err != nil {
			return r, err
		}
		if it.HostObjectItem {
			return r, nil
		}
	}
	get := func(k string) (string, error) {
		if v, ok := r.State[k]; ok {
			return v, nil
		}
		return e.readState(ctx, k)
	}
	var discoveryGraph *config.Snapshot
	var itemUpdates map[string]string
	usedBytes := resultMetadataBytes(&r)
	var process func(config.Item, string, string, *parsedPayload) error
	process = func(item config.Item, raw, problem string, cache *parsedPayload) error {
		if !config.Active(item.Enabled) {
			return nil
		}
		item.PreprocessingEpoch = snap.PreprocessingEpochs[item.ID]
		if itemUpdates != nil {
			clear(itemUpdates)
		}
		staged := store.Result{State: itemUpdates}
		ensureStagedState := func() map[string]string {
			if staged.State == nil {
				itemUpdates = make(map[string]string)
				staged.State = itemUpdates
			}
			return staged.State
		}
		var candidate *config.Snapshot
		discoveryBytes := 0
		value := raw
		discard := false
		ranPreprocessing := false
		startIdx := 0
		var err error
		if problem != "" && in.Kind != "calculated" {
			var matchedIdx int
			value, discard, problem, matchedIdx, err = unsupportedValueIndex(item, problem)
			if err != nil {
				problem = err.Error()
			} else if matchedIdx >= 0 {
				startIdx = matchedIdx + 1
			}
		}
		if problem == "" && !discard {
			ranPreprocessing = true
			hasStateful := false
			for _, s := range item.Preprocessing {
				if statefulStep(s.Type) {
					hasStateful = true
					break
				}
			}
			var stateErr error
			if hasStateful {
				ensureStagedState()
			}
			read := func(key string) (string, error) {
				if stateErr != nil {
					return "", stateErr
				}
				var raw string
				raw, stateErr = get(key)
				return raw, stateErr
			}
			value, discard, err = preprocessPipelineWithJSFrom(ctx, item, value, in.Value.Clock, in.Value.NS, read, staged.State, true, nil, e.scriptRuntime(item), cache, startIdx)
			if stateErr != nil {
				return stateErr
			}
			if err != nil {
				problem = err.Error()
			}
		}
		if item.Discovery != nil && problem == "" && !discard {
			checkedAt := time.Now().Unix()
			owner, graph := *h, snap
			active, err := e.Store.ActiveSnapshotView(ctx)
			if err != nil {
				return err
			}
			if active.Hash == snap.Hash && active.Revision != snap.Revision {
				for i := range active.Hosts {
					current := &active.Hosts[i]
					if current.Name == h.Name && config.HostIdentity(*current) == config.HostIdentity(*h) {
						// Keep the sample's configuration and match only runtime identities
						// against discoveries already committed by earlier queued inputs.
						owner.Items, owner.Triggers, graph = current.Items, current.Triggers, active
						break
					}
				}
			}
			if discoveryGraph != nil {
				graph = discoveryGraph
				for _, candidate := range graph.Hosts {
					if candidate.Name == owner.Name {
						owner = candidate
						break
					}
				}
			}
			discovered, discoveryErr := discover(&owner, item, value, in.Value.Clock, graph.Hosts, in.ID)
			if discoveryErr != nil {
				problem = discoveryErr.Error()
			} else {
				discovered.CheckedAt = checkedAt
				discovered.ConfigHash = snap.Hash
				candidate, err = validateDiscovered(graph, discovered.DiscoveryResult)
				if err != nil {
					problem = err.Error()
				} else {
					discovered.References = discoveryTriggerRefs
					discovered.Recover = discoveryRecoveryOutputs
					discoveryBytes = discovered.bytes
					staged.Discoveries = append(staged.Discoveries, discovered.DiscoveryResult)
					problem = strings.Join(discovered.Errors, "; ")
				}
			}
		}
		stateKey := plan.stateKeys[item.ID]
		if stateKey == "" {
			stateKey = "item:" + strconv.FormatInt(item.ID, 10)
		}
		stored, readErr := get(stateKey)
		if readErr != nil {
			return readErr
		}
		var old itemStatus
		if stored != "" {
			if err := json.Unmarshal([]byte(stored), &old); err != nil {
				return err
			}
		}
		remaining := maxDependentResultBytes - usedBytes
		if item.ID == it.ID {
			remaining = maxMasterResultBytes - usedBytes
		}
		size := discoveryBytes
		overBudget := false
		switch {
		case problem != "":
			ensureStagedState()
			if !ranPreprocessing {
				resetPreprocessing(item, staged.State)
			}
			if err := stageItemError(&staged, in, h, item, stateKey, old, problem, false); err != nil {
				return err
			}
		case discard && !ranPreprocessing:
			return nil
		default:
			if old.Error != "" {
				o, err := event(in, h, item, "recovered", "ok", "Item collection recovered", old.Fault)
				if err != nil {
					return err
				}
				staged.Outputs = append(staged.Outputs, o)
				ensureStagedState()[stateKey] = ""
			}
			if !discard && item.Discovery == nil {
				sample := store.Sample{ItemID: item.ID, Clock: in.Value.Clock, NS: in.Value.NS, Value: value, Type: item.ValueType}
				if item.ValueType == "log" {
					sample.Log = &store.LogMetadata{Source: in.Value.Source, Severity: in.Value.Severity, EventID: in.Value.EventID, Timestamp: in.Value.Timestamp}
				}
				if !plan.noHistory[item.ID] {
					size += sampleBytes(sample, remaining-size)
				}
				// Avoid allocating a protobuf only to reject its base64 payload.
				if item.ValueType != "float" && item.ValueType != "uint" &&
					(size > remaining || 4*((len(value)+2)/3) > remaining-size) {
					size = remaining + 1
				}
				if size <= remaining {
					if item.InventoryLink != "" {
						ensureStagedState()
						if err := e.updateInventory(snap, h, item, value, &staged); err != nil {
							return err
						}
					}
					if item.Trends != "0" && (sample.Type == "float" || sample.Type == "uint") {
						if err := e.accumulateTrend(ctx, item, sample, &staged, r.State); err != nil {
							return err
						}
						if staged.State != nil {
							itemUpdates = staged.State
						}
					}
					o, err := plan.sample(in, h, item, value)
					if err != nil {
						return err
					}
					staged.History = append(staged.History, sample)
					staged.Outputs = append(staged.Outputs, o)
				} else {
					overBudget = true
				}
			}
		}
		size += resultMetadataBytes(&staged)
		if overBudget || (size > 0 && size > remaining) {
			ensureStagedState()
			clear(staged.State)
			resetPreprocessing(item, staged.State)
			staged.History, staged.Outputs, staged.Discoveries, candidate = nil, nil, nil, nil
			if err := stageItemError(&staged, in, h, item, stateKey, old, resultBudgetProblem, true); err != nil {
				return err
			}
			size = resultMetadataBytes(&staged)
		}
		usedBytes += size
		if len(staged.State) > 0 {
			maps.Copy(ensureState(), staged.State)
		}
		if len(staged.Outputs) > 0 {
			if len(r.Outputs) == 0 {
				r.Outputs = staged.Outputs
			} else {
				r.Outputs = append(r.Outputs, staged.Outputs...)
			}
		}
		if len(staged.History) > 0 {
			if len(r.History) == 0 {
				r.History = staged.History
			} else {
				r.History = append(r.History, staged.History...)
			}
		}
		if candidate != nil {
			discoveryGraph = candidate
			r.Discoveries = append(r.Discoveries, staged.Discoveries...)
		}
		if len(staged.History) == 0 {
			return nil
		}
		deps := plan.dependents[item.ID]
		if len(deps) == 0 {
			return nil
		}
		if cache == nil || value != cache.raw {
			cache = nil
			if len(deps) > 1 {
				cache = &parsedPayload{raw: value}
			}
		}
		for _, dep := range deps {
			if err := process(dep, value, "", cache); err != nil {
				return err
			}
		}
		return nil
	}
	if in.Kind == "calculated" {
		ctx = context.WithValue(ctx, executionPlanKey{}, plan)
		ensureState()[fmt.Sprintf("calculated:queued:%d", it.ID)] = ""
		tree := plan.formulas[it.ID]
		if tree == nil {
			return r, fmt.Errorf("missing compiled calculated item")
		}
		var readErr error
		evalCtx := context.WithValue(ctx, evaluationReadErrorKey{}, &readErr)
		value := tree.evalWithRegex(func(fn string, args []string) val {
			if readErr != nil {
				return val{}
			}
			return e.function(evalCtx, snap, h, in, &r, fn, args)
		}, h.RegularExpressions)
		if readErr != nil {
			return r, readErr
		}
		problem, raw := "", ""
		if !value.known || value.vector || (!value.str && (math.IsNaN(value.n) || math.IsInf(value.n, 0))) {
			problem = "calculated expression cannot be evaluated"
		} else {
			raw = valueString(value)
		}
		if err := process(*it, raw, problem, nil); err != nil {
			return r, err
		}
	}
	if in.Kind == "internal" {
		ensureState()[fmt.Sprintf("calculated:queued:%d", it.ID)] = ""
	}
	if in.Value.Value != nil {
		problem := ""
		if in.Value.State != 0 {
			problem = *in.Value.Value
		}
		if err := process(*it, *in.Value.Value, problem, nil); err != nil {
			return r, err
		}
	}
	if affected := plan.affectedTriggers(&r, timer); len(affected) > 0 {
		ctx = context.WithValue(ctx, executionPlanKey{}, plan)
		ensureState()
		for _, index := range affected {
			tp := plan.triggers[index]
			retired, err := e.Store.TriggerRetired(ctx, in, tp.stateHost, tp.trigger.ID)
			if err != nil {
				return r, err
			}
			if retired {
				continue
			}
			owner := &snap.Hosts[tp.ownerHostIdx]
			var trendKey, trendToken string
			if len(tp.trendWindows) > 0 {
				if !timer {
					continue
				}
				var token strings.Builder
				for _, window := range tp.trendWindows {
					start, end, err := trendWindow(window, in.Value.Clock, owner.Timezone)
					if err != nil {
						token.WriteString("invalid;")
						continue
					}
					fmt.Fprintf(&token, "%d:%d;", start, end)
				}
				trendKey = store.TrendEvaluationKey(tp.stateHost, tp.trigger, owner.Timezone)
				previous, err := get(trendKey)
				if err != nil {
					return r, err
				}
				trendToken = token.String()
				if previous == trendToken {
					continue
				}
			}
			blocked := false
			for _, dep := range tp.dependencies {
				raw, err := get(dep)
				if err != nil {
					return r, err
				}
				var state triggerState
				if raw != "" {
					if err := json.Unmarshal([]byte(raw), &state); err != nil {
						return r, err
					}
				}
				if state.Problem && !state.Unknown {
					blocked = true
					break
				}
			}
			if blocked {
				continue
			}
			if trendKey != "" {
				r.State[trendKey] = trendToken
			}
			if err := e.trigger(ctx, snap, owner, tp, in, &r); err != nil {
				return r, err
			}
		}
	}
	if len(r.ProblemEvents) > 0 {
		ensureState()
		if err := e.correlate(ctx, snap, in, &r, plan); err != nil {
			return r, err
		}
	}
	retained := r.History[:0]
	for _, sample := range r.History {
		if !plan.noHistory[sample.ItemID] {
			retained = append(retained, sample)
		}
	}
	r.History = retained
	return r, nil
}

// Merge item, unconditional and timer subscriptions in dependency evaluation order.
func (p *executionPlan) affectedTriggers(r *store.Result, timer bool) []int {
	if len(p.triggers) == 0 {
		return nil
	}
	var indices []int
	if len(p.always) > 0 {
		indices = slices.Clone(p.always)
	}
	if timer && len(p.timed) > 0 {
		indices = append(indices, p.timed...)
	}
	if len(p.byItem) > 0 {
		for key := range r.State {
			if id, ok := strings.CutPrefix(key, "item:"); ok {
				n, err := strconv.ParseInt(id, 10, 64)
				if err == nil {
					indices = append(indices, p.byItem[n]...)
				}
			}
		}
		for _, sample := range r.History {
			indices = append(indices, p.byItem[sample.ItemID]...)
		}
	}
	if len(indices) <= 1 {
		return indices
	}
	slices.Sort(indices)
	return slices.Compact(indices)
}
func stable(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}
func encode(category, name string, kvs point.KVs, ts int64) (store.Output, error) {
	enc := point.GetEncoder(point.WithEncEncoding(point.Protobuf))
	defer point.PutEncoder(enc)
	var optBuf [1]point.Option
	optBuf[0] = point.WithTimestamp(ts)
	opts := optBuf[:]
	if category == "object" {
		opts = append(point.DefaultObjectOptions(), optBuf[0])
	}
	var pts [1]*point.Point
	pts[0] = point.NewPoint(name, kvs, opts...)
	b, err := enc.Encode(pts[:])
	if err != nil {
		return store.Output{}, err
	}
	var out []byte
	if len(b) == 1 {
		out = slices.Clone(b[0])
	} else {
		total := 0
		for _, v := range b {
			total += len(v)
		}
		out = make([]byte, 0, total)
		for _, v := range b {
			out = append(out, v...)
		}
	}
	return store.Output{Category: category, Payload: out}, nil
}
func tagValues(h *config.Host, it config.Item) map[string]string {
	m := config.MergeTags(h.Tags, it.Tags).PointTags()
	m["host"] = h.Name
	m["item_key"] = it.Key
	return m
}
func tags(h *config.Host, it config.Item) point.KVs {
	return point.NewTags(tagValues(h, it))
}
func (p *executionPlan) sample(in *store.Input, h *config.Host, it config.Item, value string) (store.Output, error) {
	if it.ValueType == "log" {
		return logSample(in, h, it, value)
	}
	if it.ValueType != "float" && it.ValueType != "uint" {
		return event(in, h, it, "value", "info", value, "")
	}
	return p.metrics[it.ID].sample(in, it.ValueType, value)
}

func event(in *store.Input, h *config.Host, it config.Item, kind, status, message, fault string) (store.Output, error) {
	id := stable(h.Name, strconv.FormatInt(in.ID, 10), strconv.FormatInt(it.ID, 10), kind)
	kvs := tags(h, it).AddTag("df_source", "zabbix").AddTag("event_kind", kind).AddTag("df_status", status).AddTag("df_sub_status", status).AddTag("df_event_id", id).Add("df_title", it.Name).Add("df_message", message)
	if fault != "" {
		kvs = kvs.AddTag("df_fault_id", fault)
	}
	if in.Value.Source != "" {
		kvs = kvs.Add("zabbix_log_source", in.Value.Source)
	}
	if in.Value.EventID != 0 {
		kvs = kvs.Add("zabbix_logeventid", in.Value.EventID)
	}
	if in.Value.Timestamp != 0 {
		kvs = kvs.Add("zabbix_log_timestamp", in.Value.Timestamp)
	}
	kvs = kvs.Add("zabbix_severity", int64(in.Value.Severity))
	out, err := encode("keyevent", "event", kvs, in.Value.Clock*1e9+in.Value.NS)
	if kind == "unsupported" || kind == "recovered" {
		out.Stream = stable("item", config.HostIdentity(*h), strconv.FormatInt(it.ID, 10))
	}
	return out, err
}

func (e *Engine) trigger(ctx context.Context, s *config.Snapshot, h *config.Host, tp *triggerPlan, in *store.Input, r *store.Result) error {
	t := tp.trigger
	tree := tp.expression
	key := "trigger:" + config.HostIdentity(*h) + ":" + t.ID
	raw, err := e.readState(ctx, key)
	if err != nil {
		return err
	}
	var prev triggerState
	if raw != "" {
		if err = json.Unmarshal([]byte(raw), &prev); err != nil {
			return err
		}
	}
	if !prev.Problem && len(prev.Faults) > 0 {
		prev.ExpressionOK = true
		prev.Problem = true
	}
	// Newly written states already meet both bounds. Migrate oversized
	// states from older revisions even when the expression stays unchanged.
	if t.CorrelationMode != "TAG_VALUE" && (len(prev.Faults) > maxOpenFaults || len(raw) > maxFaultBytes) {
		if n := prev.trimFaults(0); n > 0 {
			e.warnEviction(t.ID, n)
			b, _ := json.Marshal(prev)
			r.State[key] = string(b)
		}
	}
	markKnown := func() {
		if prev.Unknown {
			prev.Unknown = false
			b, _ := json.Marshal(prev)
			r.State[key] = string(b)
		}
	}
	var readErr error
	evalCtx := context.WithValue(ctx, evaluationReadErrorKey{}, &readErr)
	call := func(fn string, args []string) val {
		if readErr != nil {
			return val{}
		}
		if fn == "trigger_value" {
			// The pinned 7.4 server leaves the legacy macro as text (ZBXNEXT-10832).
			if h.SemanticsVersion == "7.4" {
				return textValue("{TRIGGER.VALUE}")
			}
			return boolean(prev.Problem)
		}
		return e.function(evalCtx, s, h, in, r, fn, args)
	}
	if len(tp.functionSlots) != 0 {
		call = memoizeExpressionCalls(call)
	}
	v := tree.evalWithRegex(call, h.RegularExpressions)
	if readErr != nil {
		return readErr
	}
	if !v.known || v.str || v.vector || !finiteFloat(v.n) {
		prev.Unknown = true
		b, _ := json.Marshal(prev)
		r.State[key] = string(b)
		return nil
	}
	problem := !isZeroVal(v)
	if (prev.Problem || len(prev.Faults) > 0) && !problem && t.RecoveryMode == "NONE" {
		markKnown()
		return nil
	}
	if (prev.Problem || len(prev.Faults) > 0) && !problem && t.Recovery != "" && (t.RecoveryMode == "" || t.RecoveryMode == "RECOVERY_EXPRESSION") {
		v = tp.recovery.evalWithRegex(call, h.RegularExpressions)
		if readErr != nil {
			return readErr
		}
		if !v.known || v.str || v.vector || !finiteFloat(v.n) {
			prev.Unknown = true
			b, _ := json.Marshal(prev)
			r.State[key] = string(b)
			return nil
		}
		if isZeroVal(v) {
			markKnown()
			return nil
		}
	}
	if problem == (prev.Problem && !prev.ExpressionOK) && !(problem && t.EventMode == "MULTIPLE") && !(!problem && len(prev.Faults) > 0 && t.CorrelationMode == "TAG_VALUE") {
		markKnown()
		return nil
	}
	state := triggerState{Problem: problem, Fault: prev.Fault, Faults: append([]string(nil), prev.Faults...), FaultTags: prev.FaultTags, FaultNames: prev.FaultNames}
	if len(state.Faults) == 0 && prev.Problem && prev.Fault != "" {
		state.Faults = []string{prev.Fault}
	}
	id := stable(strconv.FormatInt(in.ID, 10), h.Name, t.ID, fmt.Sprint(problem))
	values, err := e.eventValues(evalCtx, s, h, tp, in, r, call)
	if err != nil {
		return err
	}
	t.Tags = e.eventTags(h, tp, values)
	t.EventName, err = e.eventName(h, tp, values, call, &readErr)
	if err != nil {
		return err
	}
	if problem {
		state.Fault = id
		state.Faults = append(state.Faults, id)
		if state.FaultTags == nil {
			state.FaultTags = map[string]config.Tags{}
		}
		state.FaultTags[id] = t.Tags
		if state.FaultNames == nil {
			state.FaultNames = map[string]string{}
		}
		state.FaultNames[id] = t.EventName
		if n := state.trimFaults(0); n > 0 {
			e.warnEviction(t.ID, n)
		}
		if len(state.Faults) > 0 {
			o, err := triggerOutput(h, t, id, state.Fault, true, in.Value.Clock*1e9+in.Value.NS, "")
			if err != nil {
				return err
			}
			r.Outputs = append(r.Outputs, o)
			if len(s.Correlations) > 0 {
				r.ProblemEvents = append(r.ProblemEvents, store.ProblemEvent{Host: h.Name, Trigger: t, Fault: id, Groups: tp.groups})
			}
		}
	} else {
		var matched, remaining []string
		for _, fault := range state.Faults {
			if t.CorrelationMode == "TAG_VALUE" {
				old, exists := state.FaultTags[fault][t.CorrelationTag]
				current, present := t.Tags[t.CorrelationTag]
				if !exists || !present || !tagsIntersect(old, current) {
					remaining = append(remaining, fault)
					continue
				}
			}
			delete(state.FaultTags, fault)
			delete(state.FaultNames, fault)
			matched = append(matched, fault)
		}
		if len(matched) != 0 {
			cost := faultSize(t.EventName, t.Tags) + jsonSize(t.Expression, maxFaultBytes) + jsonSize(h.Name, maxFaultBytes)
			keep := max(1, min(maxOpenFaults, maxFaultBytes/max(1, cost)))
			if drop := len(matched) - keep; drop > 0 {
				e.warnRetention(t.ID, "trigger recovery output limit reached", drop)
				matched = matched[drop:]
			}
		}
		for _, fault := range matched {
			recoveryID := stable(id, fault)
			o, err := triggerOutput(h, t, recoveryID, fault, false, in.Value.Clock*1e9+in.Value.NS, "")
			if err != nil {
				return err
			}
			r.Outputs = append(r.Outputs, o)
		}
		state.Faults = remaining
		state.Problem = len(remaining) > 0
		state.ExpressionOK = state.Problem
		if state.Problem {
			state.Fault = remaining[len(remaining)-1]
		}
	}
	b, _ := json.Marshal(state)
	r.State[key] = string(b)
	return nil
}

func triggerOutput(h *config.Host, t config.Trigger, id, fault string, problem bool, ts int64, reason string, correlation ...correlationLink) (store.Output, error) {
	status, kind := "ok", "trigger_recovery"
	if problem {
		sev := t.Severity
		if sev < 0 || sev >= 6 {
			sev = 0
		}
		status = []string{"info", "info", "warning", "error", "critical", "fatal"}[sev]
		kind = "trigger_problem"
	}
	eventTags := t.Tags.PointTags()
	kvs := point.NewTags(eventTags).AddTag("host", h.Name).AddTag("df_source", "zabbix").AddTag("event_kind", kind).AddTag("trigger_id", t.ID).AddTag("df_status", status).AddTag("df_sub_status", status).AddTag("df_event_id", id).AddTag("df_fault_id", fault).AddTag("df_monitor_checker_event_ref", stable(config.HostIdentity(*h), t.ID)).Add("df_title", func() string {
		if t.EventName != "" {
			return t.EventName
		}
		return t.Name
	}()).Add("df_message", t.Expression).Add("zabbix_severity", int64(t.Severity))
	if len(correlation) > 0 {
		link := correlation[0]
		kvs = kvs.AddTag("zabbix_correlation_id", link.RuleID).AddTag("zabbix_correlation_event_id", link.CauseID).Add("zabbix_correlation_name", link.Name)
	}
	if reason != "" {
		kvs = kvs.Add("zabbix_recovery_reason", reason)
	}
	o, err := encode("keyevent", "event", kvs, ts)
	o.Stream = stable("trigger", config.HostIdentity(*h), t.ID)
	o.TriggerHost = config.HostIdentity(*h)
	o.TriggerID = t.ID
	return o, err
}
func discoveryRecoveryOutputs(clock int64, triggers []store.RetiredTrigger) ([]store.Output, error) {
	var outputs []store.Output
	for _, retired := range triggers {
		var state triggerState
		if retired.State != "" {
			if err := json.Unmarshal([]byte(retired.State), &state); err != nil {
				return nil, err
			}
		}
		state.trimFaults(len(retired.Trigger.Expression) + len(retired.Host.Name) + 512)
		if state.Problem || len(state.Faults) > 0 {
			faults := state.Faults
			if len(faults) == 0 {
				faults = []string{state.Fault}
			}
			for _, fault := range faults {
				trigger := retired.Trigger
				if tags, ok := state.FaultTags[fault]; ok {
					trigger.Tags = tags
				}
				if name, ok := state.FaultNames[fault]; ok {
					trigger.EventName = name
				}
				out, err := triggerOutput(&retired.Host, trigger, stable("lld-expired", retired.Host.Name, trigger.ID, fault), fault, false, clock*1e9, "discovery resource deleted")
				if err != nil {
					return nil, err
				}
				outputs = append(outputs, out)
			}
		}
	}
	return outputs, nil
}

func (e *Engine) scriptRuntime(item config.Item) *native.JavaScriptRuntime {
	for _, step := range item.Preprocessing {
		if step.Type == "JAVASCRIPT" {
			e.mu.Lock()
			defer e.mu.Unlock()
			index := uint64(item.ID) % uint64(len(e.javascript))
			if e.javascript[index] == nil {
				e.javascript[index] = native.NewJavaScriptRuntime()
			}
			return e.javascript[index]
		}
	}
	return nil
}
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, worker := range e.javascript {
		if worker != nil {
			worker.Close()
			e.javascript[i] = nil
		}
	}
}

// EncodeOutput uses the same point format as locally collected items.
func EncodeOutput(category, name string, kvs point.KVs, ts int64) (store.Output, error) {
	return encode(category, name, kvs, ts)
}
