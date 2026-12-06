package engine

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
)

var foreachFunctions = map[string]bool{"avg_foreach": true, "count_foreach": true, "exists_foreach": true, "last_foreach": true, "max_foreach": true, "min_foreach": true, "sum_foreach": true, "bucket_rate_foreach": true, "item_count": true, "bucket_percentile": true}

func isForeach(name string) bool { return foreachFunctions[name] }
func init() {
	for name := range foreachFunctions {
		functions[name] = true
	}
}

type itemFilter struct {
	host, key string
	params    []string
	condition *expr
	atoms     []filterPredicate
}

var filterAtom = regexp.MustCompile(`\b(group|tag)\s*(=|<>)\s*("(?:[^"\\]|\\.)*")`)

func parseItemFilter(reference, host string) (itemFilter, error) {
	f := itemFilter{}
	base, condition, has := strings.Cut(reference, "?[")
	if has {
		if !strings.HasSuffix(condition, "]") {
			return f, fmt.Errorf("unclosed foreach condition")
		}
		condition = condition[:len(condition)-1]
	}
	if !strings.HasPrefix(base, "/") {
		return f, fmt.Errorf("foreach requires item filter")
	}
	parts := strings.SplitN(base[1:], "/", 2)
	if len(parts) != 2 {
		return f, fmt.Errorf("invalid item filter")
	}
	f.host = parts[0]
	if f.host == "" {
		f.host = host
	}
	var err error
	f.key, f.params, err = snmp.Parameters(parts[1])
	if err != nil {
		return f, err
	}
	if f.key == "" || f.host == "*" && f.key == "*" {
		return f, fmt.Errorf("host or key must be explicit")
	}
	for _, part := range append([]string{f.host, f.key}, f.params...) {
		if strings.Contains(part, "*") && part != "*" {
			return f, fmt.Errorf("foreach wildcard must replace an entire component")
		}
	}
	if !has && !strings.Contains(base, "*") {
		return f, fmt.Errorf("foreach does not support a single item query")
	}
	if condition != "" {
		err = f.compileCondition(condition)
	}
	return f, err
}

type filterPredicate struct {
	group, negative, withValue bool
	name, value                string
}

func (f *itemFilter) compileCondition(condition string) error {
	syntax := filterAtom.ReplaceAllString(condition, "")
	if strings.NewReplacer("and", "", "or", "", "not", "", "(", "", ")", "", " ", "", "\t", "", "\n", "").Replace(syntax) != "" {
		return fmt.Errorf("invalid foreach condition operands")
	}
	var parseErr error
	source := filterAtom.ReplaceAllStringFunc(condition, func(atom string) string {
		p := filterAtom.FindStringSubmatch(atom)
		value, err := strconv.Unquote(p[3])
		if err != nil {
			parseErr = err
		}
		predicate := filterPredicate{group: p[1] == "group", negative: p[2] == "<>", name: value}
		if !predicate.group {
			predicate.name, predicate.value, predicate.withValue = strings.Cut(value, ":")
		}
		f.atoms = append(f.atoms, predicate)
		return "(" + strconv.Itoa(len(f.atoms)-1) + ")"
	})
	if parseErr != nil {
		return parseErr
	}
	tree, err := parseExpression(source)
	if err != nil {
		return err
	}
	f.condition = tree
	return nil
}

func (f itemFilter) test(x *expr, h *config.Host, it *config.Item) bool {
	switch x.op {
	case "and":
		return f.test(x.left, h, it) && f.test(x.right, h, it)
	case "or":
		return f.test(x.left, h, it) || f.test(x.right, h, it)
	case "not":
		return !f.test(x.left, h, it)
	}
	p := f.atoms[x.literal.u]
	match := false
	if p.group {
		for _, g := range h.Groups {
			if g == p.name || p.name != "" && strings.HasPrefix(g, p.name+"/") {
				match = true
				break
			}
		}
	} else {
		match = hasFilterTag(it.Tags, p) || hasFilterTag(h.Tags, p)
	}
	return match != p.negative
}

func hasFilterTag(tags config.Tags, p filterPredicate) bool {
	if len(tags[p.name]) == 0 {
		return false
	}
	return !p.withValue || tags.Has(p.name, p.value)
}

func itemKeyBase(key string) string {
	if i := strings.IndexByte(key, '['); i >= 0 {
		return key[:i]
	}
	return key
}

func (f itemFilter) matches(h config.Host, it config.Item) bool {
	return f.matchesPtr(&h, &it)
}

