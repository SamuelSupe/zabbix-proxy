package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type correlationLink struct{ RuleID, Name, CauseID string }

func correlationCondition(c config.CorrelationCondition, current config.Tags, groups []string, old config.Tags, hasOld bool) (bool, error) {
	match := false
	tags := current
	if c.Type == "0" || c.Type == "4" {
		tags = old
	}
	switch c.Type {
	case "0":
		_, match = tags[c.Tag]
		match = hasOld && match
	case "1":
		_, match = tags[c.Tag]
	case "2":
		for _, g := range groups {
			if g == c.Group || strings.HasPrefix(g, c.Group+"/") {
				match = true
				break
			}
		}
		if c.Operator == "1" {
			match = !match
		}
	case "3":
		match = hasOld && tagsIntersect(old[c.OldTag], current[c.NewTag])
	case "4", "5":
		for _, v := range tags[c.Tag] {
			positive := v == c.Value
			if c.Operator == "2" || c.Operator == "3" {
				positive = strings.Contains(v, c.Value)
			}
			if c.Type == "5" && (c.Operator == "1" || c.Operator == "3") {
				positive = !positive
			}
			match = match || positive
		}
		if c.Type == "4" {
			if c.Operator == "1" || c.Operator == "3" {
				match = !match
			}
			if !hasOld {
				match = false
			}
		}
	default:
		return false, fmt.Errorf("invalid compiled correlation condition")
	}
	return match, nil
}

// The native validator checks all identifiers, operator precedence and depth.
type correlationRule struct {
	config.Correlation
	postfix            []int
	closeOld, closeNew bool
}

const (
	correlationNot = -1 - iota
	correlationAnd
	correlationOr
)

var formulaTokens = regexp.MustCompile("[a-zA-Z]+|[()]")

func compileCorrelation(rule config.Correlation) (correlationRule, error) {
	r := correlationRule{Correlation: rule}
	for _, c := range rule.Filter.Conditions {
		if len(c.Type) != 1 || c.Type[0] < '0' || c.Type[0] > '5' {
			return r, fmt.Errorf("invalid compiled correlation condition")
		}
	}
	for _, op := range rule.Operations {
		r.closeOld = r.closeOld || op.Type == "0"
		r.closeNew = r.closeNew || op.Type == "1"
	}
	if rule.Filter.EvalType != "3" {
		return r, nil
	}
	ids := make(map[string]config.FilterTruth, len(rule.Filter.Conditions))
	index := make(map[string]int, len(rule.Filter.Conditions))
	for i, c := range rule.Filter.Conditions {
		ids[c.ID] = config.FilterFalse
		index[c.ID] = i
	}
	if _, err := config.ConditionFormulaTruth(rule.Filter.Formula, ids); err != nil {
		return r, err
	}
	var ops []string
	precedence := map[string]int{"and": 2, "or": 1, "not": 3}
	operators := map[string]int{"and": correlationAnd, "or": correlationOr, "not": correlationNot}
	pop := func() {
		r.postfix = append(r.postfix, operators[ops[len(ops)-1]])
		ops = ops[:len(ops)-1]
	}
	for _, token := range formulaTokens.FindAllString(rule.Filter.Formula, -1) {
		switch token {
		case "(", "not":
			ops = append(ops, token)
		case ")":
			for ops[len(ops)-1] != "(" {
				pop()
			}
			ops = ops[:len(ops)-1]
		case "and", "or":
			for len(ops) > 0 && precedence[ops[len(ops)-1]] >= precedence[token] {
				pop()
			}
			ops = append(ops, token)
		default:
			r.postfix = append(r.postfix, index[token])
		}
	}
	for len(ops) > 0 {
		pop()
	}
	return r, nil
}

