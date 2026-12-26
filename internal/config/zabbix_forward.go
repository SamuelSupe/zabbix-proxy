package config

import (
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type ZabbixForward struct {
	Enabled          bool     `yaml:"enabled" json:"enabled"`
	Address          string   `yaml:"address" json:"address,omitempty"`
	Timeout          string   `yaml:"timeout" json:"timeout,omitempty"`
	MaxQueue         int      `yaml:"max_queue" json:"max_queue,omitempty"`
	Batch            int      `yaml:"batch" json:"batch,omitempty"`
	Workers          int      `yaml:"workers" json:"workers,omitempty"`
	ForwardHeartbeat *bool    `yaml:"forward_heartbeat" json:"forward_heartbeat,omitempty"`
	TLSMode          string   `yaml:"tls_mode" json:"tls_mode,omitempty"`
	PSKIdentity      string   `yaml:"psk_identity" json:"psk_identity,omitempty"`
	PSKFile          string   `yaml:"psk_file" json:"psk_file,omitempty"`
	Hosts            []string `yaml:"hosts" json:"hosts,omitempty"`
}

func CloneZabbixForward(f *ZabbixForward) *ZabbixForward {
	if f == nil {
		return nil
	}
	out := *f
	if f.ForwardHeartbeat != nil {
		v := *f.ForwardHeartbeat
		out.ForwardHeartbeat = &v
	}
	if len(f.Hosts) > 0 {
		out.Hosts = slices.Clone(f.Hosts)
	} else {
		out.Hosts = nil
	}
	return &out
}

func (f *ZabbixForward) Normalize() {
	if f == nil {
		return
	}
	f.Address = strings.TrimSpace(f.Address)
	f.Timeout = strings.TrimSpace(f.Timeout)
	if f.Timeout == "" {
		f.Timeout = "5s"
	}
	if f.MaxQueue == 0 {
		f.MaxQueue = 10000
	}
	if f.Batch == 0 {
		f.Batch = 250
	}
	if f.Workers == 0 {
		f.Workers = 4
	}
	f.TLSMode = strings.TrimSpace(f.TLSMode)
	if f.TLSMode == "" {
		f.TLSMode = "unencrypted"
	}
	f.PSKIdentity = strings.TrimSpace(f.PSKIdentity)
	f.PSKFile = strings.TrimSpace(f.PSKFile)
	if len(f.Hosts) == 0 {
		f.Hosts = nil
	}
	if f.ForwardHeartbeat == nil {
		v := true
		f.ForwardHeartbeat = &v
	}
}

func (f *ZabbixForward) TimeoutDuration() time.Duration {
	if f == nil || f.Timeout == "" {
		return 5 * time.Second
	}
	d, err := Duration(f.Timeout)
	if err != nil || d <= 0 {
		return 5 * time.Second
	}
	return d
}

func ValidateForwardAddress(address string) error {
	addr := strings.TrimSpace(address)
	if addr == "" || strings.ContainsFunc(addr, unicode.IsSpace) || strings.ContainsFunc(addr, unicode.IsControl) {
		return fmt.Errorf("zabbix_forward.address must be a valid host:port")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("zabbix_forward.address must be a valid host:port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("zabbix_forward.address port must be between 1 and 65535")
	}
	return nil
}

func (f *ZabbixForward) Validate(tls TLS) error {
	if f == nil {
		return nil
	}
	f.Normalize()
	if f.Enabled || f.Address != "" {
		if err := ValidateForwardAddress(f.Address); err != nil {
			return err
		}
	}
	d, err := Duration(f.Timeout)
	if err != nil || d < time.Second || d > 60*time.Second {
		return fmt.Errorf("zabbix_forward.timeout must be between 1s and 60s")
	}
	if f.MaxQueue < 100 || f.MaxQueue > 1_000_000 {
		return fmt.Errorf("zabbix_forward.max_queue must be between 100 and 1000000")
	}
	if f.Batch < 1 || f.Batch > 10_000 {
		return fmt.Errorf("zabbix_forward.batch must be between 1 and 10000")
	}
	if f.Workers < 1 || f.Workers > 64 {
		return fmt.Errorf("zabbix_forward.workers must be between 1 and 64")
	}
	switch f.TLSMode {
	case "unencrypted", "host":
	case "psk":
		if f.Enabled && (f.PSKIdentity == "" || f.PSKFile == "") {
			return fmt.Errorf("zabbix_forward.psk_identity and psk_file are required when tls_mode is psk")
		}
	case "cert":
		if f.Enabled && (tls.CA == "" || tls.Cert == "" || tls.Key == "") {
			return fmt.Errorf("tls.ca, tls.cert and tls.key are required when zabbix_forward.tls_mode is cert")
		}
	default:
		return fmt.Errorf("zabbix_forward.tls_mode must be unencrypted, host, psk or cert")
	}
	seen := make(map[string]bool, len(f.Hosts))
	for _, host := range f.Hosts {
		if strings.TrimSpace(host) == "" || host != strings.TrimSpace(host) || seen[host] {
			return fmt.Errorf("zabbix_forward.hosts contains an empty or duplicate host")
		}
		seen[host] = true
	}
	return nil
}
