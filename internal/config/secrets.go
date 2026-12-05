package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"slices"
	"strings"
	"time"
	"unicode"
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
	hash := digest(body)
	dependencyMu.Lock()
	defer dependencyMu.Unlock()
	if c.Files == nil {
		c.Files = map[string]string{}
	}
	c.Files[path] = hash
	return strings.TrimRight(string(body), "\r\n"), nil
}
func (c *configPass) resolveSecrets(h *Host, inspect bool) error {
	return c.resolveSecretsScoped(h, inspect, true, true)
}

func (c *configPass) resolveSecretsScoped(h *Host, inspect, injectGlobals, injectHost bool) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	if inspect {
		for i := range h.SNMPInterfaces {
			iface := &h.SNMPInterfaces[i]
			for _, field := range []*string{&iface.Community, &iface.AuthPassphrase, &iface.PrivPassphrase} {
				if *field != "" {
					*field = "<redacted>"
				}
			}
		}
	}
	type scopedReference struct {
		ref  SecretReference
		host bool
	}
	globalRefs := make(map[string]SecretReference)
	hostRefs := make(map[string]SecretReference)
	for _, key := range slices.Sorted(maps.Keys(c.SecretMacros)) {
		reference := c.SecretMacros[key]
		if strings.HasPrefix(key, "{$") {
			macro, err := canonicalMacroKey(key)
			if err != nil {
				return err
			}
			if previous, exists := globalRefs[macro]; exists && previous != reference {
				return fmt.Errorf("conflicting secret references for macro %s", macro)
			}
			globalRefs[macro] = reference
			continue
		}
		hostPart, macroPart, hasSlash := strings.Cut(key, "/")
		if !hasSlash || hostPart == "" || !strings.HasPrefix(macroPart, "{$") {
			return fmt.Errorf("invalid secret_macros key %q", key)
		}
		macro, err := canonicalMacroKey(macroPart)
		if err != nil {
			return err
		}
		if hostPart != h.Name {
			continue
		}
		if previous, exists := hostRefs[macro]; exists && previous != reference {
			return fmt.Errorf("conflicting secret references for macro %s", macro)
		}
		hostRefs[macro] = reference
	}
	references := make(map[string]scopedReference, len(globalRefs)+len(hostRefs))
	for macro, ref := range globalRefs {
		references[macro] = scopedReference{ref: ref, host: false}
	}
	for macro, ref := range hostRefs {
		references[macro] = scopedReference{ref: ref, host: true}
	}
	if len(references) != 0 {
		var err error
		h.Macros, err = normalizeMacros(h.Macros)
		if err != nil {
			return err
		}
	}
	for macro, reference := range references {
		if reference.host && !injectHost || !reference.host && !injectGlobals {
			continue
		}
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
		if explicit && !strings.HasPrefix(value, secretMarker) {
			if scoped.host && !injectHost || !scoped.host && !injectGlobals {
				explicit = false
			}
		}
		reference := scoped.ref
		if inspect && (explicit || strings.HasPrefix(value, secretMarker) || SensitiveMacroName(key)) {
			h.Macros[key] = "<redacted>"
			continue
		}
		if !explicit && !strings.HasPrefix(value, secretMarker) {
			continue
		}
		if !explicit {
			if !strings.HasPrefix(value, secretMarker+"vault:") {
				return fmt.Errorf("host %s secret macro %s requires a local value or secret_macros reference", h.Name, key)
			}
			reference.Vault = strings.TrimPrefix(value, secretMarker+"vault:")
		}
		if err := c.failures[reference]; err != nil {
			return fmt.Errorf("host %s secret macro %s: %w", h.Name, key, err)
		}
		cached, ok := c.secrets[reference]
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
				if c.ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					if c.failures == nil {
						c.failures = make(map[SecretReference]error)
					}
					c.failures[reference] = err
				}
				return fmt.Errorf("host %s secret macro %s: %w", h.Name, key, err)
			}
			c.secrets[reference] = cached
		}
		h.Macros[key] = cached
		if !ok || !c.loggedMacros[key] {
			dependencyMu.Lock()
			c.ResolvedSecrets = append(c.ResolvedSecrets, cached)
			dependencyMu.Unlock()
		}
		c.loggedMacros[key] = true
		if c.secretNames[h.Name] == nil {
			c.secretNames[h.Name] = map[string]bool{}
		}
		c.secretNames[h.Name][key] = true
	}

	return nil
}
func (c *configPass) vaultSecret(reference string) (string, error) {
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
	prefix := v.Prefix
	switch strings.ToLower(v.Provider) {
	case "hashicorp", "":
		if prefix == "" {
			prefix = "/v1/secret/data/"
		}
		base := pathpkg.Join("/", endpoint.Path, prefix)
		if strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\%") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
			return "", fmt.Errorf("invalid Vault secret path")
		}
		for _, segment := range strings.Split(path, "/") {
			if segment == ".." {
				return "", fmt.Errorf("invalid Vault secret path")
			}
		}
		endpoint.Path = pathpkg.Join(base, path)
		if endpoint.Path == base || !strings.HasPrefix(endpoint.Path, strings.TrimRight(base, "/")+"/") {
			return "", fmt.Errorf("invalid Vault secret path")
		}
		endpoint.RawPath = ""
	case "cyberark":
		if prefix == "" {
			prefix = "/AIMWebService/api/Accounts?"
		}
		relative, err := url.Parse(prefix + path)
		if err != nil || relative.IsAbs() || relative.Host != "" || relative.Fragment != "" ||
			strings.Contains(prefix+path, "#") || strings.IndexFunc(prefix+path, unicode.IsControl) >= 0 ||
			strings.IndexFunc(relative.Path, unicode.IsControl) >= 0 || strings.Contains(relative.Path, "\\") {
			return "", fmt.Errorf("invalid CyberArk query")
		}
		query, err := url.QueryUnescape(relative.RawQuery)
		if err != nil || strings.IndexFunc(query, unicode.IsControl) >= 0 {
			return "", fmt.Errorf("invalid CyberArk query")
		}
		for _, segment := range strings.Split(relative.Path, "/") {
			if segment == ".." {
				return "", fmt.Errorf("invalid CyberArk query")
			}
		}
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + relative.Path
		endpoint.RawQuery = relative.RawQuery
	default:
		return "", fmt.Errorf("vault provider must be hashicorp or cyberark")
	}
	if c.vaultFailure != nil {
		return "", c.vaultFailure
	}
	if c.client == nil {
		if err := c.openVaultClient(v); err != nil {
			c.vaultFailure = err
			return "", err
		}
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", fmt.Errorf("invalid vault request")
	}
	request.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		request.Header.Set("X-Vault-Token", c.token)
	}
	if v.Namespace != "" {
		request.Header.Set("X-Vault-Namespace", v.Namespace)
	}
	response, err := c.client.Do(request)
	if err != nil {
		if err := c.ctx.Err(); err != nil {
			return "", err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if errors.Is(err, context.Canceled) {
				return "", context.Canceled
			}
			return "", context.DeadlineExceeded
		}
		c.vaultFailure = fmt.Errorf("vault request failed")
		return "", c.vaultFailure
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		err := fmt.Errorf("vault returned HTTP %d", response.StatusCode)
		if response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests {
			c.vaultFailure = err
		}
		return "", err
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		if c.ctx.Err() != nil {
			return "", c.ctx.Err()
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		c.vaultFailure = fmt.Errorf("cannot read vault response")
		return "", c.vaultFailure
	}
	if len(body) > 1<<20 {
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

func (c *configPass) openVaultClient(v Vault) error {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if v.CA != "" {
		path := v.CA
		resolve(c.Base, &path)
		pem, err := ReadRegularFile(path, 1<<20)
		if err != nil {
			return fmt.Errorf("cannot read vault CA")
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("invalid vault CA")
		}
		tlsConfig.RootCAs = pool
	}
	if v.Cert != "" || v.Key != "" {
		resolve(c.Base, &v.Cert)
		resolve(c.Base, &v.Key)
		certPEM, err := ReadRegularFile(v.Cert, 1<<20)
		if err != nil {
			return fmt.Errorf("cannot read vault client certificate")
		}
		keyPEM, err := ReadRegularFile(v.Key, 1<<20)
		if err != nil {
			return fmt.Errorf("cannot read vault client key")
		}
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return fmt.Errorf("cannot load vault client certificate")
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}
	if v.TokenFile != "" {
		token, err := c.secretFile(v.TokenFile)
		if err != nil {
			return err
		}
		c.token = token
	}
	c.client = &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig, Proxy: http.ProxyFromEnvironment, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return nil
}

// SensitiveMacroName identifies common inline credential macros in inspection views.
func SensitiveMacroName(name string) bool {
	name = strings.ToUpper(name)
	for _, part := range []string{"PASSWORD", "PASSWD", "PASSPHRASE", "SECRET", "TOKEN", "PRIVATE_KEY", "COMMUNITY", "PSK"} {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
}