func (f itemFilter) matchesPtr(h *config.Host, it *config.Item) bool {
	if !config.Active(h.Enabled) || !config.Active(it.Enabled) || f.host != "*" && h.Name != f.host {
		return false
	}
	if f.key != "*" && itemKeyBase(it.Key) != f.key {
		return false
	}
	key, params, err := snmp.Parameters(it.Key)
	if err != nil || f.key != "*" && key != f.key || (f.key != "*" || f.params != nil) && len(params) != len(f.params) {
		return false
	}
	for i, p := range f.params {
		if p != "*" && p != params[i] {
			return false
		}
	}
	return f.condition == nil || f.test(f.condition, h, it)
}
func validateForeach(fn string, args []string, host string, profile string) (itemFilter, error) {
	if len(args) == 0 {
		return itemFilter{}, fmt.Errorf("missing foreach parameters")
	}
	filter, err := parseItemFilter(args[0], host)
	if err != nil {
		return filter, err
	}
	if fn == "exists_foreach" || fn == "item_count" {
		if len(args) != 1 {
			return filter, fmt.Errorf("%s does not take a period", fn)
		}
		return filter, nil
	}
	if len(args) < 2 {
		if fn == "last_foreach" && profile != "6.0" {
			return filter, nil
		}
		return filter, fmt.Errorf("%s requires a period", fn)
	}
	period, err := config.Duration(args[1])
	if err != nil || period <= 0 {
		return filter, fmt.Errorf("foreach period must be positive")
	}
	maximum := 2
	if fn == "count_foreach" {
		maximum = 4
	}
	if fn == "bucket_rate_foreach" || fn == "bucket_percentile" {
		maximum = 3
	}
	if len(args) > maximum {
		return filter, fmt.Errorf("too many foreach parameters")
	}
	if fn == "count_foreach" && len(args) > 2 && profile == "6.0" {
		return filter, fmt.Errorf("count_foreach matching parameters require 7.x semantics")
	}
	if fn == "count_foreach" && len(args) == 3 {
		return filter, fmt.Errorf("count_foreach requires pattern with operator")
	}
	if fn == "bucket_percentile" {
		if len(args) != 3 {
			return filter, fmt.Errorf("bucket_percentile requires percentage")
		}
		p, err := strconv.ParseFloat(args[2], 64)
		if err != nil || math.IsNaN(p) || p < 0 || p > 100 {
			return filter, fmt.Errorf("invalid bucket percentile")
		}
	}
	if fn == "bucket_rate_foreach" && len(args) == 3 {
		n, err := strconv.Atoi(args[2])
		if err != nil || n < 1 {
			return filter, fmt.Errorf("bucket key position must be positive")
		}
	}
	if fn == "count_foreach" && len(args) == 4 {
		switch argumentString(args[2]) {
		case "eq", "ne", "gt", "ge", "lt", "le", "like", "regexp", "iregexp", "bitand":
		default:
			return filter, fmt.Errorf("invalid count_foreach operator")
		}
	}
	return filter, nil
}
func (e *Engine) foreach(ctx context.Context, s *config.Snapshot, h *config.Host, in *store.Input, r *store.Result, fn string, args []string) val {
	plan, _ := ctx.Value(executionPlanKey{}).(*executionPlan)
	var err error
	if plan == nil {
		plan, err = e.compiled(s)
		if err != nil {
			return val{}
		}
		ctx = context.WithValue(ctx, executionPlanKey{}, plan)
	}
	if len(args) == 0 {
		return val{}
	}
	selected, ok := plan.lookup.foreach[filterKey{h.Name, args[0]}]
	if !ok {
		filter, err := validateForeach(fn, args, h.Name, h.SemanticsVersion)
		if err != nil {
			return val{}
		}
		selected = selectItems(s, filter)
	}

	if fn == "bucket_percentile" {
		p, _ := strconv.ParseFloat(args[2], 64)
		return histogramQuantile([]val{num(p / 100), e.foreach(ctx, s, h, in, r, "bucket_rate_foreach", []string{args[0], args[1], "1"})})
	}
	values := []val{}
	for _, target := range selected {
		owner := s.Hosts[target.host]
		it := owner.Items[target.item]

		if fn == "exists_foreach" || fn == "item_count" {
			values = append(values, num(1))
			continue
		}
		if it.ValueType != "float" && it.ValueType != "uint" && fn != "count_foreach" && fn != "last_foreach" {
			continue
		}
		name := strings.TrimSuffix(fn, "_foreach")
		argument := ""
		if len(args) > 1 {
			argument = args[1]
		}
		if fn == "last_foreach" {
			name = "last"
			if h.SemanticsVersion == "6.0" {
				argument = ""
			} else if argument != "" {
				name = "last_foreach_window"
			}
		}
		selected := []string{"/" + owner.Name + "/" + it.Key, argument}
		if fn == "count_foreach" && len(args) > 2 {
			selected = append(selected, args[2:]...)
		}
		if fn == "bucket_rate_foreach" {
			name = "rate"
		}
		value := e.function(ctx, s, &owner, in, r, name, selected)
		if !value.known {
			continue
		}
		if fn == "bucket_rate_foreach" {
			parameter := 1
			if len(args) > 2 {
				parameter, err = strconv.Atoi(args[2])
				if err != nil {
					return val{}
				}
			}
			_, parts, err := snmp.Parameters(it.Key)
			if err != nil || parameter < 1 || parameter > len(parts) {
				return val{}
			}
			bound, ok := histogramBoundary(parts[parameter-1])
			if !ok {
				return val{}
			}
			values = append(values, bound)
		}
		values = append(values, value)
	}
	if fn == "item_count" {
		return unum(uint64(len(values)))
	}
	return val{vec: values, vector: true, known: true}
}

type itemSelection struct{ host, item int }

type filterKey struct{ host, reference string }

func selectItems(s *config.Snapshot, filter itemFilter) []itemSelection {
	selected := []itemSelection{}
	for hi := range s.Hosts {
		h := &s.Hosts[hi]
		if !config.Active(h.Enabled) || filter.host != "*" && h.Name != filter.host {
			continue
		}
		for ii := range h.Items {
			it := &h.Items[ii]
			if !it.HostObjectItem && filter.matchesPtr(h, it) {
				selected = append(selected, itemSelection{hi, ii})
			}
		}
	}
	return selected
}
