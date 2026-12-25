// Package cloudtest stands in for Halyard Cloud's receiver, in tests and
// where an install of Beacon is tried without a Cloud.
//
// It answers as the convention says and keeps what it was sent. It is not
// Cloud: it knows one token and judges nothing.
package cloudtest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// MaxRequest is the most a request may hold.
const MaxRequest = 1 << 20

// Receiver takes records as Cloud's receiver does.
type Receiver struct {
	// Token is the one token it accepts, written "identity.secret".
	Token string
	// Kept, when set, is called with each line it keeps.
	Kept func(line []byte)

	mu       sync.Mutex
	lines    [][]byte
	requests int
	refused  int
}

// Lines returns every line kept so far, in the order they came.
func (c *Receiver) Lines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	lines := make([]string, len(c.lines))
	for i, line := range c.lines {
		lines[i] = string(line)
	}
	return lines
}

// Requests returns how many requests carried the token it accepts.
func (c *Receiver) Requests() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requests
}

// Refused returns how many requests carried another token, or none.
func (c *Receiver) Refused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}

func (c *Receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/records" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	given := []byte(r.Header.Get("Authorization"))
	if subtle.ConstantTimeCompare(given, []byte("Bearer "+c.Token)) != 1 {
		c.mu.Lock()
		c.refused++
		c.mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		http.Error(w, "the token is not one this receiver knows", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxRequest+1))
	if err != nil {
		http.Error(w, "the request could not be read", http.StatusBadRequest)
		return
	}
	if len(body) > MaxRequest {
		http.Error(w, "more than a request may hold", http.StatusRequestEntityTooLarge)
		return
	}

	// Every line is kept as it came, whether it can be read or not, and one
	// that came before is kept again: a line sent twice does no harm.
	kept := 0
	c.mu.Lock()
	c.requests++
	for _, line := range bytes.Split(body, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		c.lines = append(c.lines, append([]byte(nil), line...))
		kept++
		if c.Kept != nil {
			c.Kept(line)
		}
	}
	c.mu.Unlock()

	identity, _, _ := strings.Cut(c.Token, ".")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"sender": identity, "kept": kept})
}

// Authority is a certificate authority made for a test, and nothing more.
type Authority struct {
	// PEM is the authority's own certificate, as a ca_file holds it.
	PEM []byte

	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

// NewAuthority makes an authority.
func NewAuthority() (*Authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "a stand-in authority for trying Halyard Beacon"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Authority{
		PEM:         pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		certificate: certificate,
		key:         key,
	}, nil
}

// Certificate returns a certificate from this authority for the given names
// and IP addresses, good from before until after.
func (a *Authority) Certificate(before, after time.Time, names ...string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "a stand-in for Halyard Cloud"},
		NotBefore:    before,
		NotAfter:     after,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, name := range names {
		if ip := net.ParseIP(name); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, name)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.certificate, &key.PublicKey, a.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
