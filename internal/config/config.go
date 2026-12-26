package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	pass              *configPass
	Correlations      []Correlation              `yaml:"correlations" json:"correlations,omitempty"`
	SNMPAvailability  AgentAvailability          `yaml:"snmp_availability" json:"snmp_availability"`
	AgentAvailability AgentAvailability          `yaml:"agent_availability" json:"agent_availability"`
	HostObjects       *HostObjects               `yaml:"host_objects" json:"host_objects,omitempty"`
	SNMPObjects       *SNMPObjects               `yaml:"snmp_objects" json:"snmp_objects,omitempty"`
	SecretMacros      map[string]SecretReference `yaml:"secret_macros" json:"secret_macros,omitempty"`
	Vault             *Vault                     `yaml:"vault" json:"vault,omitempty"`
	ResolvedSecrets   []string                   `yaml:"-" json:"-"`
	Timezone          string                     `yaml:"timezone" json:"timezone,omitempty"`

	SemanticsVersion   string                         `yaml:"semantics_version" json:"semantics_version,omitempty"`
	ReloadMode         string                         `yaml:"reload_mode" json:"reload_mode"`
	Meta               *Metadata                      `yaml:"-" json:"-"`
	Listen             string                         `yaml:"listen" json:"listen"`
	Admin              string                         `yaml:"admin" json:"admin"`
	StateDir           string                         `yaml:"state_dir" json:"state_dir"`
	MaxPending         int                            `yaml:"max_pending" json:"max_pending"`
	MaxFrame           int                            `yaml:"max_frame" json:"max_frame"`
	Workers            int                            `yaml:"workers" json:"workers"`
	TLS                TLS                            `yaml:"tls" json:"tls"`
	SNMPTraps          SNMPTraps                      `yaml:"snmp_traps" json:"snmp_traps,omitempty"`
	Console            Console                        `yaml:"console" json:"console"`
	Dataway            Dataway                        `yaml:"dataway" json:"dataway"`
	API                *API                           `yaml:"zabbix_api" json:"zabbix_api,omitempty"`
	ZabbixForward      *ZabbixForward                 `yaml:"zabbix_forward" json:"zabbix_forward,omitempty"`
	Imports            []string                       `yaml:"imports" json:"imports,omitempty"`
	Hosts              []Host                         `yaml:"hosts" json:"hosts"`
	Macros             map[string]string              `yaml:"macros" json:"macros,omitempty"`
	RegularExpressions map[string][]RegularExpression `yaml:"regular_expressions" json:"regular_expressions,omitempty"`
	Templates          []Template                     `yaml:"templates" json:"templates,omitempty"`
	Path               string                         `yaml:"-" json:"-"`
	Sources            []Source                       `yaml:"-" json:"-"`
	Files              map[string]string              `yaml:"-" json:"-"`
	Diagnostics        []Diagnostic                   `yaml:"-" json:"-"`
	Base               string                         `yaml:"-" json:"-"`
}
type Console struct {
	Origin    string   `yaml:"origin" json:"origin,omitempty"`
	Enabled   bool     `yaml:"enabled" json:"enabled"`
	TokenFile string   `yaml:"token_file" json:"token_file"`
	ProbeURLs []string `yaml:"probe_urls" json:"probe_urls,omitempty"`
}
type TLS struct {
	CRL  string `yaml:"crl" json:"crl,omitempty"`
	CA   string `yaml:"ca" json:"ca"`
	Cert string `yaml:"cert" json:"cert"`
	Key  string `yaml:"key" json:"key"`
}
type PrometheusTarget struct {
	Enabled   bool   `yaml:"enabled" json:"enabled"`
	URL       string `yaml:"url" json:"url"`
	TokenFile string `yaml:"token_file,omitempty" json:"token_file,omitempty"`
}
type ZabbixTarget struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Address string `yaml:"address" json:"address"`
}

