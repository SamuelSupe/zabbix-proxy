package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const secretMarker = "\x00zabbix-secret:"

type SecretReference struct {
	File  string `yaml:"file" json:"file,omitempty"`
	Env   string `yaml:"env" json:"env,omitempty"`
	Vault string `yaml:"vault" json:"vault,omitempty"`
}
type Vault struct {
	Provider  string `yaml:"provider" json:"provider"`
	URL       string `yaml:"url" json:"url"`
	Prefix    string `yaml:"prefix" json:"prefix,omitempty"`
	TokenFile string `yaml:"token_file" json:"token_file,omitempty"`
	Namespace string `yaml:"namespace" json:"namespace,omitempty"`
	CA        string `yaml:"ca" json:"ca,omitempty"`
	Cert      string `yaml:"cert" json:"cert,omitempty"`
	Key       string `yaml:"key" json:"key,omitempty"`
}

func importedMacro(kind, value string) string {
	switch kind {
	case "1", "SECRET_TEXT":
		return secretMarker + "text"
	case "2", "VAULT":
		return secretMarker + "vault:" + value
	}
	return value
}
func (c *Config) secretFile(path string) (string, error) {
	resolve(c.Base, &path)
	body, err := ReadRegularFile(path, 1<<20)
	if err != nil {
		return "", fmt.Errorf("cannot read secret file (regular file, maximum 1 MiB)")
	}
	if c.Files == nil {
		c.Files = map[string]string{}
	}
	c.Files[path] = digest(body)
	return strings.TrimRight(string(body), "\r\n"), nil
}
func (c *Config) resolveSecrets(h *Host, cache map[string]string) error {
	type scopedReference struct {
		ref  SecretReference
		host bool
	}
	references := make(map[string]scopedReference)
	for key, reference := range c.SecretMacros {
		macro := key
		hostMacro, specific := strings.CutPrefix(key, h.Name+"/")
		if specific {
			macro = hostMacro
		} else if !strings.HasPrefix(key, "{$") {
			continue
		}
		macro, err := canonicalMacroKey(macro)
		if err != nil {
			return err
		}
		if previous, exists := references[macro]; exists {
			if previous.host == specific && previous.ref != reference {
				return fmt.Errorf("conflicting secret references for macro %s", macro)
			}
			if previous.host {
				continue
			}
		}
		references[macro] = scopedReference{ref: reference, host: specific}
	}
	if len(references) != 0 {
		var err error
		h.Macros, err = normalizeMacros(h.Macros)
		if err != nil {
			return err
		}
	}
	for macro, reference := range references {
		if _, ok := h.Macros[macro]; !ok {
			h.Macros[macro] = secretMarker + "text"
			if h.MacroPriority != nil && !reference.host {
				h.MacroPriority[macro] = globalMacroPriority
			}
		}
		if reference.host {
			delete(h.MacroPriority, macro)
		}
	}
	for key, value := range h.Macros {
		scoped, explicit := references[key]
		reference := scoped.ref
		if !explicit && !strings.HasPrefix(value, secretMarker) {
			continue
		}
		if !explicit {
			if !strings.HasPrefix(value, secretMarker+"vault:") {
				return fmt.Errorf("host %s secret macro %s requires a local value or secret_macros reference", h.Name, key)
			}
			reference.Vault = strings.TrimPrefix(value, secretMarker+"vault:")
		}
		encoded, _ := json.Marshal(reference)
		cached, ok := cache[string(encoded)]
		if !ok {
			sources := 0
			for _, source := range []string{reference.File, reference.Env, reference.Vault} {
				if source != "" {
					sources++
				}
			}
			if sources != 1 {
				return fmt.Errorf("secret macro %s requires exactly one file, env or vault source", key)
			}
			var err error
			switch {
			case reference.File != "":
				cached, err = c.secretFile(reference.File)
			case reference.Env != "":
				var found bool
				cached, found = os.LookupEnv(reference.Env)
				if !found {
					err = fmt.Errorf("environment variable is unavailable")
				}
			case reference.Vault != "":
				cached, err = c.vaultSecret(reference.Vault)
			}
			if err != nil {
				return fmt.Errorf("host %s secret macro %s: %w", h.Name, key, err)
			}
			cache[string(encoded)] = cached
		}
		h.Macros[key] = cached
		c.ResolvedSecrets = append(c.ResolvedSecrets, cached)
	}

	return nil
}
func (c *Config) vaultSecret(reference string) (string, error) {
	if c.Vault == nil {
		return "", fmt.Errorf("vault is not configured")
	}
	v := *c.Vault
	endpoint, err := url.Parse(v.URL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.Scheme != "https" && endpoint.Scheme != "http" {
		return "", fmt.Errorf("invalid vault endpoint")
	}
	index := strings.LastIndexByte(reference, ':')
	if index < 1 || index == len(reference)-1 {
		return "", fmt.Errorf("vault macro requires path-or-query:key")
	}
	path, field := reference[:index], reference[index+1:]
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if v.CA != "" {
		path := v.CA
		resolve(c.Base, &path)
		pem, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("cannot read vault CA")
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return "", fmt.Errorf("invalid vault CA")
		}
		tlsConfig.RootCAs = pool
	}
	if v.Cert != "" || v.Key != "" {
		resolve(c.Base, &v.Cert)
		resolve(c.Base, &v.Key)
		cert, err := tls.LoadX509KeyPair(v.Cert, v.Key)
		if err != nil {
			return "", fmt.Errorf("cannot load vault client certificate")
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}
	prefix := v.Prefix
	switch strings.ToLower(v.Provider) {
	case "hashicorp", "":
		if prefix == "" {
			prefix = "/v1/secret/data/"
		}
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + prefix + path
	case "cyberark":
		if prefix == "" {
			prefix = "/AIMWebService/api/Accounts?"
		}
		relative, err := url.Parse(prefix + path)
		if err != nil || relative.IsAbs() {
			return "", fmt.Errorf("invalid CyberArk query")
		}
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + relative.Path
		endpoint.RawQuery = relative.RawQuery
	default:
		return "", fmt.Errorf("vault provider must be hashicorp or cyberark")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", fmt.Errorf("invalid vault request")
	}
	request.Header.Set("Content-Type", "application/json")
	if v.TokenFile != "" {
		token, err := c.secretFile(v.TokenFile)
		if err != nil {
			return "", err
		}
		request.Header.Set("X-Vault-Token", token)
	}
	if v.Namespace != "" {
		request.Header.Set("X-Vault-Namespace", v.Namespace)
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig, Proxy: http.ProxyFromEnvironment}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("vault request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return "", fmt.Errorf("vault returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return "", fmt.Errorf("invalid vault response size")
	}
	var data map[string]any
	if json.Unmarshal(body, &data) != nil {
		return "", fmt.Errorf("invalid vault JSON")
	}
	if strings.ToLower(v.Provider) != "cyberark" {
		outer, ok := data["data"].(map[string]any)
		if !ok {
			return "", fmt.Errorf("vault response has no data")
		}
		data, ok = outer["data"].(map[string]any)
		if !ok {
			return "", fmt.Errorf("vault response is not KV v2")
		}
	}
	value, ok := data[field].(string)
	if !ok {
		return "", fmt.Errorf("vault field is missing or not text")
	}
	return value, nil
}