func (r correlationRule) evalFormula(answers, stack []config.FilterTruth) config.FilterTruth {
	stack = stack[:0]
	for _, token := range r.postfix {
		n := len(stack)
		switch token {
		case correlationNot:
			stack[n-1] = stack[n-1].Not()
		case correlationAnd, correlationOr:
			a, b := stack[n-2], stack[n-1]
			stack = stack[:n-1]
			if token == correlationAnd {
				stack[n-2] = a.And(b)
			} else {
				stack[n-2] = a.Or(b)
			}
		default:
			stack = append(stack, answers[token])
		}
	}
	return stack[0]
}

func correlationFilter(rule correlationRule, answers, stack []config.FilterTruth) (config.FilterTruth, error) {
	switch rule.Filter.EvalType {
	case "0":
		var byType [6]config.FilterTruth
		var present [6]bool
		for i, c := range rule.Filter.Conditions {
			if len(c.Type) != 1 || c.Type[0] < '0' || c.Type[0] > '5' {
				return config.FilterFalse, fmt.Errorf("invalid compiled correlation condition")
			}
			t := c.Type[0] - '0'
			present[t] = true
			byType[t] = byType[t].Or(answers[i])
		}
		v := config.FilterTrue
		for i, w := range byType {
			if present[i] {
				v = v.And(w)
			}
		}
		return v, nil
	case "1":
		v := config.FilterTrue
		for _, answer := range answers {
			v = v.And(answer)
		}
		return v, nil
	case "2":
		v := config.FilterFalse
		for _, answer := range answers {
			v = v.Or(answer)
		}
		return v, nil
	case "3":
		return rule.evalFormula(answers, stack), nil
	}
	return config.FilterFalse, fmt.Errorf("invalid compiled correlation filter")
}

func correlationMatch(rule correlationRule, current config.Tags, groups []string, old config.Tags, oldPossible, hasOld bool, answers, stack []config.FilterTruth) (config.FilterTruth, error) {
	answers = answers[:len(rule.Filter.Conditions)]
	for i, c := range rule.Filter.Conditions {
		if oldPossible && (c.Type == "0" || c.Type == "4" || c.Type == "3" && len(current[c.NewTag]) > 0) {
			answers[i] = config.FilterUnknown
			continue
		}
		v, err := correlationCondition(c, current, groups, old, hasOld)
		if err != nil {
			return config.FilterFalse, err
		}
		answers[i] = config.FilterFalse
		if v {
			answers[i] = config.FilterTrue
		}
	}
	return correlationFilter(rule, answers, stack)
}

// The canonical encoding of an OK state can include its last closed ID.
func closedTriggerState(raw string) bool {
	if raw == "" {
		return true
	}
	id, ok := strings.CutPrefix(raw, `{"Unknown":false,"Problem":false,"Fault":"`)
	if !ok {
		id, ok = strings.CutPrefix(raw, `{"Unknown":true,"Problem":false,"Fault":"`)
	}
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, `"}`)
	if !ok || len(id) != 0 && len(id) != 32 {
		return false
	}
	return strings.Trim(id, "0123456789abcdef") == ""
}

