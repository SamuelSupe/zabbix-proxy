package gateway

import (
	"fmt"
	"io"
	"net/netip"
	"os"
	"sync"
	"time"

	"zabbix-proxy/internal/config"
)

// A cache belongs to its gateway/receiver. Verify identity on both sides of a
// miss so an atomic replacement cannot associate bytes with the wrong inode.
type credentialFiles struct{ entries sync.Map }
type credentialFile struct {
	info     os.FileInfo
	data     string
	cachedAt time.Time
}

const (
	credentialMtimeWindow = 2 * time.Second
	credentialRecheck     = 30 * time.Second
)

func (c *credentialFiles) read(path string, limit int64) (string, error) {
	now := time.Now()
	info, err := os.Stat(path)
	if err != nil {
		c.entries.Delete(path)
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return "", fmt.Errorf("invalid credential file")
	}
	if cached, ok := c.entries.Load(path); ok {
		entry := cached.(credentialFile)
		// A file read close to its mtime may have been rewritten in the same tick.
		if now.Sub(entry.cachedAt) < credentialRecheck &&
			entry.cachedAt.Sub(info.ModTime()) >= credentialMtimeWindow &&
			sameCredentialFile(info, entry.info) {
			return entry.data, nil
		}
	}
	f, err := config.OpenRegularFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", err
	}
	if before.Size() > limit {
		return "", fmt.Errorf("invalid credential file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	after, err := f.Stat()
	if err != nil || int64(len(b)) > limit || !sameCredentialFile(before, after) {
		return "", fmt.Errorf("credential file changed while reading")
	}
	data := string(b)
	c.entries.Store(path, credentialFile{after, data, now})
	return data, nil
}

func sameCredentialFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) &&
		a.Mode() == b.Mode() && fileChangeTime(a) == fileChangeTime(b)
}

type agentHost struct {
	host      *config.Host
	allowed   []netip.Prefix
	responses [2]activeCheckCache
}
type agentHosts struct {
	snap      *config.Snapshot
	byName    map[string]*agentHost
	pskRoutes map[string]agentRoute
}

func (g *Gateway) hostsFor(snap *config.Snapshot) *agentHosts {
	if index := g.hosts.Load(); index != nil && index.snap == snap {
		return index
	}
	g.hostsMu.Lock()
	defer g.hostsMu.Unlock()
	if index := g.hosts.Load(); index != nil && index.snap == snap {
		return index
	}
	index := &agentHosts{snap: snap, byName: make(map[string]*agentHost, len(snap.Hosts)), pskRoutes: make(map[string]agentRoute)}
	for i := range snap.Hosts {
		h := &snap.Hosts[i]
		if _, exists := index.byName[h.Name]; !exists {
			index.byName[h.Name] = &agentHost{host: h, allowed: allowedPrefixes(h.Allowed)}
		}
		if config.Active(h.Enabled) && config.AgentAccepts(*h, "psk") {
			index.pskRoutes[h.Name] = agentRoute{PSKIdentity: h.PSKIdentity, PSKFile: h.PSKFile}
		}
	}
	g.hosts.Store(index)
	return index
}

func allowedPrefixes(values []string) []netip.Prefix {
	var allowed []netip.Prefix
	for _, raw := range values {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			addr, err := netip.ParseAddr(raw)
			if err != nil || addr.Zone() != "" {
				continue
			}
			addr = addr.Unmap()
			p = netip.PrefixFrom(addr, addr.BitLen())
		} else if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		allowed = append(allowed, p)
	}
	return allowed
}
