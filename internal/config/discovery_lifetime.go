package config

import (
	"fmt"
	"strings"
	"time"
)

const DiscoveryImmediately = -2

// DiscoveryLifetimes returns deletion and automatic-disable delays in seconds.
// A delay of -1 means never. DiscoveryImmediately is distinct from an AFTER
// delay of zero, which expires only after the last-check second. Old snapshots
// without a profile keep their original deletion-only policy. Newly compiled
// 7.x rules default to disabling immediately.
func DiscoveryLifetimes(rule Item) (remove, disable int64, err error) {
	d := rule.Discovery
	if d == nil {
		return 0, 0, fmt.Errorf("not a discovery rule")
	}
	parse := func(kind, delay, defaultKind string) (int64, error) {
		if kind == "" {
			kind = defaultKind
		}
		switch strings.ToUpper(kind) {
		case "NEVER", "DELETE_NEVER", "DISABLE_NEVER", "1":
			return -1, nil
		case "IMMEDIATELY", "DELETE_IMMEDIATELY", "DISABLE_IMMEDIATELY", "2":
			return DiscoveryImmediately, nil
		case "AFTER", "DELETE_AFTER", "DISABLE_AFTER", "0":
			if delay == "" {
				delay = "0"
			}
			ttl, err := Duration(delay)
			if err != nil || ttl < 0 || ttl%time.Second != 0 {
				return 0, fmt.Errorf("invalid LLD lifetime %q", delay)
			}
			return int64(ttl / time.Second), nil
		default:
			return 0, fmt.Errorf("invalid LLD lifetime type %q", kind)
		}
	}
	remove, err = parse(d.LifetimeType, d.Lifetime, "AFTER")
	if err != nil {
		return 0, 0, err
	}
	defaultDisable := "IMMEDIATELY"
	if rule.SemanticsVersion == "6.0" || rule.SemanticsVersion == "" {
		defaultDisable = "NEVER"
		if d.EnabledLifetimeType != "" || d.EnabledLifetime != "" || d.LifetimeType != "" {
			return 0, 0, fmt.Errorf("LLD lifetime types require a 7.x semantic profile")
		}
	} else if d.LifetimeType == "" && remove == 0 {
		// Local rules have historically used an untyped zero for immediate deletion.
		remove = DiscoveryImmediately
	}
	disable, err = parse(d.EnabledLifetimeType, d.EnabledLifetime, defaultDisable)
	if err == nil && disable >= 0 && (remove == DiscoveryImmediately || (remove >= 0 && disable >= remove)) {
		return 0, 0, fmt.Errorf("LLD disable lifetime must be shorter than delete lifetime")
	}
	return remove, disable, err
}