type Dataway struct {
	Disabled     bool             `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	Prometheus   PrometheusTarget `yaml:"prometheus,omitempty" json:"prometheus,omitzero"`
	ZabbixServer ZabbixTarget     `yaml:"zabbix_server,omitempty" json:"zabbix_server,omitzero"`
	URL          string           `yaml:"url" json:"url"`
	TokenFile    string           `yaml:"token_file" json:"token_file"`
	Batch        int              `yaml:"batch" json:"batch"`
}

func deliveryURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil
		}
	}
	return u
}

func (d Dataway) Validate() error {
	if d.Prometheus.Enabled && deliveryURL(d.Prometheus.URL) == nil {
		return fmt.Errorf("请填写有效的 Prometheus Remote Write HTTP(S) 地址")
	}
	if d.ZabbixServer.Enabled {
		host, port, err := net.SplitHostPort(d.ZabbixServer.Address)
		n, e := strconv.Atoi(port)
		if err != nil || host == "" || e != nil || n < 1 || n > 65535 {
			return fmt.Errorf("请填写有效的 Zabbix Server 主机和端口")
		}
	}
	if d.Disabled {
		return nil
	}
	u := deliveryURL(d.URL)
	if u == nil || u.ForceQuery {
		return fmt.Errorf("dataway.url must be an http(s) base URL without credentials/query")
	}
	if strings.Contains(strings.TrimRight(u.Path, "/"), "/v1/write/") {
		return fmt.Errorf("dataway.url must be a base URL, without a /v1/write/<category> suffix")
	}
	if d.Batch < 1 {
		return fmt.Errorf("dataway.batch must be positive")
	}
	return nil
}

type API struct {
	SyncCorrelations bool     `yaml:"sync_correlations" json:"sync_correlations,omitempty"`
	URL              string   `yaml:"url" json:"url"`
	TokenFile        string   `yaml:"token_file" json:"token_file"`
	Hosts            []string `yaml:"hosts" json:"hosts"`
	Interval         string   `yaml:"interval" json:"interval"`
}
type Tag struct {
	Tag   string `yaml:"tag" json:"tag"`
	Value string `yaml:"value" json:"value"`
}
type Host struct {
	apiItems            map[string]apiObjectBinding `yaml:"-" json:"-"`
	apiTriggers         map[string]apiObjectBinding `yaml:"-" json:"-"`
	APISourceID         string                      `yaml:"-" json:"api_source_id,omitempty"`
	APISelectionName    string                      `yaml:"-" json:"api_selection_name,omitempty"`
	PreviousName        string                      `yaml:"previous_host" json:"previous_host,omitempty"`
	SourceID            string                      `yaml:"source_id" json:"source_id,omitempty"`
	StateIdentity       string                      `yaml:"-" json:"state_identity,omitempty"`
	DiscoveryIdentity   string                      `yaml:"-" json:"discovery_identity,omitempty"`
	DiscoveryDefinition *Host                       `yaml:"-" json:"discovery_definition,omitempty"`
	DeclaredMacroKeys   []string                    `yaml:"-" json:"declared_macro_keys,omitempty"`
	MacroPriority       map[string]int              `yaml:"-" json:"macro_priority,omitempty"`
	DiscoveryMacros     map[string]string           `yaml:"-" json:"discovery_macros,omitempty"`
	DiscoveryOwner      string                      `yaml:"-" json:"discovery_owner,omitempty"`
	DiscoveryParent     int64                       `yaml:"-" json:"discovery_parent,omitempty"`
	DiscoveryPrototype  string                      `yaml:"-" json:"discovery_prototype,omitempty"`
	DiscoveryDisabled   bool                        `yaml:"-" json:"discovery_disabled,omitempty"`
	InventoryMode       string                      `yaml:"inventory_mode" json:"inventory_mode,omitempty"`
	Inventory           map[string]string           `yaml:"inventory" json:"inventory,omitempty"`
	Timezone            string                      `yaml:"-" json:"timezone,omitempty"`

	Groups []string `yaml:"groups" json:"groups,omitempty"`

	AgentInterfaces  []AgentInterface `yaml:"agent_interfaces" json:"agent_interfaces,omitempty"`
	SNMPInterfaces   []SNMPInterface  `yaml:"snmp_interfaces" json:"snmp_interfaces,omitempty"`
	SemanticsVersion string           `yaml:"semantics_version" json:"semantics_version,omitempty"`
	// Compiled snapshots share this read-only catalog across hosts.
	RegularExpressions map[string][]RegularExpression `yaml:"-" json:"regular_expressions,omitempty"`
	Meta               *Metadata                      `yaml:"-" json:"-"`
	Name               string                         `yaml:"host" json:"host"`
	VisibleName        string                         `yaml:"name" json:"name,omitempty"`
	Address            string                         `yaml:"address" json:"address"`
	Enabled            *bool                          `yaml:"enabled" json:"enabled,omitempty"`
	TLSConnect         string                         `yaml:"tls_connect" json:"tls_connect,omitempty"`
	TLSAccept          []string                       `yaml:"tls_accept" json:"tls_accept,omitempty"`
	Transport          string                         `yaml:"transport" json:"transport"`
	Allowed            []string                       `yaml:"allowed_ips" json:"allowed_ips"`
	PSKIdentity        string                         `yaml:"psk_identity" json:"psk_identity,omitempty"`
	PSKFile            string                         `yaml:"psk_file" json:"psk_file,omitempty"`
	Issuer             string                         `yaml:"issuer" json:"issuer,omitempty"`
	Subject            string                         `yaml:"subject" json:"subject,omitempty"`
	Macros             map[string]string              `yaml:"macros" json:"macros,omitempty"`
	Tags               Tags                           `yaml:"tags" json:"tags,omitempty"`
	Templates          []string                       `yaml:"templates" json:"templates,omitempty"`
	Items              []Item                         `yaml:"items" json:"items"`
	Triggers           []Trigger                      `yaml:"triggers" json:"triggers,omitempty"`
}
type Template struct {
	SourceID string `yaml:"source_id" json:"source_id,omitempty"`
	Tags     Tags   `yaml:"tags" json:"tags,omitempty"`

	Meta      *Metadata         `yaml:"-" json:"-"`
	Name      string            `yaml:"name" json:"name"`
	Templates []string          `yaml:"templates" json:"templates,omitempty"`
	Macros    map[string]string `yaml:"macros" json:"macros,omitempty"`
	Items     []Item            `yaml:"items" json:"items"`
	Triggers  []Trigger         `yaml:"triggers" json:"triggers,omitempty"`
}
type Item struct {
	ManualEnabled      *bool             `yaml:"-" json:"manual_enabled,omitempty"`
	PreviousKey        string            `yaml:"previous_key" json:"previous_key,omitempty"`
	InventoryLink      string            `yaml:"inventory_link" json:"inventory_link,omitempty"`
	Units              string            `yaml:"units" json:"units,omitempty"`
	ValueMap           *ValueMap         `yaml:"value_map" json:"value_map,omitempty"`
	HostObjectItem     bool              `yaml:"-" json:"host_object_item,omitempty"`
	Source             string            `yaml:"source" json:"source,omitempty"`
	Service            string            `yaml:"service" json:"service,omitempty"`
	PreprocessingEpoch int64             `yaml:"-" json:"-"`
	LogTimeFormat      string            `yaml:"log_time_format" json:"log_time_format,omitempty"`
	SNMPOID            string            `yaml:"snmp_oid" json:"snmp_oid,omitempty"`
	ICMPInterface      string            `yaml:"icmp_interface" json:"icmp_interface,omitempty"`
	AgentInterface     string            `yaml:"agent_interface" json:"agent_interface,omitempty"`
	SNMPInterface      string            `yaml:"snmp_interface" json:"snmp_interface,omitempty"`
	SemanticsVersion   string            `yaml:"-" json:"semantics_version,omitempty"`
	Meta               *Metadata         `yaml:"-" json:"-"`
	DiscoveryKey       string            `yaml:"-" json:"discovery_key,omitempty"`
	DiscoveryMacros    map[string]string `yaml:"-" json:"discovery_macros,omitempty"`
	DiscoveryParent    int64             `yaml:"-" json:"discovery_parent,omitempty"`
	DiscoverySeen      int64             `yaml:"-" json:"discovery_seen,omitempty"`
	DiscoveryDisabled  bool              `yaml:"-" json:"discovery_disabled,omitempty"`
	ID                 int64             `yaml:"-" json:"id"`
	SourceID           string            `yaml:"source_id" json:"source_id,omitempty"`
	APISourceID        string            `yaml:"-" json:"api_source_id,omitempty"`
	Key                string            `yaml:"key" json:"key"`
	OriginalKey        string            `yaml:"-" json:"original_key"`
	Name               string            `yaml:"name" json:"name"`
	Mode               string            `yaml:"mode" json:"mode"`
	ValueType          string            `yaml:"value_type" json:"value_type"`
	Delay              string            `yaml:"delay" json:"delay"`
	Timeout            string            `yaml:"timeout" json:"timeout"`
	History            string            `yaml:"history" json:"history"`
	Trends             string            `yaml:"trends" json:"trends,omitempty"`
	Enabled            *bool             `yaml:"enabled" json:"enabled,omitempty"`
	Discover           *bool             `yaml:"discover" json:"discover,omitempty"`
	Master             string            `yaml:"master" json:"master,omitempty"`
	Measurement        string            `yaml:"measurement" json:"measurement,omitempty"`
	Formula            string            `yaml:"formula" json:"formula,omitempty"`
	Field              string            `yaml:"field" json:"field,omitempty"`
	Tags               Tags              `yaml:"tags" json:"tags,omitempty"`
	Preprocessing      []Step            `yaml:"preprocessing" json:"preprocessing,omitempty"`
	Discovery          *Discovery        `yaml:"discovery" json:"discovery,omitempty"`
}
type Step struct {
	Type       string   `yaml:"type" json:"type"`
	Params     []string `yaml:"parameters" json:"parameters"`
	OnFail     string   `yaml:"on_fail" json:"on_fail,omitempty"`
	ErrorValue string   `yaml:"error_value" json:"error_value,omitempty"`
}
type DiscoveryFilter struct {
	EvalType   string            `yaml:"evaltype" json:"evaltype,omitempty"`
	Formula    string            `yaml:"formula" json:"formula,omitempty"`
	Conditions []FilterCondition `yaml:"conditions" json:"conditions,omitempty"`
}
type FilterCondition struct {
	Macro    string `yaml:"macro" json:"macro"`
	Operator string `yaml:"operator" json:"operator,omitempty"`
	Value    string `yaml:"value" json:"value,omitempty"`
	ID       string `yaml:"formulaid" json:"formulaid,omitempty"`
}
type Discovery struct {
	Context             map[string]string   `yaml:"-" json:"lld_context,omitempty"`
	Hosts               []HostPrototype     `yaml:"host_prototypes" json:"host_prototypes,omitempty"`
	Meta                *Metadata           `yaml:"-" json:"-"`
	MacroPaths          map[string]string   `yaml:"macro_paths" json:"macro_paths,omitempty"`
	Filter              *DiscoveryFilter    `yaml:"filter" json:"filter,omitempty"`
	Prototypes          []Item              `yaml:"item_prototypes" json:"item_prototypes"`
	Lifetime            string              `yaml:"lifetime" json:"lifetime"`
	LifetimeType        string              `yaml:"lifetime_type" json:"lifetime_type,omitempty"`
	EnabledLifetime     string              `yaml:"enabled_lifetime" json:"enabled_lifetime,omitempty"`
	EnabledLifetimeType string              `yaml:"enabled_lifetime_type" json:"enabled_lifetime_type,omitempty"`
	Triggers            []Trigger           `yaml:"trigger_prototypes" json:"trigger_prototypes,omitempty"`
	Overrides           []DiscoveryOverride `yaml:"overrides" json:"overrides,omitempty"`
}
type Trigger struct {
	ManualEnabled   *bool  `yaml:"-" json:"manual_enabled,omitempty"`
	SourceID        string `yaml:"source_id" json:"source_id,omitempty"`
	APISourceID     string `yaml:"-" json:"api_source_id,omitempty"`
	AutoID          bool   `yaml:"-" json:"auto_id,omitempty"`
	CorrelationMode string `yaml:"correlation_mode" json:"correlation_mode,omitempty"`
	CorrelationTag  string `yaml:"correlation_tag" json:"correlation_tag,omitempty"`
	ManualClose     bool   `yaml:"manual_close" json:"manual_close,omitempty"`
	Tags            Tags   `yaml:"tags" json:"tags,omitempty"`

	EventMode          string    `yaml:"event_mode" json:"event_mode,omitempty"`
	Meta               *Metadata `yaml:"-" json:"-"`
	DiscoveryPrototype string    `yaml:"-" json:"discovery_prototype,omitempty"`
	DiscoveryParent    int64     `yaml:"-" json:"discovery_parent,omitempty"`
	DiscoveryDisabled  bool      `yaml:"-" json:"discovery_disabled,omitempty"`
	Discover           *bool     `yaml:"discover" json:"discover,omitempty"`
	Enabled            *bool     `yaml:"enabled" json:"enabled,omitempty"`
	RecoveryMode       string    `yaml:"recovery_mode" json:"recovery_mode,omitempty"`
	Dependencies       []string  `yaml:"dependencies" json:"dependencies,omitempty"`
	ID                 string    `yaml:"id" json:"id"`
	Name               string    `yaml:"name" json:"name"`
	EventName          string    `yaml:"event_name" json:"event_name,omitempty"`
	Expression         string    `yaml:"expression" json:"expression"`
	Recovery           string    `yaml:"recovery_expression" json:"recovery_expression,omitempty"`
	Severity           int       `yaml:"severity" json:"severity"`
}
type Snapshot struct {
	preparedProjection      *PreparedProjection
	SecretMacroNames        []string                    `json:"secret_macro_names,omitempty"`
	Sensitive               bool                        `json:"external_secrets,omitempty"`
	Correlations            []Correlation               `json:"correlations,omitempty"`
	SNMPInterfaceEpochs     map[string]map[string]int64 `json:"snmp_interface_epochs,omitempty"`
	SNMPAvailability        AgentAvailability           `json:"snmp_availability"`
	AgentInterfaceEpochs    map[string]map[string]int64 `json:"agent_interface_epochs,omitempty"`
	AgentAvailabilityEpochs map[string]int64            `json:"agent_availability_epochs,omitempty"`
	AgentAvailability       AgentAvailability           `json:"agent_availability"`
	InventoryEpochs         map[string]map[string]int64 `json:"inventory_epochs,omitempty"`
	HostObjects             *HostObjects                `json:"host_objects,omitempty"`
	SNMPObjects             *SNMPObjects                `json:"snmp_objects,omitempty"`
	PreprocessingEpochs     map[int64]int64             `json:"preprocessing_epochs,omitempty"`
	Dataway                 *Dataway                    `json:"dataway,omitempty"`
	ZabbixForward           *ZabbixForward              `json:"zabbix_forward,omitempty"`
	Sources                 []Source                    `json:"sources,omitempty"`
	Origins                 []ObjectOrigin              `json:"origins,omitempty"`
	Revision                int64                       `json:"revision"`
	Hash                    string                      `json:"hash"`
	Hosts                   []Host                      `json:"hosts"`
}

func Active(p *bool) bool { return p == nil || *p }
func Duration(s string) (time.Duration, error) {
	if len(s) > 0 && s[len(s)-1] >= '0' && s[len(s)-1] <= '9' {
		if n, e := strconv.ParseInt(s, 10, 64); e == nil {
			if n > math.MaxInt64/int64(time.Second) || n < math.MinInt64/int64(time.Second) {
				return 0, fmt.Errorf("duration overflow")
			}
			return time.Duration(n) * time.Second, nil
		}
	}
	if strings.HasSuffix(s, "d") || strings.HasSuffix(s, "w") {
		n, e := strconv.ParseFloat(s[:len(s)-1], 64)
		if strings.HasSuffix(s, "w") {
			n *= 7
		}
		v := n * float64(24*time.Hour)
		if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v >= float64(math.MaxInt64) || v < float64(math.MinInt64) {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(v), nil
	}
	return time.ParseDuration(s)
}
func Read(path string) (*Config, error) {
	c, e := ReadReview(path)
	if e != nil {
		return c, e
	}
	if len(c.Diagnostics) > 0 {
		return c, fmt.Errorf("configuration has %d import errors; run compatibility-report", len(c.Diagnostics))
	}
	return c, nil
}
func ReadReview(path string) (*Config, error) {
	b, e := ReadSourceFile(path)
	if e != nil {
		return nil, e
	}
	var c Config
	d := yaml.NewDecoder(bytes.NewReader(b))
	var node yaml.Node
	if e = d.Decode(&node); e != nil {
		return nil, e
	}
	if e = validateYAMLNode(&node); e != nil {
		return nil, e
	}
	if e = node.Decode(&c); e != nil {
		return nil, e
	}
	abs, e := filepath.Abs(path)
	if e != nil {
		return nil, e
	}
	if c.HostObjects == nil {
		c.HostObjects = &HostObjects{}
	}
	if err := c.HostObjects.Validate(); err != nil {
		return nil, err
	}
	c.Path = abs
	c.Base = filepath.Dir(abs)
	c.Files = map[string]string{abs: digest(b)}
	c.bindSource(Source{Kind: "local", Name: abs, Digest: c.Files[abs]})
	c.Diagnostics = append(c.Diagnostics, duplicateDiagnostics(&c)...)
	if c.ReloadMode == "" {
		c.ReloadMode = "auto"
	}
	if c.ReloadMode != "auto" && c.ReloadMode != "manual" {
		return nil, fmt.Errorf("reload_mode must be auto or manual")
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:10051"
	}
	if c.Admin == "" {
		c.Admin = "127.0.0.1:10052"
	}
	if c.StateDir == "" {
		c.StateDir = "var/state"
	}
	if c.MaxPending == 0 {
		c.MaxPending = 1000000
	}
	if c.MaxFrame == 0 {
		c.MaxFrame = 16 << 20
	}
	if c.Workers == 0 {
		c.Workers = 16
	}
	if c.Dataway.Batch == 0 {
		c.Dataway.Batch = 500
	}
	if c.MaxPending < 1 || c.MaxFrame < 1024 || c.MaxFrame > 128<<20 || c.Workers < 1 || c.Workers > 1024 || c.Dataway.Batch < 1 {
		return nil, fmt.Errorf("invalid resource limits")
	}
	for _, p := range []*string{&c.StateDir, &c.TLS.CA, &c.TLS.CRL, &c.TLS.Cert, &c.TLS.Key, &c.Dataway.TokenFile, &c.Dataway.Prometheus.TokenFile, &c.Console.TokenFile} {
		resolve(c.Base, p)
	}
	resolve(c.Base, &c.SNMPTraps.File)
	for i := range c.Hosts {
		resolve(c.Base, &c.Hosts[i].PSKFile)
		for j := range c.Hosts[i].SNMPInterfaces {
			for _, p := range []*string{&c.Hosts[i].SNMPInterfaces[j].CommunityFile, &c.Hosts[i].SNMPInterfaces[j].AuthPassphraseFile, &c.Hosts[i].SNMPInterfaces[j].PrivPassphraseFile} {
				// Leave macro-containing paths for post-expansion resolution in ExpandSNMP.
				if !strings.Contains(*p, "{$") && !strings.Contains(*p, "{#") && !strings.Contains(*p, "{HOST.") {
					resolve(c.Base, p)
				}
			}
		}
	}
	if c.API != nil {
		resolve(c.Base, &c.API.TokenFile)
		if c.API.Interval == "" {
			c.API.Interval = "60s"
		}
		if e := c.API.Validate(); e != nil {
			return nil, e
		}
	}
	if c.ZabbixForward != nil {
		resolve(c.Base, &c.ZabbixForward.PSKFile)
		if e := c.ZabbixForward.Validate(c.TLS); e != nil {
			return nil, e
		}
	}
	if e := c.Dataway.Validate(); e != nil {
		return nil, e
	}
	base := &Config{}
	paths := make([]string, len(c.Imports))
	uses := make(map[string]int)
	for i, name := range c.Imports {
		resolve(c.Base, &name)
		paths[i] = name
		uses[paths[i]]++
	}
	// Replay repeated overlays in declaration order, including A, B, A.
	repeated := make(map[string]*Config)
	var readErr error
	for _, path := range paths {
		part := repeated[path]
		if part == nil {
			var err error
			part, err = readImportForReview(path)
			if err != nil && readErr == nil {
				readErr = err
			}
			if uses[path] > 1 {
				repeated[path] = part
			}
		}
		base = Merge(base, part)
	}
	merged := Merge(base, &c)
	return merged, readErr
}
func resolve(base string, p *string) {
	if *p != "" && !filepath.IsAbs(*p) {
		*p = filepath.Join(base, *p)
	}
}
func (c *Config) Compile() (*Snapshot, error) {
	if c.pass != nil {
		return c.pass.compile(true)
	}
	return c.CompileContext(context.Background())
}

// CompileContext compiles a snapshot and cancels outstanding secret lookups with ctx.
func (c *Config) CompileContext(ctx context.Context) (*Snapshot, error) {
	p, finish := c.passFor(ctx)
	defer finish()
	return p.compile(true)
}

func (c *configPass) compile(withHash bool) (*Snapshot, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	correlations, err := normalizeCorrelations(c.Correlations)
	if err != nil {
		return nil, err
	}
	if _, _, _, err := c.SNMPAvailability.Durations(); err != nil {
		return nil, fmt.Errorf("snmp_availability: %w", err)
	}
	if _, _, _, err := c.AgentAvailability.Durations(); err != nil {
		return nil, err
	}
	hostObjects := cloneHostObjects(c.HostObjects)
	if err := hostObjects.Validate(); err != nil {
		return nil, err
	}
	if _, _, _, err := c.SNMPObjects.Settings(); err != nil {
		return nil, err
	}
	if err := c.SNMPTraps.Validate(); err != nil {
		return nil, err
	}
	if c.SemanticsVersion != "" && c.SemanticsVersion != "6.0" && c.SemanticsVersion != "7.0" && c.SemanticsVersion != "7.4" {
		return nil, fmt.Errorf("invalid semantics_version")
	}
	if err := ValidateRegularExpressions(c.RegularExpressions); err != nil {
		return nil, err
	}
	forward := CloneZabbixForward(c.ZabbixForward)
	if err := forward.Validate(c.TLS); err != nil {
		return nil, err
	}
	destination := c.Dataway
	s := &Snapshot{preparedProjection: c.projection, Correlations: correlations, SNMPAvailability: c.SNMPAvailability, AgentAvailability: c.AgentAvailability, HostObjects: hostObjects, SNMPObjects: cloneSNMPObjects(c.SNMPObjects), Sources: append([]Source(nil), c.Sources...), Dataway: &destination, ZabbixForward: forward}
	// Secret scopes are publication metadata. The store can update origins
	// even when the effective definition hash is unchanged.
	scopes := make(map[string][]string)
	runtimeOrigin := ObjectOrigin{Kind: "service", Key: "runtime", SecretMacroScopes: &scopes}
	if c.Meta != nil {
		runtimeOrigin.Fields = c.Meta.Fields
	}
	s.Origins = append(s.Origins, runtimeOrigin)
	for _, rule := range c.Correlations {
		if rule.Meta != nil {
			s.Origins = append(s.Origins, ObjectOrigin{Kind: "correlation", Key: rule.Name, Fields: rule.Meta.Fields})
		}
	}
	for _, t := range c.Templates {
		if t.Meta != nil {
			s.Origins = append(s.Origins, ObjectOrigin{Kind: "template", Key: t.Name, Fields: t.Meta.Fields})
		}
	}
	regex := c.RegularExpressions
	if withHash {
		regex = cloneRegularExpressions(regex)
	}
	zone := c.Timezone
	if zone == "" {
		zone = "UTC"
	}
	if _, err := LoadLocation(zone); err != nil {
		return nil, fmt.Errorf("invalid timezone: %w", err)
	}
	seen := map[string]bool{}
	sources := map[string]string{}
	for _, src := range c.Hosts {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		if src.SourceID == "" && src.PreviousName != "" {
			src.SourceID = "local-host:" + digest([]byte(src.PreviousName))[:32]
		}
		if src.SourceID != "" {
			if prior, exists := sources[src.SourceID]; exists {
				return nil, fmt.Errorf("hosts %s and %s share source_id %s", prior, src.Name, src.SourceID)
			}
			sources[src.SourceID] = src.Name
			if src.StateIdentity == "" && src.DiscoveryParent == 0 && src.DiscoveryIdentity == "" {
				src.StateIdentity = "host/" + digest([]byte(src.SourceID))[:32]
			}
		}
		if err := c.validateTemplateLinks(src); err != nil {
			return nil, err
		}
		h, e := c.expandHostWithRegex(src, regex, true)
		if e != nil {
			return nil, e
		}
		h.Timezone = zone
		if err := c.resolveSecrets(&h, false); err != nil {
			return nil, err
		}
		if h.SemanticsVersion == "" {
			h.SemanticsVersion, e = c.semanticProfile(src)
		}
		if e != nil {
			return nil, e
		}
		if h.SemanticsVersion != "6.0" && h.SemanticsVersion != "7.0" && h.SemanticsVersion != "7.4" {
			return nil, fmt.Errorf("host %s: invalid semantics_version", h.Name)
		}
		if err := c.prepareHostPrototypes(&h, false, 0, new(int), true); err != nil {
			return nil, err
		}
		s.Origins = append(s.Origins, hostOrigins(h, inspectionSecrets(h.Macros, c.secretNames[h.Name]))...)
		clearHostMetadata(&h)
		if h.Name == "" || seen[h.Name] {
			return nil, fmt.Errorf("empty or duplicate host %q", h.Name)
		}
		seen[h.Name] = true
		if err := validateInventory(&h); err != nil {
			return nil, fmt.Errorf("host %s: %w", h.Name, err)
		}
		if err := expandAgentInterfaces(&h); err != nil {
			return nil, fmt.Errorf("host %s: %w", h.Name, err)
		}
		if err := ExpandSNMP(&h, c.Base); err != nil {
			return nil, fmt.Errorf("host %s: %w", h.Name, err)
		}
		if h.Transport == "" {
			h.Transport = "unencrypted"
		}
		if err := validateAgentTLS(h, c.TLS); err != nil {
			return nil, fmt.Errorf("host %s: %w", h.Name, err)
		}
		for _, a := range h.Allowed {
			if net.ParseIP(a) == nil {
				if _, _, e := net.ParseCIDR(a); e != nil {
					return nil, fmt.Errorf("host %s: invalid allowed IP %q", h.Name, a)
				}
			}
		}
		keys := map[string]int{}
		itemSources := map[string]string{}
		inventoryLinks := map[string]string{}
		items := []Item{}
		for _, it := range h.Items {
			if err := c.ctx.Err(); err != nil {
				return nil, err
			}
			bindLocalItemMigrations(&it)
			if it.SourceID != "" {
				if prior, exists := itemSources[it.SourceID]; exists {
					return nil, fmt.Errorf("host %s: duplicate item source_id %q (keys %s and %s)", h.Name, it.SourceID, prior, it.Key)
				}
				itemSources[it.SourceID] = it.Key
			}
			assignItemProfile(&it, h.SemanticsVersion)
			it.OriginalKey = it.Key
			if err := ExpandItem(&it, h.Macros, h.Name, h.MacroPriority); err != nil {
				return nil, fmt.Errorf("host %s key %s: %w", h.Name, it.OriginalKey, err)
			}
			if it.Key == "" || strings.Contains(it.Key, "{$") {
				return nil, fmt.Errorf("host %s: unresolved key %q", h.Name, it.Key)
			}
			if _, ok := keys[it.Key]; ok {
				return nil, fmt.Errorf("host %s: duplicate expanded key %s", h.Name, it.Key)
			}
			if it.Mode == "" {
				it.Mode = "active"
			}
			if it.ValueType == "" {
				it.ValueType = "float"
			}
			if err := prepareItemInventory(&it); err != nil {
				return nil, fmt.Errorf("host %s key %s: %w", h.Name, it.Key, err)
			}
			if it.InventoryLink != "" {
				if prior, exists := inventoryLinks[it.InventoryLink]; exists {
					return nil, fmt.Errorf("host %s: inventory field %s is linked by both %s and %s", h.Name, it.InventoryLink, prior, it.Key)
				}
				inventoryLinks[it.InventoryLink] = it.Key
			}
			if it.Delay == "" {
				it.Delay = "60s"
			}
			if it.Timeout == "" {
				it.Timeout = "3s"
			}
			if it.History == "" {
				it.History = "7d"
			}
			if it.Trends == "" {
				it.Trends = "365d"
			}
			if it.ValueType != "float" && it.ValueType != "uint" {
				it.Trends = "0"
			}
			if it.Mode != "active" && it.Mode != "passive" && it.Mode != "dependent" && it.Mode != "calculated" && it.Mode != "internal" && it.Mode != "nested" && it.Mode != "snmp" && it.Mode != "snmptrap" && it.Mode != "icmp" {
				return nil, fmt.Errorf("host %s key %s: unsupported mode %s", h.Name, it.Key, it.Mode)
			}
			switch it.ValueType {
			case "float", "uint", "text", "log", "string":
			default:
				return nil, fmt.Errorf("host %s key %s: invalid value_type", h.Name, it.Key)
			}
			for index, v := range []string{it.Delay, it.Timeout, it.History, it.Trends} {
				if v == "0" && (index >= 2 || index == 0 && (it.Mode == "dependent" || it.Mode == "nested" || it.Mode == "snmptrap")) {
					continue
				}
				if index == 0 {
					if _, err := ParseInterval(v); err != nil {
						return nil, fmt.Errorf("host %s key %s: %w", h.Name, it.Key, err)
					}
					continue
				}
				d, e := Duration(v)
				if e != nil || d <= 0 {
					return nil, fmt.Errorf("host %s key %s: invalid duration %q", h.Name, it.Key, v)
				}
			}
			if it.Mode == "icmp" {
				if _, err := ICMPEndpoint(h, it); err != nil {
					return nil, err
				}
			}
			if it.Mode == "passive" {
				a, err := AgentForItem(h, it)
				if err != nil {
					return nil, fmt.Errorf("host %s: %w", h.Name, err)
				}
				if a.Address == "" {
					return nil, fmt.Errorf("host %s key %s: passive Agent address required", h.Name, it.Key)
				}
			}
			keys[it.Key] = len(items)
			items = append(items, it)
		}
		h.Items = items
		for _, it := range items {
			walk := map[string]bool{}
			for it.Mode == "dependent" {
				if walk[it.Key] {
					return nil, fmt.Errorf("host %s: dependency cycle", h.Name)
				}
				walk[it.Key] = true
				i, ok := keys[it.Master]
				if !ok {
					return nil, fmt.Errorf("host %s: missing master %s", h.Name, it.Master)
				}
				it = items[i]
			}
		}
		for i := range h.Triggers {
			if err := ExpandTrigger(&h.Triggers[i], h); err != nil {
				return nil, err
			}
		}
		if err := expandDiscoveryTriggers(h.Items, h); err != nil {
			return nil, err
		}

		sort.Slice(h.Items, func(i, j int) bool { return h.Items[i].Key < h.Items[j].Key })
		sort.Slice(h.Triggers, func(i, j int) bool { return h.Triggers[i].ID < h.Triggers[j].ID })
		s.Hosts = append(s.Hosts, h)
	}
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(s.Hosts, func(i, j int) bool { return s.Hosts[i].Name < s.Hosts[j].Name })
	PrepareHostObjects(s)
	if withHash {
		if err := s.computeHash(); err != nil {
			return nil, err
		}
	}
	s.Sensitive = len(c.secrets) > 0
	if len(c.secretNames) > 0 {
		keys := map[string]bool{}
		for host, names := range c.secretNames {
			for key := range names {
				scopes[host] = append(scopes[host], key)
				keys[key] = true
			}
			sort.Strings(scopes[host])
		}
		for key := range keys {
			s.SecretMacroNames = append(s.SecretMacroNames, key)
		}
		sort.Strings(s.SecretMacroNames)
	}
	return s, nil
}
func (c *configPass) expandHost(h Host) (Host, error) {
	return c.expandHostWithRegex(h, c.RegularExpressions, false)
}

func expandDiscoveryTriggers(items []Item, h Host) error {
	for i := range items {
		d := items[i].Discovery
		if d == nil {
			continue
		}
		for j := range d.Triggers {
			if err := ExpandTrigger(&d.Triggers[j], h); err != nil {
				return err
			}
		}
		if err := expandDiscoveryTriggers(d.Prototypes, h); err != nil {
			return err
		}
	}
	return nil
}

func (c *configPass) expandHostWithRegex(h Host, regex map[string][]RegularExpression, share bool) (Host, error) {
	var err error
	h.Macros, err = normalizeMacros(h.Macros)
	if err != nil {
		return h, err
	}
	h.DeclaredMacroKeys = nil
	for key := range h.Macros {
		h.DeclaredMacroKeys = append(h.DeclaredMacroKeys, key)
	}
	sort.Strings(h.DeclaredMacroKeys)
	h.RegularExpressions = regex
	macros, err := normalizeMacros(c.Macros)
	if err != nil {
		return h, err
	}
	priorities := make(map[string]int)
	macroMeta := &Metadata{Fields: map[string][]Location{}}
	if c.Meta != nil {
		for k, v := range c.Meta.Fields {
			if strings.HasPrefix(k, "macros.") {
				macroMeta.Fields[k] = append([]Location(nil), v...)
			}
		}
	}
	for k := range macros {
		priorities[k] = globalMacroPriority
	}
	var items []Item
	var triggers []Trigger
	inheritedTags := Tags{}
	visiting := map[string]bool{}
	done := map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		if visiting[name] {
			return fmt.Errorf("template cycle %s", name)
		}
		if done[name] {
			return nil
		}
		t := c.templates[name]
		if t == nil {
			return fmt.Errorf("host %s: missing template %s", h.Name, name)
		}
		visiting[name] = true
		for _, p := range t.Templates {
			if e := visit(p); e != nil {
				return e
			}
		}
		for k := range t.Macros {
			if t.Meta != nil {
				macroMeta.Fields["macros."+k] = append(macroMeta.Fields["macros."+k], t.Meta.Fields["macros."+k]...)
			}
		}
		inheritedTags = MergeTags(inheritedTags, t.Tags)
		items = mergeItems(items, t.Items)
		names := map[string]string{t.Name: h.Name}
		for _, tr := range t.Triggers {
			tr.Expression = rebindReferences(tr.Expression, names)
			tr.EventName = rebindEventNameReferences(tr.EventName, names)
			tr.Recovery = rebindReferences(tr.Recovery, names)
			tr.Dependencies = append([]string(nil), tr.Dependencies...)
			for i := range tr.Dependencies {
				tr.Dependencies[i] = rebindDependency(tr.Dependencies[i], names)
			}
			triggers = append(triggers, tr)
		}
		delete(visiting, name)
		done[name] = true
		return nil
	}
	for _, t := range h.Templates {
		if e := visit(t); e != nil {
			return h, e
		}
	}
	inherited, err := c.inheritedMacros(h, priorities)
	if err != nil {
		return h, err
	}
	for key, value := range inherited {
		macros[key] = value
	}
	for k, v := range h.Macros {
		macros[k] = v
		delete(priorities, k)
	}
	inheritedTags = MergeTags(inheritedTags, h.Tags)
	h.Tags = inheritedTags
	h.Meta = mergeMeta(macroMeta, h.Meta)
	h.Macros = macros
	h.MacroPriority = priorities
	h.applyInheritedPolicies(items, triggers)
	h.Items = mergeItems(items, h.Items)
	// Template item/prototype objects are shared across hosts until detached here.
	h.Triggers = mergeTriggers(triggers, h.Triggers)
	apiItems, apiTriggers := h.apiItems, h.apiTriggers
	if err := (definitionWalk{}).host(&h); err != nil {
		return Host{}, err
	}
	h = (hostClone{metadata: true, shareRegex: share}).host(h)
	names := make(map[string]string, len(done))
	for name := range done {
		names[name] = h.Name
	}
	for i := range h.Items {
		it := &h.Items[i]
		rebindPrototypeReferences(it.Discovery, names)
		if binding, ok := apiItems[it.Key]; ok && it.SourceID == binding.definition && binding.native != "" {
			it.APISourceID = binding.native
			binding.applyPrototypes(it)
		}
	}

	for i := range h.Triggers {
		tr := &h.Triggers[i]
		if len(names) > 0 {
			tr.Expression = rebindReferences(tr.Expression, names)
			tr.EventName = rebindEventNameReferences(tr.EventName, names)
			tr.Recovery = rebindReferences(tr.Recovery, names)
			for j, dep := range tr.Dependencies {
				tr.Dependencies[j] = rebindDependency(dep, names)
			}
		}
		if binding, ok := apiTriggers[triggerBindingKey(*tr)]; ok && tr.SourceID == binding.definition {
			tr.APISourceID = binding.native
			tr.ID = binding.native
		}
	}
	return h, nil
}

// ExpandTrigger normalizes recovery behavior and expands user macros. Contexts
// containing LLD macros are retained until a discovered row supplies their value.
func ExpandTrigger(t *Trigger, h Host) error {
	if t.ID == "" {
		t.AutoID = true
		sum := sha256.Sum256([]byte(HostIdentity(h) + "\x00" + t.Name))
		t.ID = hex.EncodeToString(sum[:16])
	}
	if !Active(t.Enabled) {
		return nil
	}
	switch t.RecoveryMode {
	case "":
		t.RecoveryMode = "EXPRESSION"
		if t.Recovery != "" {
			t.RecoveryMode = "RECOVERY_EXPRESSION"
		}
	case "EXPRESSION", "0":
		t.RecoveryMode = "EXPRESSION"
	case "RECOVERY_EXPRESSION", "1":
		t.RecoveryMode = "RECOVERY_EXPRESSION"
	case "NONE", "2":
		t.RecoveryMode = "NONE"
	default:
		return fmt.Errorf("trigger %s: unsupported recovery mode", t.Name)
	}
	if t.RecoveryMode == "RECOVERY_EXPRESSION" && t.Recovery == "" {
		return fmt.Errorf("trigger %s: recovery expression required", t.Name)
	}
	switch t.CorrelationMode {
	case "", "0", "DISABLED":
		t.CorrelationMode = "DISABLED"
	case "1", "TAG_VALUE":
		t.CorrelationMode = "TAG_VALUE"
	default:
		return fmt.Errorf("trigger %s: invalid correlation mode", t.Name)
	}
	if t.CorrelationMode == "TAG_VALUE" && t.CorrelationTag == "" {
		return fmt.Errorf("trigger %s: correlation tag required", t.Name)
	}
	var err error
	for _, field := range []*string{&t.Name, &t.EventName} {
		*field, err = ExpandUserProfile(*field, h.Macros, h.SemanticsVersion, h.MacroPriority)
		if err != nil {
			return err
		}
	}
	expand := func(v string) (string, error) {
		return ExpandProfile(v, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
	}
	err = ExpandTriggerExpressions(t, expand)
	if err != nil {
		return fmt.Errorf("host %s trigger %s: %w", h.Name, t.Name, err)
	}
	t.Tags, err = t.Tags.Expand(func(value string) (string, error) {
		return ExpandProfile(value, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
	})
	if err != nil {
		return err
	}
	if t.Severity < 0 || t.Severity > 5 {
		return fmt.Errorf("host %s: invalid trigger severity", h.Name)
	}
	return nil
}
