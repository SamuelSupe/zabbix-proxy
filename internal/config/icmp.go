package config

import (
	"fmt"
	"strings"
)

func isICMPKey(key string) bool {
	switch strings.TrimSuffix(key, "[]") {
	case "icmpping", "icmppingloss", "icmppingsec":
		return true
	}
	return false
}

func ICMPEndpoint(h Host, it Item) (AgentInterface, error) {
	if !isICMPKey(it.Key) {
		return AgentInterface{}, fmt.Errorf("key %s: unsupported ICMP check or parameters", it.Key)
	}
	ref := it.ICMPInterface
	// Simple checks prefer the main Agent interface, then the main SNMP interface.
	// An explicit export reference must resolve to exactly one interface.
	a, agentErr := AgentForItem(h, Item{AgentInterface: ref})
	s, snmpErr := SNMPForItem(h, Item{SNMPInterface: ref})
	if ref != "" && agentErr == nil && snmpErr == nil {
		return AgentInterface{}, fmt.Errorf("key %s: ambiguous ICMP interface %q", it.Key, ref)
	}
	if agentErr == nil && a.Address != "" {
		return a, nil
	}
	if snmpErr == nil {
		return AgentInterface{ID: s.ID, Address: s.Address, IP: s.IP, DNS: s.DNS, UseIP: s.UseIP}, nil
	}
	return AgentInterface{}, fmt.Errorf("key %s: no matching ICMP target interface", it.Key)
}
