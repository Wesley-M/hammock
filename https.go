package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Android only offers a one-tap "install" for pages served over HTTPS, and a
// home network has no certificate of its own. local-ip.sh is a free public
// service for exactly this: the name 192-168-1-27.local-ip.sh points at
// 192.168.1.27, and the certificate for *.local-ip.sh is published for
// anyone to use. That makes the padlock real enough for the browser; it adds
// no secrecy (the key is public), which is the same as plain http at home.
// If the service or the router's DNS won't play along, Hammock stays on http.
const certSource = "https://local-ip.sh"

type secureSite struct {
	dir string

	mu      sync.Mutex
	cert    *tls.Certificate
	expires time.Time
	okHost  string // last name seen to point at this PC
	okAt    time.Time
}

func (s *secureSite) load() error {
	c, err := tls.LoadX509KeyPair(filepath.Join(s.dir, "cert.pem"), filepath.Join(s.dir, "key.pem"))
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return err
	}
	if time.Until(leaf.NotAfter) < 24*time.Hour {
		return errors.New("certificate is about to expire")
	}
	if err := leaf.VerifyHostname("1-2-3-4.local-ip.sh"); err != nil {
		return err
	}
	s.mu.Lock()
	s.cert, s.expires = &c, leaf.NotAfter
	s.mu.Unlock()
	return nil
}

func fetchSmall(url string) ([]byte, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, errors.New(resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

func (s *secureSite) download() error {
	cert, err := fetchSmall(certSource + "/server.pem")
	if err != nil {
		return err
	}
	key, err := fetchSmall(certSource + "/server.key")
	if err != nil {
		return err
	}
	if _, err := tls.X509KeyPair(cert, key); err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.dir, "cert.pem"), cert, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.dir, "key.pem"), key, 0o600); err != nil {
		return err
	}
	return s.load()
}

// keepFresh loads the certificate and renews it before it runs out.
func (s *secureSite) keepFresh() {
	soon := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return time.Until(s.expires) < 10*24*time.Hour
	}
	_ = s.load() // the copy saved last time, if any
	for {
		if soon() {
			if err := s.download(); err != nil {
				log.Printf("https: no certificate (%v); staying on http", err)
			} else {
				log.Printf("https: certificate ready")
			}
		}
		time.Sleep(6 * time.Hour)
	}
}

func (s *secureSite) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cert == nil {
		return nil, errors.New("no certificate")
	}
	return s.cert, nil
}

// host returns the secure name for this PC, or "" when https can't be used
// right now (no certificate, or the name doesn't lead back here).
func (s *secureSite) host() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	has, okHost, okAt := s.cert != nil, s.okHost, s.okAt
	s.mu.Unlock()
	if !has {
		return ""
	}
	ip := lanIP()
	name := strings.ReplaceAll(ip, ".", "-") + ".local-ip.sh"
	if name == okHost && time.Since(okAt) < 2*time.Minute {
		return name
	}
	addrs, err := net.LookupHost(name)
	ok := false
	for _, a := range addrs {
		ok = ok || a == ip
	}
	if err != nil || !ok {
		return ""
	}
	s.mu.Lock()
	s.okHost, s.okAt = name, time.Now()
	s.mu.Unlock()
	return name
}

// One port serves both: a connection that opens with a TLS hello gets https,
// anything else plain http. No second firewall rule, no second address.
type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p *peeked) Read(b []byte) (int, error) { return p.r.Read(b) }

type chanListener struct {
	ch   chan net.Conn
	addr net.Addr
}

func (l *chanListener) Accept() (net.Conn, error) {
	c, ok := <-l.ch
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l *chanListener) Close() error   { return nil }
func (l *chanListener) Addr() net.Addr { return l.addr }

func splitListener(ln net.Listener, site *secureSite) (plain, secure net.Listener) {
	p := &chanListener{make(chan net.Conn), ln.Addr()}
	t := &chanListener{make(chan net.Conn), ln.Addr()}
	cfg := &tls.Config{GetCertificate: site.get, MinVersion: tls.VersionTLS12}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				close(p.ch)
				close(t.ch)
				return
			}
			go func() {
				_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
				br := bufio.NewReader(c)
				first, err := br.Peek(1)
				_ = c.SetReadDeadline(time.Time{})
				if err != nil {
					c.Close()
					return
				}
				pc := &peeked{c, br}
				if first[0] == 0x16 {
					t.ch <- tls.Server(pc, cfg)
				} else {
					p.ch <- pc
				}
			}()
		}
	}()
	return p, t
}
