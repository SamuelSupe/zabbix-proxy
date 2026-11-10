package config

import (
	"fmt"
	"reflect"
	"strings"
	"time"
)

type SNMPObjects struct {
	Enabled   *bool  `yaml:"enabled" json:"enabled,omitempty"`
	Interval  string `yaml:"interval" json:"interval,omitempty"`
	Namespace string `yaml:"device_namespace" json:"device_namespace,omitempty"`
}

// SameSNMPObjectSource compares the device definition used to collect and
// label an object across two published configuration revisions.
func SameSNMPObjectSource(oldHost *Host, oldInterface *SNMPInterface, host *Host, iface *SNMPInterface) bool {
	if oldHost.Name != host.Name || !reflect.DeepEqual(oldHost.Tags, host.Tags) {
		return false
	}
	before, after := *oldInterface, *iface
	before.Meta, after.Meta = nil, nil
	return reflect.DeepEqual(before, after)
}

func (s *SNMPObjects) Settings() (enabled bool, interval time.Duration, namespace string, err error) {
	if s == nil {
		return true, 5 * time.Minute, "default", nil
	}
	interval = 5 * time.Minute
	if s.Interval != "" {
		interval, err = Duration(s.Interval)
		if err != nil || interval < 10*time.Second || interval > 24*time.Hour || interval%time.Second != 0 {
			return false, 0, "", fmt.Errorf("snmp_objects.interval must be whole seconds between 10s and 24h")
		}
	}
	namespace = s.Namespace
	if namespace == "" {
		namespace = "default"
	}
	if len(namespace) > 100 || strings.ContainsAny(namespace, ":\x00\n\r\t<>") || strings.TrimSpace(namespace) != namespace {
		return false, 0, "", fmt.Errorf("invalid snmp_objects.device_namespace")
	}
	return Active(s.Enabled), interval, namespace, nil
}
