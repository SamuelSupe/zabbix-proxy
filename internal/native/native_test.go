package native

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTLSRevocationListRejectsRevokedPeer(t *testing.T) {
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, SubjectKeyId: []byte{1, 2, 3}}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, body []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: body}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	caPath := write("ca.pem", "CERTIFICATE", caDER)
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := write("key.pem", "EC PRIVATE KEY", keyDER)
	leaf := func(serial int64) string {
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: fmt.Sprint("peer-", serial)}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, cert, ca, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return write(fmt.Sprintf("leaf-%d.pem", serial), "CERTIFICATE", der)
	}
	serverCert, validCert, revokedCert := leaf(2), leaf(3), leaf(4)
	crlDER, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{Number: big.NewInt(1), ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(time.Hour), RevokedCertificateEntries: []x509.RevocationListEntry{{SerialNumber: big.NewInt(4), RevocationTime: now.Add(-time.Minute)}}}, ca, key)
	if err != nil {
		t.Fatal(err)
	}
	crlPath := write("revocations.pem", "X509 CRL", crlDER)
	for _, tc := range []struct {
		name, cert, crl string
		allowed         bool
	}{{"valid", validCert, crlPath, true}, {"revoked", revokedCert, crlPath, false}, {"unreadable-crl", validCert, filepath.Join(dir, "missing"), false}} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			accepted := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					accepted <- err
					return
				}
				secure, err := TLS(conn.(*net.TCPConn), TLSConfig{CA: caPath, CRL: tc.crl, Cert: serverCert, Key: keyPath, Deadline: time.Now().Add(3 * time.Second)}, true)
				if err == nil {
					defer secure.Close()
					_, err = secure.Write([]byte("accepted"))
				}
				accepted <- err
			}()
			conn, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			secure, clientErr := TLS(conn.(*net.TCPConn), TLSConfig{CA: caPath, Cert: tc.cert, Key: keyPath, Deadline: time.Now().Add(3 * time.Second)}, false)
			if clientErr == nil {
				var b [8]byte
				_, clientErr = secure.Read(b[:])
				secure.Close()
			}
			serverErr := <-accepted
			if tc.allowed && (serverErr != nil || clientErr != nil) {
				t.Fatal(serverErr, clientErr)
			}
			if !tc.allowed && serverErr == nil {
				t.Fatal("revocation policy accepted peer")
			}
		})
	}
}

func TestTLSHandshakeHonorsAbsoluteDeadline(t *testing.T) {
	for _, cancelHandshake := range []bool{false, true} {
		t.Run(map[bool]string{false: "deadline", true: "cancellation"}[cancelHandshake], func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			release := make(chan struct{})
			defer close(release)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				<-release
			}()
			conn, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			cfg := TLSConfig{Deadline: start.Add(200 * time.Millisecond)}
			if cancelHandshake {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				timer := time.AfterFunc(200*time.Millisecond, cancel)
				defer timer.Stop()
				cfg.Context, cfg.Deadline = ctx, start.Add(3*time.Second)
			}
			secure, err := TLS(conn.(*net.TCPConn), cfg, false)
			if err == nil {
				secure.Close()
				t.Fatal("stalled handshake succeeded")
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("native TLS ignored deadline: %v", elapsed)
			}
		})
	}
}

