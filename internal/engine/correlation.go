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
	postfix []string
}

var formulaTokens = regexp.MustCompile("[a-zA-Z]+|[()]")

func compileCorrelation(rule config.Correlation) (correlationRule, error) {
	r := correlationRule{Correlation: rule}
	if rule.Filter.EvalType != "3" {
		return r, nil
	}
	ids := map[string]config.FilterTruth{}
	for _, c := range rule.Filter.Conditions {
		ids[c.ID] = config.FilterFalse
	}
	if _, err := config.ConditionFormulaTruth(rule.Filter.Formula, ids); err != nil {
		return r, err
	}
	var ops []string
	precedence := map[string]int{"and": 2, "or": 1, "not": 3}
	pop := func() { r.postfix = append(r.postfix, ops[len(ops)-1]); ops = ops[:len(ops)-1] }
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
			r.postfix = append(r.postfix, token)
		}
	}
	for len(ops) > 0 {
		pop()
	}
	return r, nil
}
func (r correlationRule) evalFormula(answers map[string]config.FilterTruth) config.FilterTruth {
	var local [16]config.FilterTruth
	stack := local[:0]
	for _, token := range r.postfix {
		n := len(stack)
		switch token {
		case "not":
			stack[n-1] = stack[n-1].Not()
		case "and", "or":
			a, b := stack[n-2], stack[n-1]
			stack = stack[:n-1]
			if token == "and" {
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

func correlationFilter(rule correlationRule, answers map[string]config.FilterTruth) (config.FilterTruth, error) {
	if rule.Filter.EvalType == "3" {
		return rule.evalFormula(answers), nil
	}
	byType := map[string]config.FilterTruth{}
	all, any := config.FilterTrue, config.FilterFalse
	for _, c := range rule.Filter.Conditions {
		v := answers[c.ID]
		byType[c.Type] = byType[c.Type].Or(v)
		all, any = all.And(v), any.Or(v)
	}
	switch rule.Filter.EvalType {
	case "0":
		v := config.FilterTrue
		for _, w := range byType {
			v = v.And(w)
		}
		return v, nil
	case "1":
		return all, nil
	case "2":
		return any, nil
	}
	return config.FilterFalse, fmt.Errorf("invalid compiled correlation filter")
}

func correlationMatch(rule correlationRule, current config.Tags, groups []string, old config.Tags, hasOld bool) (bool, error) {
	answers := map[string]config.FilterTruth{}
	for _, c := range rule.Filter.Conditions {
		v, err := correlationCondition(c, current, groups, old, hasOld)
		if err != nil {
			return false, err
		}
		answers[c.ID] = config.FilterFalse
		if v {
			answers[c.ID] = config.FilterTrue
		}
	}
	v, err := correlationFilter(rule, answers)
	return v == config.FilterTrue, err
}

func correlationNewMatch(rule correlationRule, tags config.Tags, groups []string, oldPossible bool) (config.FilterTruth, error) {
	answers := map[string]config.FilterTruth{}
	for _, c := range rule.Filter.Conditions {
		v, err := correlationCondition(c, tags, groups, nil, false)
		if err != nil {
			return config.FilterFalse, err
		}
		answers[c.ID] = config.FilterFalse
		if v {
			answers[c.ID] = config.FilterTrue
		}
		if oldPossible && (c.Type == "0" || c.Type == "4" || c.Type == "3" && len(tags[c.NewTag]) > 0) {
			answers[c.ID] = config.FilterUnknown
		}
	}
	return correlationFilter(rule, answers)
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
	keys := plan.correlationKeys
	if !plan.correlationNeedsOld {
		keys = nil
		for key := range r.State {
			if _, ok := plan.correlationTargets[key]; ok {
				keys = append(keys, key)
			}
		}
	}
	raw, err := e.stateValues(ctx, keys, r.State)
	if err != nil {
		return err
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
		if n := state.trimFaults(len(tr.Expression) + len(host.Name) + 512); n > 0 {
			e.warnEviction(tr.ID, n)
			closed[key] = map[string]bool{}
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
	claimed := map[string]bool{}
	for _, event := range r.ProblemEvents {
		if err := ctx.Err(); err != nil {
			return err
		}
		currentHost := plan.lookup.hosts[event.Host]
		var oldRules []correlationRule
		for _, rule := range plan.correlations {
			match, err := correlationNewMatch(rule, event.Trigger.Tags, event.Groups, true)
			if err != nil {
				return err
			}
			if match == config.FilterFalse {
				continue
			}
			closeOld := false
			for _, op := range rule.Operations {
				closeOld = closeOld || op.Type == "0"
			}
			if (match == config.FilterUnknown || closeOld) && len(old) > 0 {
				oldRules = append(oldRules, rule)
				continue
			}
			if match == config.FilterUnknown || closeOld {
				match, err = correlationNewMatch(rule, event.Trigger.Tags, event.Groups, false)
				if err != nil {
					return err
				}
			}
			if match == config.FilterTrue {
				for _, op := range rule.Operations {
					if op.Type == "1" {
						if err := closeFault(rule, event, *currentHost, event.Trigger, event.Fault); err != nil {
							return err
						}
					}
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
				match, err := correlationMatch(rule, event.Trigger.Tags, event.Groups, prior.tags, true)
				if err != nil {
					return err
				}
				if !match {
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
		}
		body, err := json.Marshal(state)
		if err != nil {
			return err
		}
		r.State[key] = string(body)
	}
	return nil
}
