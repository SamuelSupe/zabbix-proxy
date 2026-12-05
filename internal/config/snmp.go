package config

import (
	"encoding/hex"
	"fmt"
	"gopkg.in/yaml.v3"
	"net"
	"slices"
	"strconv"
	"strings"
)

type SNMPTraps struct {
	Listen   string `yaml:"listen" json:"listen,omitempty"`
	EngineID string `yaml:"engine_id" json:"engine_id,omitempty"`
	File     string `yaml:"file" json:"file,omitempty"`
}

func (s SNMPTraps) Validate() error {
	if s.Listen != "" {
		host, port, e := net.SplitHostPort(s.Listen)
		if e != nil || host == "" {
			return fmt.Errorf("snmp_traps.listen requires address:port")
		}
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return fmt.Errorf("invalid SNMP trap port")
		}
	}
	if s.EngineID != "" {
		b, e := hex.DecodeString(strings.TrimPrefix(s.EngineID, "0x"))
		if e != nil || len(b) < 5 || len(b) > 32 {
			return fmt.Errorf("SNMP engine_id must be 5..32 hexadecimal bytes")
		}
	}
	return nil
}

type SNMPInterface struct {
	Meta               *Metadata `yaml:"-" json:"-"`
	ID                 string    `yaml:"id" json:"id"`
	Main               *bool     `yaml:"main" json:"main,omitempty"`
	Address            string    `yaml:"address" json:"address"`
	IP                 string    `yaml:"ip" json:"ip,omitempty"`
	DNS                string    `yaml:"dns" json:"dns,omitempty"`
	UseIP              *bool     `yaml:"use_ip" json:"use_ip,omitempty"`
	Version            string    `yaml:"version" json:"version"`
	Community          string    `yaml:"community" json:"community,omitempty"`
	CommunityFile      string    `yaml:"community_file" json:"community_file,omitempty"`
	SecurityName       string    `yaml:"security_name" json:"security_name,omitempty"`
	SecurityLevel      string    `yaml:"security_level" json:"security_level,omitempty"`
	AuthProtocol       string    `yaml:"auth_protocol" json:"auth_protocol,omitempty"`
	AuthPassphrase     string    `yaml:"auth_passphrase" json:"auth_passphrase,omitempty"`
	AuthPassphraseFile string    `yaml:"auth_passphrase_file" json:"auth_passphrase_file,omitempty"`
	PrivProtocol       string    `yaml:"priv_protocol" json:"priv_protocol,omitempty"`
	PrivPassphrase     string    `yaml:"priv_passphrase" json:"priv_passphrase,omitempty"`
	PrivPassphraseFile string    `yaml:"priv_passphrase_file" json:"priv_passphrase_file,omitempty"`
	ContextName        string    `yaml:"context_name" json:"context_name,omitempty"`
	MaxRepetitions     int       `yaml:"max_repetitions" json:"max_repetitions,omitempty"`
	Combined           *bool     `yaml:"combined_requests" json:"combined_requests,omitempty"`
	Retries            *int      `yaml:"retries" json:"retries,omitempty"`
	Transport          string    `yaml:"transport" json:"transport,omitempty"`
	TrapSources        []string  `yaml:"trap_sources" json:"trap_sources,omitempty"`
}

func (s *SNMPInterface) UnmarshalYAML(n *yaml.Node) error {
	type plain SNMPInterface
	var p plain
	m, err := capture(n, true, &p)
	*s = SNMPInterface(p)
	s.Meta = m
	return err
}

func HasAgentItems(h Host) bool {
	var agent func(Item) bool
	agent = func(it Item) bool {
		if it.Mode == "" || it.Mode == "active" || it.Mode == "passive" {
			return true
		}
		if it.Discovery != nil {
			for _, p := range it.Discovery.Prototypes {
				if agent(p) {
					return true
				}
			}
		}
		return false
	}
	for _, it := range h.Items {
		if agent(it) {
			return true
		}
	}
	return false
}

