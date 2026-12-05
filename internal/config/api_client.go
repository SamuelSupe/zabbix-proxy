package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

func validateAPIURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("Zabbix API 地址必须为不含凭据或查询参数的 http(s) URL")
	}
	return nil
}

func (a API) Validate() error {
	if err := validateAPIURL(a.URL); err != nil {
		return err
	}
	if a.TokenFile == "" {
		return fmt.Errorf("zabbix_api.token_file is required")
	}
	if len(a.Hosts) == 0 {
		return fmt.Errorf("zabbix_api.hosts must explicitly select hosts")
	}
	seen := map[string]bool{}
	for _, host := range a.Hosts {
		if strings.TrimSpace(host) == "" || host != strings.TrimSpace(host) || seen[host] {
			return fmt.Errorf("zabbix_api.hosts contains an empty or duplicate host")
		}
		seen[host] = true
	}
	duration, err := Duration(a.Interval)
	if err != nil || duration < time.Second {
		return fmt.Errorf("zabbix_api.interval must be at least 1s")
	}
	return nil
}

func ValidateAPIToken(token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 4096 || strings.ContainsFunc(token, unicode.IsSpace) || strings.ContainsFunc(token, unicode.IsControl) {
		return "", fmt.Errorf("Zabbix API Token 不能为空，且不得包含空白或控制字符（最多 4096 字节）")
	}
	return token, nil
}
func ReadAPIToken(path string) (string, error) {
	body, err := ReadRegularFile(path, 8192)
	if err != nil {
		return "", fmt.Errorf("无法读取 Zabbix API Token 文件")
	}
	return ValidateAPIToken(string(body))
}

type apiClient struct {
	endpoint, token, version string
	http                     *http.Client
}

func newAPIClient(ctx context.Context, a API, token string) (*apiClient, error) {
	if err := validateAPIURL(a.URL); err != nil {
		return nil, err
	}
	token, err := ValidateAPIToken(token)
	if err != nil {
		return nil, err
	}
	client := &apiClient{endpoint: a.URL, token: token, http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if err = client.call(ctx, "apiinfo.version", map[string]any{}, &client.version); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(client.version, "6.0.") && !strings.HasPrefix(client.version, "7.0.") && !strings.HasPrefix(client.version, "7.4.") {
		return nil, fmt.Errorf("unsupported Zabbix API version %s", client.version)
	}
	return client, nil
}
func (c *apiClient) call(ctx context.Context, method string, params, out any) error {
	body := map[string]any{"jsonrpc": "2.0", "method": method, "params": params, "id": 1}
	if method != "apiinfo.version" && !strings.HasPrefix(c.version, "7.4.") {
		body["auth"] = c.token
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("invalid Zabbix API URL")
	}
	req.Header.Set("Content-Type", "application/json-rpc")
	if method != "apiinfo.version" && strings.HasPrefix(c.version, "7.4.") {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.http.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("Zabbix API transport failed")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Errorf("Zabbix API HTTP %d", response.StatusCode)
	}
	payload, err = io.ReadAll(io.LimitReader(response.Body, (64<<20)+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("Zabbix API response read failed")
	}
	if len(payload) > 64<<20 {
		return fmt.Errorf("Zabbix API response exceeds 64 MiB")
	}
	var result struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err = json.Unmarshal(payload, &result); err != nil {
		return fmt.Errorf("invalid Zabbix API JSON response")
	}
	if result.Error != nil {
		return fmt.Errorf("Zabbix API %s failed (%d): %s", method, result.Error.Code, strings.ReplaceAll(result.Error.Message, c.token, "[redacted]"))
	}
	if err = json.Unmarshal(result.Result, out); err != nil {
		return fmt.Errorf("invalid Zabbix API %s result", method)
	}
	return nil
}

type APIHost struct {
	ID     string `json:"hostid"`
	Host   string `json:"host"`
	Name   string `json:"name"`
	Status string `json:"status"`
}
type APIProbe struct {
	Version   string    `json:"version"`
	URL       string    `json:"url"`
	Hosts     []APIHost `json:"hosts"`
	Truncated bool      `json:"truncated"`
}

// ProbeAPI checks read permissions and lists a bounded, searchable set of hosts.
// Full template/global-configuration permissions are checked by the publication preview.
func ProbeAPI(ctx context.Context, a API, token, query string) (APIProbe, error) {
	var out APIProbe
	if len(query) > 1024 {
		return out, fmt.Errorf("主机搜索条件过长")
	}
	client, err := newAPIClient(ctx, a, token)
	if err != nil {
		return out, err
	}
	params := map[string]any{"output": []string{"hostid", "host", "name", "status"}, "sortfield": "host", "sortorder": "ASC", "limit": 201}
	if query = strings.TrimSpace(query); query != "" {
		params["search"] = map[string]string{"host": query}
	}
	if err = client.call(ctx, "host.get", params, &out.Hosts); err != nil {
		return out, err
	}
	out.Version, out.URL = client.version, a.URL
	out.Truncated = len(out.Hosts) > 200
	if out.Truncated {
		out.Hosts = out.Hosts[:200]
	}
	if out.Hosts == nil {
		out.Hosts = []APIHost{}
	}
	return out, nil
}
