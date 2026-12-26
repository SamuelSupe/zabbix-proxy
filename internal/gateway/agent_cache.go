package gateway

import (
	"fmt"
	"io"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"zabbix-proxy/internal/config"
)

// A cache belongs to its gateway/receiver. Verify identity on both sides of a
// miss so an atomic replacement cannot associate bytes with the wrong inode.
type credentialFiles struct {
	entries sync.Map
	gen     atomic.Uint64
}
type credentialFile struct {
	info     os.FileInfo
	data     string
	digest   string
	cachedAt time.Time
}

const (
	credentialMtimeWindow = 2 * time.Second
	credentialRecheck     = 30 * time.Second
)

func (c *credentialFiles) delete(path string) {
	if _, loaded := c.entries.LoadAndDelete(path); loaded {
		c.gen.Add(1)
	}
}

func (c *credentialFiles) readEntry(path string, limit int64) (credentialFile, error) {
	now := time.Now()
	info, err := os.Stat(path)
	if err != nil {
		c.delete(path)
		return credentialFile{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		c.delete(path)
		return credentialFile{}, fmt.Errorf("invalid credential file")
	}
	var prev credentialFile
	var hasPrev bool
	if cached, ok := c.entries.Load(path); ok {
		prev, hasPrev = cached.(credentialFile), true
		// A file read close to its mtime may have been rewritten in the same tick.
		if now.Sub(prev.cachedAt) < credentialRecheck &&
			prev.cachedAt.Sub(info.ModTime()) >= credentialMtimeWindow &&
			sameCredentialFile(info, prev.info) {
			return prev, nil
		}
	}
	f, err := config.OpenRegularFile(path)
	if err != nil {
		c.delete(path)
		return credentialFile{}, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		c.delete(path)
		return credentialFile{}, err
	}
	if before.Size() > limit {
		c.delete(path)
		return credentialFile{}, fmt.Errorf("invalid credential file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		c.delete(path)
		return credentialFile{}, err
	}
	after, err := f.Stat()
	if err != nil || int64(len(b)) > limit || !sameCredentialFile(before, after) {
		c.delete(path)
		return credentialFile{}, fmt.Errorf("credential file changed while reading")
	}
	data := string(b)
	digest := prev.digest
	if !hasPrev || data != prev.data {
		digest = pskDigest(data)
		c.gen.Add(1)
	}
	entry := credentialFile{after, data, digest, now}
	c.entries.Store(path, entry)
	return entry, nil
}

func (c *credentialFiles) read(path string, limit int64) (string, error) {
	entry, err := c.readEntry(path, limit)
	return entry.data, err
}

func (c *credentialFiles) readDigest(path string, limit int64) (string, error) {
	entry, err := c.readEntry(path, limit)
	return entry.digest, err
}

func sameCredentialFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) &&
		a.Mode() == b.Mode() && fileChangeTime(a) == fileChangeTime(b)
}

type forwardItemMeta struct {
	key  string
	skip bool
}

type agentHost struct {
	host             *config.Host
	allowed          []netip.Prefix
	responses        [2]activeCheckCache
	forwardItemsOnce sync.Once
	forwardItems     map[int64]forwardItemMeta
}

func (a *agentHost) forwardItemIndex() map[int64]forwardItemMeta {
	a.forwardItemsOnce.Do(func() {
		index := make(map[int64]forwardItemMeta, len(a.host.Items))
		for _, item := range a.host.Items {
			if item.Mode != "active" || !config.Active(item.Enabled) {
				continue
			}
			key := item.OriginalKey
			if key == "" {
				key = item.Key
			}
			index[item.ID] = forwardItemMeta{key: key, skip: item.HostObjectItem}
		}
		a.forwardItems = index
	})
	return a.forwardItems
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