func ExpandSNMP(h *Host, base string) error {
	if len(h.SNMPInterfaces) > 0 {
		h.SNMPInterfaces = slices.Clone(h.SNMPInterfaces)
	}
	seen := map[string]bool{}
	mains := 0
	for i := range h.SNMPInterfaces {
		s := &h.SNMPInterfaces[i]
		if s.ID == "" && len(h.SNMPInterfaces) == 1 {
			s.ID = "snmp1"
		}
		if s.ID == "" || strings.IndexByte(s.ID, 0) >= 0 || seen[s.ID] {
			return fmt.Errorf("SNMP interface id must be nonempty and unique")
		}
		seen[s.ID] = true
		for _, p := range []*string{&s.Community, &s.SecurityName, &s.SecurityLevel, &s.AuthProtocol, &s.AuthPassphrase, &s.PrivProtocol, &s.PrivPassphrase, &s.ContextName, &s.CommunityFile, &s.AuthPassphraseFile, &s.PrivPassphraseFile} {
			v, e := ExpandProfile(*p, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
			if e != nil {
				return fmt.Errorf("SNMP interface %s: unresolved macro", s.ID)
			}
			*p = v
		}
		for _, p := range []*string{&s.CommunityFile, &s.AuthPassphraseFile, &s.PrivPassphraseFile} {
			resolve(base, p)
		}
		name, port, err := net.SplitHostPort(s.Address)
		expand := func(value string) (string, error) {
			return ExpandProfile(value, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
		}
		if err != nil {
			// Older declarations may supply the entire endpoint in one macro.
			address, err := expand(s.Address)
			if err != nil {
				return fmt.Errorf("SNMP interface %s: unresolved address macro", s.ID)
			}
			name, port, err = net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("SNMP interface %s requires host:port", s.ID)
			}
		} else {
			name, err = expand(name)
			if err == nil {
				port, err = expand(port)
			}
			if err != nil {
				return fmt.Errorf("SNMP interface %s: unresolved address macro", s.ID)
			}
		}
		n, err := strconv.Atoi(port)
		if name == "" || strings.ContainsAny(name, "\x00\r\n") || err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return fmt.Errorf("SNMP interface %s: invalid address or port", s.ID)
		}
		s.Address = net.JoinHostPort(name, port)
		if err := interfaceMetadata(h, s.Address, &s.IP, &s.DNS, &s.UseIP); err != nil {
			return fmt.Errorf("SNMP interface %s: %w", s.ID, err)
		}
		if s.Main != nil && *s.Main {
			mains++
		}
		switch strings.ToLower(s.Version) {
		case "1", "snmpv1":
			s.Version = "1"
		case "", "2", "2c", "snmpv2", "snmpv2c":
			s.Version = "2c"
		case "3", "snmpv3":
			s.Version = "3"
		default:
			return fmt.Errorf("SNMP interface %s: invalid version", s.ID)
		}
		if s.Transport == "" {
			s.Transport = "udp"
		}
		if s.Transport != "udp" && s.Transport != "tcp" {
			return fmt.Errorf("SNMP interface %s: transport must be udp or tcp", s.ID)
		}
		if s.MaxRepetitions == 0 {
			s.MaxRepetitions = 10
		}
		if s.MaxRepetitions < 1 || s.MaxRepetitions > 2147483647 {
			return fmt.Errorf("SNMP interface %s: max_repetitions must be 1..2147483647", s.ID)
		}
		if s.Retries != nil && (*s.Retries < 0 || *s.Retries > 5) {
			return fmt.Errorf("SNMP interface %s: retries must be 0..5", s.ID)
		}
		if s.Version != "3" {
			if s.Community == "" && s.CommunityFile == "" {
				return fmt.Errorf("SNMP interface %s: community required", s.ID)
			}
			continue
		}
		s.SecurityLevel = enum(s.SecurityLevel, []string{"noAuthNoPriv", "authNoPriv", "authPriv"})
		s.AuthProtocol = enum(s.AuthProtocol, []string{"MD5", "SHA1", "SHA224", "SHA256", "SHA384", "SHA512"})
		s.PrivProtocol = enum(s.PrivProtocol, []string{"DES", "AES128", "AES192", "AES256", "AES192C", "AES256C"})
		if s.SecurityName == "" || s.SecurityLevel == "" || s.AuthProtocol == "" || s.PrivProtocol == "" {
			return fmt.Errorf("SNMP interface %s: invalid SNMPv3 security settings", s.ID)
		}
		if s.SecurityLevel != "noAuthNoPriv" && s.AuthPassphrase == "" && s.AuthPassphraseFile == "" {
			return fmt.Errorf("SNMP interface %s: authentication passphrase required", s.ID)
		}
		if s.SecurityLevel == "authPriv" && s.PrivPassphrase == "" && s.PrivPassphraseFile == "" {
			return fmt.Errorf("SNMP interface %s: privacy passphrase required", s.ID)
		}
	}
	if mains > 1 {
		return fmt.Errorf("only one main SNMP interface is allowed")
	}
	return nil
}

func enum(value string, names []string) string {
	value = strings.ReplaceAll(value, "_", "")
	if strings.EqualFold(value, "SHA") {
		value = "SHA1"
	}
	if value == "" {
		return names[0]
	}
	for i, name := range names {
		if value == strconv.Itoa(i) || strings.EqualFold(value, name) {
			return name
		}
	}
	return ""
}

func SNMPForItem(h Host, it Item) (SNMPInterface, error) {
	for _, s := range h.SNMPInterfaces {
		if s.ID == it.SNMPInterface || it.SNMPInterface == "" && s.Main != nil && *s.Main {
			return s, nil
		}
	}
	if it.SNMPInterface == "" && len(h.SNMPInterfaces) > 0 {
		return h.SNMPInterfaces[0], nil
	}
	return SNMPInterface{}, fmt.Errorf("key %s: SNMP interface not found", it.Key)
}

// Credentials are resolved only by collection, never included in diagnostics.
func (s SNMPInterface) Credentials() (community, auth, priv string, err error) {
	read := func(value, path string) (string, error) {
		if path == "" {
			return value, nil
		}
		b, e := ReadRegularFile(path, 65536)
		if e != nil {
			return "", fmt.Errorf("cannot read SNMP credential file")
		}
		v := strings.TrimRight(string(b), "\r\n")
		if v == "" || strings.ContainsRune(v, '\x00') {
			return "", fmt.Errorf("invalid SNMP credential file")
		}
		return v, nil
	}
	if community, err = read(s.Community, s.CommunityFile); err != nil {
		return
	}
	if auth, err = read(s.AuthPassphrase, s.AuthPassphraseFile); err != nil {
		return
	}
	priv, err = read(s.PrivPassphrase, s.PrivPassphraseFile)
	return
}
