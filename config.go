package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const pbkdfIter = 600000

type config struct {
	mu   sync.Mutex
	path string

	Port     int              `json:"port"`
	Salt     string           `json:"salt"`
	Hash     string           `json:"hash"`
	Gateways []string         `json:"home_gateways"` // MAC addresses of trusted routers
	Sessions map[string]int64 `json:"sessions"`      // token hash -> valid until
}

func loadConfig(dir string) (*config, error) {
	c := &config{path: filepath.Join(dir, "config.json"), Port: 8080}
	b, err := os.ReadFile(c.path)
	if err == nil {
		err = json.Unmarshal(b, c)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if c.Sessions == nil {
		c.Sessions = map[string]int64{}
	}
	return c, err
}

func (c *config) save() error {
	b, _ := json.MarshalIndent(c, "", "  ")
	return replaceFile(c.path, b)
}

func derive(pw string, salt []byte) []byte {
	k, err := pbkdf2.Key(sha256.New, pw, salt, pbkdfIter, 32)
	if err != nil {
		panic(err)
	}
	return k
}

func (c *config) setPassword(pw string) error {
	if len(pw) < 10 {
		return &userError{"too_short", "the password must have at least 10 characters"}
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Salt, c.Hash = hex.EncodeToString(salt), hex.EncodeToString(derive(pw, salt))
	c.Sessions = map[string]int64{} // a new password signs everyone out
	return c.save()
}

func (c *config) checkPassword(pw string) bool {
	c.mu.Lock()
	salt, _ := hex.DecodeString(c.Salt)
	want, _ := hex.DecodeString(c.Hash)
	c.mu.Unlock()
	return len(want) == 32 && subtle.ConstantTimeCompare(derive(pw, salt), want) == 1
}

func tokenHash(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

const sessionTTL = 30 * 24 * time.Hour

// Sessions opened with a Windows account have a "w:" prefix, so they stop
// working when that sign-in method is switched off.
func sessionKey(t, method string) string {
	if method == loginWindows {
		return "w:" + tokenHash(t)
	}
	return tokenHash(t)
}

func (c *config) newSession(method string) (string, error) {
	t := rand.Text() + rand.Text()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, exp := range c.Sessions {
		if time.Now().Unix() > exp {
			delete(c.Sessions, k)
		}
	}
	c.Sessions[sessionKey(t, method)] = time.Now().Add(sessionTTL).Unix()
	return t, c.save()
}

// sessionMethod returns how a session was signed in, or "" if it is not valid.
func (c *config) sessionMethod(t string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range []string{loginWindows, loginPassword} {
		if exp, ok := c.Sessions[sessionKey(t, m)]; ok && time.Now().Unix() < exp {
			return m
		}
	}
	return ""
}

func (c *config) endSession(t string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.Sessions, sessionKey(t, loginPassword))
	delete(c.Sessions, sessionKey(t, loginWindows))
	c.save()
}

// randomPassword: 4 groups of 4, without characters that are easy to mix up.
func randomPassword() string {
	const abc = "abcdefghjkmnpqrstuvwxyz23456789"
	var b strings.Builder
	for i := 0; i < 16; i++ {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(abc))))
		b.WriteByte(abc[n.Int64()])
	}
	return b.String()
}

// loadCert returns the certificate. It makes a new one if there is none, it is
// about to expire, or the address of the PC changed.
func loadCert(dir string, ips []net.IP) (tls.Certificate, error) {
	cf, kf := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if crt, err := tls.LoadX509KeyPair(cf, kf); err == nil {
		leaf, err := x509.ParseCertificate(crt.Certificate[0])
		if err == nil && time.Until(leaf.NotAfter) > 14*24*time.Hour && !slices.ContainsFunc(ips, func(ip net.IP) bool { return leaf.VerifyHostname(ip.String()) != nil }) {
			return crt, nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	host, _ := os.Hostname()
	host = strings.ToLower(host)
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: appName + " (" + host + ")"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(800 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: []string{host, host + ".local", "localhost"}, IPAddresses: append(slices.Clone(ips), net.IPv4(127, 0, 0, 1))}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kp := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	cp := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(kf, kp, 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(cf, cp, 0o644); err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(cp, kp)
}
