package engine

import (
	"context"
	"encoding/json"
	"fmt"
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

func correlationFilter(rule config.Correlation, answers map[string]config.FilterTruth) (config.FilterTruth, error) {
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
	case "3":
		return config.ConditionFormulaTruth(rule.Filter.Formula, answers)
	}
	return config.FilterFalse, fmt.Errorf("invalid compiled correlation filter")
}

func correlationMatch(rule config.Correlation, current config.Tags, groups []string, old config.Tags, hasOld bool) (bool, error) {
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

func correlationNewMatch(rule config.Correlation, tags config.Tags, groups []string, oldPossible bool) (config.FilterTruth, error) {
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

func (e *Engine) correlate(ctx context.Context, s *config.Snapshot, in *store.Input, r *store.Result) error {
	if len(r.ProblemEvents) == 0 || len(s.Correlations) == 0 {
		return nil
	}
	active := false
	for _, rule := range s.Correlations {
		active = active || rule.Active()
	}
	if !active {
		return nil
	}
	raw, err := e.readTriggerStates(ctx, s)
	if err != nil {
		return err
	}
	for key, v := range r.State {
		if strings.HasPrefix(key, "trigger:") {
			raw[key] = v
		}
	}
	states := map[string]*triggerState{}
	type candidate struct {
		host    config.Host
		trigger config.Trigger
		fault   string
		tags    config.Tags
	}
	var old []candidate
	fresh := map[string]bool{}
	for _, event := range r.ProblemEvents {
		fresh[event.Fault] = true
	}
	// ponytail: scan configured triggers only for new problem events; use a tag
	// index if measured correlation throughput requires a narrower candidate set.
	for _, host := range s.Hosts {
		for _, tr := range host.Triggers {
			key := "trigger:" + config.HostIdentity(host) + ":" + tr.ID
			state := &triggerState{}
			if raw[key] != "" {
				if err := json.Unmarshal([]byte(raw[key]), state); err != nil {
					return err
				}
			}
			if len(state.Faults) == 0 && state.Problem && state.Fault != "" {
				state.Faults = []string{state.Fault}
			}
			states[key] = state
			for _, fault := range state.Faults {
				if !fresh[fault] {
					old = append(old, candidate{host, tr, fault, state.FaultTags[fault]})
				}
			}
		}
	}
	sort.Slice(old, func(i, j int) bool { return old[i].fault < old[j].fault })
	closeFault := func(rule config.Correlation, event store.ProblemEvent, host config.Host, tr config.Trigger, fault string) error {
		key := "trigger:" + config.HostIdentity(host) + ":" + tr.ID
		state := states[key]
		if state == nil {
			return nil
		}
		found := false
		remaining := []string{}
		for _, f := range state.Faults {
			if f == fault {
				found = true
			} else {
				remaining = append(remaining, f)
			}
		}
		if !found {
			return nil
		}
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
		state.Faults = remaining
		delete(state.FaultTags, fault)
		delete(state.FaultNames, fault)
		state.Problem = len(remaining) > 0
		state.Fault = ""
		if len(remaining) > 0 {
			state.Fault = remaining[len(remaining)-1]
		}
		body, err := json.Marshal(state)
		if err != nil {
			return err
		}
		r.State[key] = string(body)
		return nil
	}
	type closure struct {
		rule  config.Correlation
		event store.ProblemEvent
		prior candidate
	}
	var pending []closure
	claimed := map[string]bool{}
	for _, event := range r.ProblemEvents {
		if err := ctx.Err(); err != nil {
			return err
		}
		var currentHost config.Host
		for _, h := range s.Hosts {
			if h.Name == event.Host {
				currentHost = h
				break
			}
		}
		var oldRules []config.Correlation
		for _, rule := range s.Correlations {
			if !rule.Active() {
				continue
			}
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
						if err := closeFault(rule, event, currentHost, event.Trigger, event.Fault); err != nil {
							return err
						}
					}
				}
			}
		}
		// New-only closures are executed before matching persisted old problems.
		// Claiming an old problem suppresses later rules/events in this batch;
		// its recovery is flushed after all new events, as in the native queue.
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
						if err := closeFault(rule, event, currentHost, event.Trigger, event.Fault); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	for _, close := range pending {
		if err := closeFault(close.rule, close.event, close.prior.host, close.prior.trigger, close.prior.fault); err != nil {
			return err
		}
	}
	return nil
}
