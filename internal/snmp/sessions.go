package snmp

import (
	"container/list"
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
	mu    sync.Mutex
	idle  map[[32]byte]*list.Element
	order list.List
}

const (
	maxIdleSessions = 1024
	idleSessionTTL  = time.Minute
)

type idleSession struct {
	id     [32]byte
	client *gosnmp.GoSNMP
	since  time.Time
}

func sessionIdentity(x *gosnmp.GoSNMP) [32]byte {
	security := x.SecurityParameters.(*gosnmp.UsmSecurityParameters)
	return sha256.Sum256(fmt.Appendf(nil, "%q/%d/%q/%d/%d/%q/%q/%d/%d/%d/%q/%q",
		x.Target, x.Port, x.Transport, x.Retries, x.MaxRepetitions, x.ContextName, security.UserName,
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
	c.pruneIdle(time.Now())
	if entry := c.idle[id]; entry != nil {
		session := c.remove(entry)
		session.Context = candidate.Context
		session.Timeout = candidate.Timeout
		return session
	}
	return candidate
}

func (c *Collector) release(client *gosnmp.GoSNMP, id [32]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.pruneIdle(now)
	if client.Conn == nil {
		return
	}
	client.Context = context.Background()
	if c.idle == nil {
		c.idle = make(map[[32]byte]*list.Element)
	}
	if prior := c.idle[id]; prior != nil {
		c.remove(prior).Close()
	} else if len(c.idle) >= maxIdleSessions {
		c.remove(c.order.Back()).Close()
	}
	c.idle[id] = c.order.PushFront(idleSession{id, client, now})
}

func (c *Collector) remove(entry *list.Element) *gosnmp.GoSNMP {
	session := c.order.Remove(entry).(idleSession)
	delete(c.idle, session.id)
	return session.client
}

func (c *Collector) pruneIdle(now time.Time) {
	for entry := c.order.Back(); entry != nil && now.Sub(entry.Value.(idleSession).since) >= idleSessionTTL; entry = c.order.Back() {
		c.remove(entry).Close()
	}
}

// PruneIdle releases expired sessions without starting a background reaper.
func (c *Collector) PruneIdle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneIdle(time.Now())
}

func (c *Collector) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.order.Len() > 0 {
		c.remove(c.order.Back()).Close()
	}
}
