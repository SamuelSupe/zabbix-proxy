package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
)

const consoleCookie = "zabbix_console"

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
		consoleError(w, 401, fmt.Errorf("管理员令牌不正确"))
		return
	}
	nonce := make([]byte, 16)
	if _, err = rand.Read(nonce); err != nil {
		consoleError(w, 503, err)
		return
	}
	value := strconv.FormatInt(time.Now().Add(8*time.Hour).Unix(), 10) + "." + hex.EncodeToString(nonce)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	value += "." + hex.EncodeToString(mac.Sum(nil))
	http.SetCookie(w, &http.Cookie{Name: consoleCookie, Value: value, Path: "/console/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || strings.HasPrefix(g.Config.Console.Origin, "https://"), MaxAge: 8 * 3600})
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
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expires < time.Now().Unix() {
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