func TestTLSAbsoluteDeadlineAcrossPartialReads(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	key := PSK{Identity: "deadline-test", Hex: strings.Repeat("ab", 32)}
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		secure, err := TLS(conn.(*net.TCPConn), TLSConfig{Keys: []PSK{key}, Deadline: time.Now().Add(2 * time.Second)}, true)
		if err != nil {
			done <- err
			return
		}
		defer secure.Close()
		if secure.Protocol != "TLSv1.3" || secure.Identity != key.Identity {
			done <- fmt.Errorf("wrong negotiated identity/protocol: %s %s", secure.Identity, secure.Protocol)
			return
		}
		for i := 0; i < 40; i++ {
			if _, err := secure.Write([]byte("a")); err != nil {
				done <- nil
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		done <- nil
	}()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	secure, err := TLS(conn.(*net.TCPConn), TLSConfig{Keys: []PSK{key}, ClientIdentity: key.Identity, Deadline: start.Add(300 * time.Millisecond)}, false)
	if err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if secure.Protocol != "TLSv1.3" || secure.Identity != key.Identity {
		t.Fatal("wrong negotiated PSK protocol", secure.Protocol, secure.Identity)
	}
	reads := 0
	for {
		if _, err := secure.Read(b[:]); err != nil {
			break
		}
		reads++
	}
	secure.Close()
	if reads == 0 || time.Since(start) > time.Second {
		t.Fatalf("partial TLS reads extended deadline: reads=%d elapsed=%v", reads, time.Since(start))
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRegexSubjectOffsetsAndCaptures(t *testing.T) {
	for _, tc := range []struct {
		pattern, subject   string
		offset, start, end int
		groups             []string
	}{
		{"(x)?(a.b)", "界a\x00baZb", 3, 3, 6, []string{"a\x00b", "", "a\x00b"}},
		{"(?<=b)a(.)b", "界a\x00baZb", 6, 6, 9, []string{"aZb", "Z"}},
		{"^()$", "", 0, 0, 0, []string{"", ""}},
		{"^a", "aa", 1, 0, 0, nil},
	} {
		got, start, end, err := RegexAt(tc.pattern, tc.subject, tc.offset)
		if err != nil || start != tc.start || end != tc.end || !slices.Equal(got, tc.groups) {
			t.Fatal(tc, got, start, end, err)
		}
	}
}

func TestConcurrentRegexEvictionWithActiveMatchReference(t *testing.T) {
	held := acquireRegex("held-during-eviction")
	if held == nil {
		t.Fatal("compile failed")
	}
	defer held.release()
	hot := acquireRegex("frequently-used")
	defer hot.release()
	var work sync.WaitGroup
	for worker := range 4 {
		work.Go(func() {
			for i := range 1100 {
				pattern := fmt.Sprintf("entry-%d-%d", worker, i)
				got, err := Regex(pattern, pattern)
				if err != nil || len(got) != 1 || got[0] != pattern {
					t.Errorf("match %s: %v %v", pattern, got, err)
					return
				}
				p := acquireRegex("frequently-used")
				if p != hot {
					t.Error("hot pattern evicted")
				}
				p.release()
			}
		})
	}
	work.Wait()
	if refs := held.refs.Load(); refs != 1 {
		t.Fatalf("evicted in-flight pattern has %d references", refs)
	}
}

func TestXMLStreamingLimitsAndSplitText(t *testing.T) {
	split := strings.Repeat("a<!--gap-->", 4096)
	got, err := XMLToJSON("<r>" + split + "</r>")
	if err != nil || got != `{"r":"`+strings.Repeat("a", 4096)+`"}` {
		t.Fatal("split text conversion", len(got), err)
	}
	deep := func(n int) string { return strings.Repeat("<r>", n) + strings.Repeat("</r>", n) }
	for _, tc := range []struct{ name, input string }{
		{"byte", strings.Repeat(" ", 32<<20+1)},
		{"node", "<r>" + strings.Repeat("<x/>", 100000) + "</r>"},
		{"token", "<r>" + strings.Repeat("<!---->", 500000) + "</r>"},
		{"depth", deep(257)},
		{"directive", "<!DOCTYPE r><r/>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := XMLToJSON(tc.input); err == nil {
				t.Fatal("conversion accepted over-limit document")
			}
			if _, _, err := XPathResult(tc.input, "boolean(/*)"); err == nil {
				t.Fatal("XPath accepted over-limit document")
			}
		})
	}
	if _, err := XMLToJSON(deep(129)); err == nil {
		t.Fatal("conversion depth exceeded")
	}
	if got, err := XPath(deep(256), "count(//r)"); err != nil || got != "256" {
		t.Fatal(got, err)
	}
	if got, err := XPath("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><r>caf\xe9</r>", "string(/r)"); err != nil || got != "café" {
		t.Fatal(got, err)
	}
}
