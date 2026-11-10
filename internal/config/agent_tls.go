package config

import (
	"fmt"
	"strconv"
)

func AgentConnect(h Host) string {
	if h.TLSConnect != "" {
		return h.TLSConnect
	}
	if h.Transport != "" {
		return h.Transport
	}
	return "unencrypted"
}
func AgentAccept(h Host) []string {
	if h.TLSAccept != nil {
		return h.TLSAccept
	}
	if h.Transport != "" {
		return []string{h.Transport}
	}
	return []string{"unencrypted"}
}
func AgentAccepts(h Host, transport string) bool {
	for _, mode := range AgentAccept(h) {
		if mode == transport {
			return true
		}
	}
	return false
}
func validateAgentTLS(h Host, tls TLS) error {
	modes := append([]string{AgentConnect(h)}, AgentAccept(h)...)
	if h.Transport != "" && h.Transport != "unencrypted" && h.Transport != "psk" && h.Transport != "cert" {
		return fmt.Errorf("invalid transport")
	}
	if len(AgentAccept(h)) == 0 {
		return fmt.Errorf("tls_accept requires at least one transport")
	}
	seen := map[string]bool{}
	for _, mode := range modes {
		if seen[mode] {
			continue
		}
		seen[mode] = true
		switch mode {
		case "unencrypted":
		case "psk":
			if h.PSKIdentity == "" || h.PSKFile == "" {
				return fmt.Errorf("PSK identity and file required")
			}
		case "cert":
			if tls.CA == "" || tls.Cert == "" || tls.Key == "" || h.Subject == "" {
				return fmt.Errorf("CA, cert, key and subject required")
			}
		default:
			return fmt.Errorf("invalid Agent transport %q", mode)
		}
	}
	if AgentAccepts(h, "unencrypted") && len(h.Allowed) == 0 && (len(h.SNMPInterfaces) == 0 || HasAgentItems(h)) {
		return fmt.Errorf("allowed_ips is required")
	}
	return nil
}

func apiTLSConnect(value string) (string, error) {
	switch value {
	case "1":
		return "unencrypted", nil
	case "2":
		return "psk", nil
	case "4":
		return "cert", nil
	}
	return "", fmt.Errorf("invalid Zabbix tls_connect")
}
func apiTLSAccept(value string) ([]string, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > 7 {
		return nil, fmt.Errorf("invalid Zabbix tls_accept")
	}
	var modes []string
	for bit, mode := range []string{"unencrypted", "psk", "cert"} {
		if n&(1<<bit) != 0 {
			modes = append(modes, mode)
		}
	}
	return modes, nil
}
