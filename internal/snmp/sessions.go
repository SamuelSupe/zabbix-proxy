package snmp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/gosnmp/gosnmp"
)

// Collector keeps a bounded set of exclusive SNMPv3 connections so polling the
// same device can reuse its authoritative engine and localized USM keys.
type Collector struct {
	mu   sync.Mutex
	idle map[[32]byte]idleSession
}

type idleSession struct {
	client *gosnmp.GoSNMP
	since  time.Time
}

func sessionIdentity(x *gosnmp.GoSNMP) [32]byte {
	security := x.SecurityParameters.(*gosnmp.UsmSecurityParameters)
	return sha256.Sum256(fmt.Appendf(nil, "%q/%d/%q/%d/%d/%d/%q/%q/%d/%d/%d/%q/%q",
		x.Target, x.Port, x.Transport, x.Timeout, x.Retries, x.MaxRepetitions, x.ContextName, security.UserName,
		x.MsgFlags, security.AuthenticationProtocol, security.PrivacyProtocol, security.AuthenticationPassphrase, security.PrivacyPassphrase))
}

// gosnmp redials on TCP EOF and replaces Conn on the request goroutine.
// Each cancellation callback owns a fixed socket, including across redials.
func watchSession(x *gosnmp.GoSNMP) func() bool {
	conn := x.Conn
	watch := func(c net.Conn) func() bool {
		return context.AfterFunc(x.Context, func() { c.Close() })
	}
	stop := watch(conn)
	retried := false
	x.OnRetry = func(_ *gosnmp.GoSNMP) {
		retried = true
		if x.Conn != conn && x.Conn != nil {
			stop()
			conn.Close()
			conn = x.Conn
			stop = watch(conn)
		}
	}
	return func() bool {
		stopped := stop()
		if conn != x.Conn {
			conn.Close()
		}
		x.OnRetry = nil
		return stopped && !retried
	}
}

func (c *Collector) borrow(candidate *gosnmp.GoSNMP, id [32]byte) *gosnmp.GoSNMP {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session, ok := c.idle[id]; ok {
		delete(c.idle, id)
		if session.client.Conn != nil && time.Since(session.since) < time.Minute {
			session.client.Context = candidate.Context
			return session.client
		}
		session.client.Close()
	}
	return candidate
}

func (c *Collector) release(client *gosnmp.GoSNMP, id [32]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if client.Conn == nil {
		return
	}
	client.Context = context.Background()
	if c.idle == nil {
		c.idle = make(map[[32]byte]idleSession)
	}
	if prior, ok := c.idle[id]; ok {
		prior.client.Close()
	} else if len(c.idle) >= 64 {
		var oldest [32]byte
		var since time.Time
		for key, session := range c.idle {
			if since.IsZero() || session.since.Before(since) {
				oldest, since = key, session.since
			}
		}
		c.idle[oldest].client.Close()
		delete(c.idle, oldest)
	}
	c.idle[id] = idleSession{client, time.Now()}
}

func (c *Collector) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, session := range c.idle {
		session.client.Close()
	}
	clear(c.idle)
}
