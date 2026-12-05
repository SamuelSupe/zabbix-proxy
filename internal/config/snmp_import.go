package config

import (
	"bytes"
	"encoding/json"

	"gopkg.in/yaml.v3"
)

type exportInterface struct {
	Meta    *Metadata         `yaml:"-"`
	Type    string            `yaml:"type"`
	Ref     string            `yaml:"interface_ref"`
	Main    string            `yaml:"default"`
	IP      string            `yaml:"ip"`
	DNS     string            `yaml:"dns"`
	Port    string            `yaml:"port"`
	UseIP   string            `yaml:"useip"`
	Details exportSNMPDetails `yaml:"details"`
}
type exportSNMPDetails struct {
	Meta           *Metadata `yaml:"-"`
	Version        string    `yaml:"version"`
	Community      string    `yaml:"community"`
	SecurityName   string    `yaml:"securityname"`
	SecurityLevel  string    `yaml:"securitylevel"`
	AuthProtocol   string    `yaml:"authprotocol"`
	AuthPassphrase string    `yaml:"authpassphrase"`
	PrivProtocol   string    `yaml:"privprotocol"`
	PrivPassphrase string    `yaml:"privpassphrase"`
	ContextName    string    `yaml:"contextname"`
	MaxRepetitions string    `yaml:"max_repetitions" json:"max_repetitions"`
	Bulk           string    `yaml:"bulk"`
}

func (s *exportInterface) UnmarshalYAML(n *yaml.Node) error {
	type plain exportInterface
	var p plain
	m, err := capture(n, false, &p)
	*s = exportInterface(p)
	s.Meta = m
	return err
}
func (s *exportSNMPDetails) UnmarshalYAML(n *yaml.Node) error {
	type plain exportSNMPDetails
	var p plain
	m, err := capture(n, false, &p)
	*s = exportSNMPDetails(p)
	s.Meta = m
	return err
}
func (s *exportSNMPDetails) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("[]")) {
		*s = exportSNMPDetails{}
		return nil
	}
	type plain exportSNMPDetails
	var p plain
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return err
	}
	*s = exportSNMPDetails(p)
	return nil
}
func snmpInterfaceMeta(s exportInterface) *Metadata {
	return endpointMetadata(mergeMeta(mappedMeta(s.Meta, map[string]string{"interface_ref": "id", "default": "main", "ip": "address", "dns": "address", "port": "address", "useip": "address"}), mappedMeta(s.Details.Meta, map[string]string{"securityname": "security_name", "securitylevel": "security_level", "authprotocol": "auth_protocol", "authpassphrase": "auth_passphrase", "privprotocol": "priv_protocol", "privpassphrase": "priv_passphrase", "contextname": "context_name", "bulk": "combined_requests"})), s.Meta)
}

func endpointMetadata(m, native *Metadata) *Metadata {
	if m == nil || native == nil {
		return m
	}
	for from, to := range map[string]string{"ip": "ip", "dns": "dns", "useip": "use_ip"} {
		if refs := native.Fields[from]; len(refs) > 0 {
			m.Fields[to] = refs
		}
	}
	return m
}