func (e *Engine) correlate(ctx context.Context, s *config.Snapshot, in *store.Input, r *store.Result, plan *executionPlan) error {
	if len(r.ProblemEvents) == 0 || len(plan.correlations) == 0 {
		return nil
	}
	var localAnswers, localStack [16]config.FilterTruth
	answers, stack := localAnswers[:], localStack[:]
	for _, rule := range plan.correlations {
		if n := len(rule.Filter.Conditions); n > len(answers) {
			answers = make([]config.FilterTruth, n)
		}
		if n := len(rule.postfix); n > len(stack) {
			stack = make([]config.FilterTruth, n)
		}
	}
	type ruleMatch struct {
		rule  correlationRule
		match config.FilterTruth
	}
	matched := make([][]ruleMatch, len(r.ProblemEvents))
	anyMatch, needsOld := false, false
	for ei, event := range r.ProblemEvents {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, rule := range plan.correlations {
			match, err := correlationMatch(rule, event.Trigger.Tags, event.Groups, nil, true, false, answers, stack)
			if err != nil {
				return err
			}
			if match == config.FilterFalse {
				continue
			}
			anyMatch = true
			if match == config.FilterUnknown || rule.closeOld {
				needsOld = true
			}
			matched[ei] = append(matched[ei], ruleMatch{rule: rule, match: match})
		}
	}
	if !anyMatch {
		return nil
	}
	var keys []string
	var raw []string
	var err error
	if needsOld && plan.correlationNeedsOld {
		var openStates map[string]string
		openStates, err = e.openTriggerStates(ctx, r.State)
		if err != nil {
			return err
		}
		// Keep deterministic plan order (or sort matching open keys) while
		// touching only open triggers instead of all triggers in the snapshot.
		if len(openStates) > 0 {
			keys = make([]string, 0, len(openStates))
			for key := range openStates {
				if _, ok := plan.correlationTargets[key]; ok {
					keys = append(keys, key)
				}
			}
			// Preserve exact snapshot trigger order (host index, then trigger index).
			sort.Slice(keys, func(i, j int) bool {
				a, b := plan.correlationTargets[keys[i]], plan.correlationTargets[keys[j]]
				if a.host != b.host {
					return a.host < b.host
				}
				return a.trigger < b.trigger
			})
			raw = make([]string, len(keys))
			for i, key := range keys {
				raw[i] = openStates[key]
			}
		}
	} else {
		seenKeys := make(map[string]bool, len(r.ProblemEvents))
		for ei, event := range r.ProblemEvents {
			if len(matched[ei]) == 0 {
				continue
			}
			currentHost := plan.lookup.hosts[event.Host]
			currentKey := "trigger:" + config.HostIdentity(*currentHost) + ":" + event.Trigger.ID
			if _, ok := plan.correlationTargets[currentKey]; ok && !seenKeys[currentKey] {
				seenKeys[currentKey] = true
				keys = append(keys, currentKey)
			}
		}
		var err error
		raw, err = e.stateValues(ctx, keys, r.State)
		if err != nil {
			return err
		}
	}
	states := map[string]*triggerState{}
	closed := map[string]map[string]bool{}
	type candidate struct {
		host    *config.Host
		trigger *config.Trigger
		fault   string
		tags    config.Tags
	}
	var old []candidate
	fresh := map[string]bool{}
	for _, event := range r.ProblemEvents {
		fresh[event.Fault] = true
	}
	for i, encoded := range raw {
		key := keys[i]
		target := plan.correlationTargets[key]
		if closedTriggerState(encoded) {
			continue
		}
		state := new(triggerState)
		if err := json.Unmarshal([]byte(encoded), state); err != nil {
			return err
		}
		if len(state.Faults) == 0 && state.Problem && state.Fault != "" {
			state.Faults = []string{state.Fault}
		}
		if len(state.Faults) == 0 {
			continue
		}
		host := &s.Hosts[target.host]
		tr := &host.Triggers[target.trigger]
		// A TAG_VALUE recovery can stage an OK expression with other faults
		// still open. A simultaneous problem must not evict those faults.
		if _, staged := r.State[key]; !staged || !state.ExpressionOK || tr.CorrelationMode != "TAG_VALUE" {
			if n := state.trimFaults(len(tr.Expression) + len(host.Name) + 512); n > 0 {
				e.warnEviction(tr.ID, n)
				closed[key] = map[string]bool{}
			}
		}
		states[key] = state
		for _, fault := range state.Faults {
			if !fresh[fault] {
				old = append(old, candidate{host, tr, fault, state.FaultTags[fault]})
			}
		}
	}
	sort.Slice(old, func(i, j int) bool { return old[i].fault < old[j].fault })
	closeFault := func(rule correlationRule, event store.ProblemEvent, host config.Host, tr config.Trigger, fault string) error {
		key := "trigger:" + config.HostIdentity(host) + ":" + tr.ID
		state := states[key]
		if state == nil {
			return nil
		}
		if closed[key][fault] {
			return nil
		}
		if closed[key] == nil {
			closed[key] = map[string]bool{}
		}
		// Fresh events may already have been evicted or recovered in this input.
		if fresh[fault] && !slices.Contains(state.Faults, fault) {
			return nil
		}
		closed[key][fault] = true
		if tags, ok := state.FaultTags[fault]; ok {
			tr.Tags = tags
		}
		if name, ok := state.FaultNames[fault]; ok {
			tr.EventName = name
		}
		reason := "global correlation: " + rule.Name
		id := stable("global-correlation", strconv.FormatInt(in.ID, 10), rule.Identity(), event.Fault, fault)
		output, err := triggerOutput(&host, tr, id, fault, false, in.Value.Clock*1e9+in.Value.NS, reason, correlationLink{rule.Identity(), rule.Name, event.Fault})
		if err != nil {
			return err
		}
		r.Outputs = append(r.Outputs, output)
		delete(state.FaultTags, fault)
		delete(state.FaultNames, fault)
		return nil
	}
	type closure struct {
		rule  correlationRule
		event store.ProblemEvent
		prior candidate
	}
	var pending []closure
	var oldRules []correlationRule
	claimed := map[string]bool{}
	for ei, event := range r.ProblemEvents {
		if len(matched[ei]) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		currentHost := plan.lookup.hosts[event.Host]
		currentKey := "trigger:" + config.HostIdentity(*currentHost) + ":" + event.Trigger.ID
		oldRules = oldRules[:0]
		for _, item := range matched[ei] {
			rule, match := item.rule, item.match
			if !rule.closeOld && closed[currentKey][event.Fault] {
				continue
			}
			if (match == config.FilterUnknown || rule.closeOld) && len(old) > 0 {
				if match == config.FilterTrue && rule.closeNew {
					if err := closeFault(rule, event, *currentHost, event.Trigger, event.Fault); err != nil {
						return err
					}
				}
				oldRules = append(oldRules, rule)
				continue
			}
			if match == config.FilterUnknown || rule.closeOld {
				match, err = correlationMatch(rule, event.Trigger.Tags, event.Groups, nil, false, false, answers, stack)
				if err != nil {
					return err
				}
			}
			if match == config.FilterTrue && rule.closeNew {
				if err := closeFault(rule, event, *currentHost, event.Trigger, event.Fault); err != nil {
					return err
				}
			}
		}
		// New-only closures are executed before matching persisted old problems.
		// Claiming an old problem suppresses later rules/events in this batch;
		// its recovery is flushed after all new events, as in the native queue.
		if len(oldRules) == 0 {
			continue
		}
		for _, prior := range old {
			for _, rule := range oldRules {
				if err := ctx.Err(); err != nil {
					return err
				}
				if claimed[prior.fault] {
					break
				}
				if !rule.closeOld && closed[currentKey][event.Fault] {
					continue
				}
				match, err := correlationMatch(rule, event.Trigger.Tags, event.Groups, prior.tags, false, true, answers, stack)
				if err != nil {
					return err
				}
				if match != config.FilterTrue {
					continue
				}
				for _, op := range rule.Operations {
					if op.Type == "0" {
						claimed[prior.fault] = true
						pending = append(pending, closure{rule, event, prior})
					} else if op.Type == "1" {
						if err := closeFault(rule, event, *currentHost, event.Trigger, event.Fault); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	for _, close := range pending {
		if err := closeFault(close.rule, close.event, *close.prior.host, *close.prior.trigger, close.prior.fault); err != nil {
			return err
		}
	}
	for key, faults := range closed {
		state := states[key]
		state.Faults = slices.DeleteFunc(state.Faults, func(id string) bool { return faults[id] })
		state.Problem = len(state.Faults) > 0
		state.Fault = ""
		if state.Problem {
			state.Fault = state.Faults[len(state.Faults)-1]
		} else {
			state.ExpressionOK = false
		}
		body, err := json.Marshal(state)
		if err != nil {
			return err
		}
		r.State[key] = string(body)
	}
	return nil
}
