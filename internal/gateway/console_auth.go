package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"zabbix-proxy/internal/config"
)

const (
	consoleCookie            = "zabbix_console"
	consoleSessionTTL        = 8 * time.Hour
	consoleLoginWindow       = time.Minute
	consoleLoginMaxFailures  = 10
	consoleMaxTrackedClients = 1024
	consoleMaxRevokedTokens  = 4096
)

type consoleAuthState struct {
	mu          sync.Mutex
	revoked     map[string]int64
	minIssuedAt int64
	failures    map[string][]int64
}

func consoleClientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil || host == "" {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

func (g *Gateway) consoleLoginLimited(client string, now int64) bool {
	cutoff := now - int64(consoleLoginWindow/time.Second)
	g.consoleAuth.mu.Lock()
	defer g.consoleAuth.mu.Unlock()
	if g.consoleAuth.failures == nil {
		return false
	}
	times := g.consoleAuth.failures[client]
	kept := times[:0]
	for _, ts := range times {
		if ts > cutoff {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(g.consoleAuth.failures, client)
		return false
	}
	g.consoleAuth.failures[client] = kept
	return len(kept) >= consoleLoginMaxFailures
}

func (g *Gateway) recordConsoleLoginFailure(client string, now int64) {
	cutoff := now - int64(consoleLoginWindow/time.Second)
	g.consoleAuth.mu.Lock()
	defer g.consoleAuth.mu.Unlock()
	if g.consoleAuth.failures == nil {
		g.consoleAuth.failures = make(map[string][]int64)
	}
	if len(g.consoleAuth.failures) >= consoleMaxTrackedClients {
		for k, times := range g.consoleAuth.failures {
			kept := times[:0]
			for _, ts := range times {
				if ts > cutoff {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(g.consoleAuth.failures, k)
			} else {
				g.consoleAuth.failures[k] = kept
			}
		}
		if len(g.consoleAuth.failures) >= consoleMaxTrackedClients {
			clear(g.consoleAuth.failures)
		}
	}
	times := g.consoleAuth.failures[client]
	kept := times[:0]
	for _, ts := range times {
		if ts > cutoff {
			kept = append(kept, ts)
		}
	}
	g.consoleAuth.failures[client] = append(kept, now)
}

func (g *Gateway) clearConsoleLoginFailures(client string) {
	g.consoleAuth.mu.Lock()
	delete(g.consoleAuth.failures, client)
	g.consoleAuth.mu.Unlock()
}

func (g *Gateway) revokeConsoleSession(r *http.Request) {
	cookie, err := r.Cookie(consoleCookie)
	if err != nil {
		return
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 3 {
		return
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	now := time.Now().Unix()
	if err != nil || expires < now {
		return
	}
	g.consoleAuth.mu.Lock()
	defer g.consoleAuth.mu.Unlock()
	if g.consoleAuth.revoked == nil {
		g.consoleAuth.revoked = make(map[string]int64)
	}
	if len(g.consoleAuth.revoked) >= consoleMaxRevokedTokens {
		for nonce, exp := range g.consoleAuth.revoked {
			if exp < now {
				delete(g.consoleAuth.revoked, nonce)
			}
		}
		if len(g.consoleAuth.revoked) >= consoleMaxRevokedTokens {
			// Bound revocation memory by invalidating all sessions issued up to now.
			clear(g.consoleAuth.revoked)
			if now > g.consoleAuth.minIssuedAt {
				g.consoleAuth.minIssuedAt = now
			}
			return
		}
	}
	g.consoleAuth.revoked[parts[1]] = expires
}

func (g *Gateway) isConsoleSessionRevoked(nonce string, expires, now int64) bool {
	issuedAt := expires - int64(consoleSessionTTL/time.Second)
	g.consoleAuth.mu.Lock()
	defer g.consoleAuth.mu.Unlock()
	if g.consoleAuth.minIssuedAt > 0 && issuedAt <= g.consoleAuth.minIssuedAt {
		return true
	}
	if exp, ok := g.consoleAuth.revoked[nonce]; ok {
		if exp >= now {
			return true
		}
		delete(g.consoleAuth.revoked, nonce)
	}
	return false
}

func consoleKey(path string) ([]byte, error) {
	b, err := config.ReadRegularFile(path, 8192)
	if err != nil {
		return nil, fmt.Errorf("cannot read console token file")
	}
	b = []byte(strings.TrimSpace(string(b)))
	if len(b) < 24 || len(b) > 4096 {
		return nil, fmt.Errorf("console token must contain 24 to 4096 bytes")
	}
	sum := sha256.Sum256(b)
	return sum[:], nil
}
func consoleJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
func consoleError(w http.ResponseWriter, status int, err error) {
	consoleJSON(w, status, map[string]any{"error": err.Error()})
}
func (g *Gateway) consoleOrigin(r *http.Request) bool {
	if g.Config.Console.Origin != "" {
		return r.Header.Get("Origin") == g.Config.Console.Origin
	}
	u, err := url.Parse(r.Header.Get("Origin"))
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil && u.Scheme == scheme && u.Host == r.Host && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}
func (g *Gateway) consoleSession(w http.ResponseWriter, r *http.Request) {
	if !g.consoleOrigin(r) {
		consoleError(w, 403, fmt.Errorf("same-origin request required"))
		return
	}
	now := time.Now()
	client := consoleClientKey(r)
	if g.consoleLoginLimited(client, now.Unix()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(consoleLoginWindow/time.Second)))
		consoleError(w, 429, fmt.Errorf("登录尝试过于频繁，请稍后再试"))
		return
	}
	key, err := consoleKey(g.Config.Console.TokenFile)
	if err != nil {
		consoleError(w, 503, err)
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
		consoleError(w, 400, fmt.Errorf("invalid login request"))
		return
	}
	actual := sha256.Sum256([]byte(strings.TrimSpace(body.Token)))
	if subtle.ConstantTimeCompare(key, actual[:]) != 1 {
		g.recordConsoleLoginFailure(client, now.Unix())
		consoleError(w, 401, fmt.Errorf("管理员令牌不正确"))
		return
	}
	g.clearConsoleLoginFailures(client)
	nonce := make([]byte, 16)
	if _, err = rand.Read(nonce); err != nil {
		consoleError(w, 503, err)
		return
	}
	value := strconv.FormatInt(now.Add(consoleSessionTTL).Unix(), 10) + "." + hex.EncodeToString(nonce)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	value += "." + hex.EncodeToString(mac.Sum(nil))
	http.SetCookie(w, &http.Cookie{Name: consoleCookie, Value: value, Path: "/console/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || strings.HasPrefix(g.Config.Console.Origin, "https://"), MaxAge: int(consoleSessionTTL / time.Second)})
	consoleJSON(w, 200, map[string]bool{"authenticated": true})
}
func (g *Gateway) consoleAuthenticated(r *http.Request) bool {
	cookie, err := r.Cookie(consoleCookie)
	if err != nil {
		return false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 3 {
		return false
	}
	now := time.Now().Unix()
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expires < now {
		return false
	}
	if g.isConsoleSessionRevoked(parts[1], expires, now) {
		return false
	}
	key, err := consoleKey(g.Config.Console.TokenFile)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	signed, err := hex.DecodeString(parts[2])
	return err == nil && hmac.Equal(mac.Sum(nil), signed)
}

func validateConsoleOrigin(origin string) error {
	if origin == "" {
		return nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("console.origin must be an exact HTTP(S) origin without path")
	}
	return nil
}
