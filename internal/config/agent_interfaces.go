package config

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// AgentInterface selects a passive endpoint. Authentication is shared by the host,
// as in Zabbix; active Agent requests do not use these endpoints.
type AgentInterface struct {
	Meta    *Metadata `yaml:"-" json:"-"`
	ID      string    `yaml:"id" json:"id"`
	Main    *bool     `yaml:"main" json:"main,omitempty"`
	Address string    `yaml:"address" json:"address"`
	IP      string    `yaml:"ip" json:"ip,omitempty"`
	DNS     string    `yaml:"dns" json:"dns,omitempty"`
	UseIP   *bool     `yaml:"use_ip" json:"use_ip,omitempty"`
}

func (a *AgentInterface) UnmarshalYAML(n *yaml.Node) error {
	type plain AgentInterface
	var p plain
	m, err := capture(n, true, &p)
	*a = AgentInterface(p)
	a.Meta = m
	return err
}

func AgentForItem(h Host, it Item) (AgentInterface, error) {
	for _, a := range h.AgentInterfaces {
		if it.AgentInterface == a.ID || it.AgentInterface == "" && a.Main != nil && *a.Main {
			return a, nil
		}
	}
	if it.AgentInterface == "" {
		if len(h.AgentInterfaces) > 0 {
			return h.AgentInterfaces[0], nil
		}
		return AgentInterface{Address: h.Address}, nil
	}
	return AgentInterface{}, fmt.Errorf("key %s: Agent interface %q not found", it.Key, it.AgentInterface)
}

func expandAgentInterfaces(h *Host) error {
	h.AgentInterfaces = append([]AgentInterface(nil), h.AgentInterfaces...)
	seen, mains := map[string]bool{}, 0
	for i := range h.AgentInterfaces {
		a := &h.AgentInterfaces[i]
		if a.ID == "" || seen[a.ID] || strings.ContainsRune(a.ID, '\x00') {
			return fmt.Errorf("Agent interface id must be nonempty and unique")
		}
		seen[a.ID] = true
		if a.Main != nil && *a.Main {
			mains++
		}
	}
	if mains > 1 {
		return fmt.Errorf("only one main Agent interface is allowed")
	}
	main, _ := AgentForItem(*h, Item{})
	for i := range h.AgentInterfaces {
		a := &h.AgentInterfaces[i]
		// The legacy address is an explicit local override of the main endpoint.
		if a.ID == main.ID && h.Address != "" {
			a.Address = h.Address
		}
		v, err := expandAgentAddress(a.Address, *h)
		if err != nil {
			return fmt.Errorf("Agent interface %s: %w", a.ID, err)
		}
		a.Address = v
		if err := interfaceMetadata(h, a.Address, &a.IP, &a.DNS, &a.UseIP); err != nil {
			return fmt.Errorf("Agent interface %s: %w", a.ID, err)
		}
	}
	if len(h.AgentInterfaces) > 0 {
		main, _ = AgentForItem(*h, Item{})
		h.Address = main.Address
	} else if h.Address != "" {
		v, err := expandAgentAddress(h.Address, *h)
		if err != nil {
			return err
		}
		h.Address = v
	}
	return nil
}

func expandAgentAddress(address string, h Host) (string, error) {
	name, port, err := net.SplitHostPort(address)
	if err != nil {
		expanded, expandErr := ExpandProfile(address, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
		if expandErr != nil {
			return "", expandErr
		}
		name, port, err = net.SplitHostPort(expanded)
		if err != nil {
			return "", fmt.Errorf("Agent address requires host:port")
		}
	} else {
		name, err = ExpandProfile(name, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
		if err != nil {
			return "", err
		}
		port, err = ExpandProfile(port, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
		if err != nil {
			return "", err
		}
	}
	n, err := strconv.Atoi(port)
	if name == "" || strings.ContainsAny(name, "\x00\r\n") || err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", fmt.Errorf("invalid Agent address or port")
	}
	return net.JoinHostPort(name, port), nil
}

func HasPassiveInterfaceItems(h Host, id string) bool {
	if !Active(h.Enabled) {
		return false
	}
	for _, it := range h.Items {
		if it.Mode == "passive" && Active(it.Enabled) {
			if a, err := AgentForItem(h, it); err == nil && a.ID == id {
				return true
			}
		}
	}
	return false
}

// Address remains the configured connection target. Local address edits update
// only its selected metadata field; the unused native IP/DNS remains available
// for event macros and must never be resolved through a DNS lookup.
func interfaceMetadata(h *Host, address string, ip, dns *string, useIP **bool) error {
	for _, field := range []*string{ip, dns} {
		v, err := ExpandProfile(*field, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
		if err != nil {
			return fmt.Errorf("unresolved interface IP/DNS macro")
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("invalid interface IP/DNS")
		}
		*field = v
	}
	name, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if *useIP == nil {
		v := net.ParseIP(name) != nil
		*useIP = &v
	}
	if **useIP {
		*ip = name
	} else {
		*dns = name
	}
	return nil
}
