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
	"strings"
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
