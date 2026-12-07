/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package admission

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// issue writes NAME.crt and NAME.key into dir, signed by parent or, when
// parent is nil, by itself.
func issue(t *testing.T, dir, name string, tmpl *x509.Certificate, parent *tls.Certificate) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.SerialNumber, err = rand.Int(rand.Reader, big.NewInt(1<<62)); err != nil {
		t.Fatal(err)
	}
	tmpl.NotBefore, tmpl.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	signer, signerKey := tmpl, any(key)
	if parent != nil {
		signer, signerKey = parent.Leaf, parent.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	// SEC1, since --service-account-key-file does not read PKCS #8.
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	k := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	for file, b := range map[string][]byte{name + ".crt": crt, name + ".key": k} {
		if err := os.WriteFile(filepath.Join(dir, file), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pair, err := tls.X509KeyPair(crt, k)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

// writePKI writes a CA, the serving certificate, a system:masters client
// certificate and the service account key, and returns the TLS configs of
// the admin and of an anonymous client.
func writePKI(t *testing.T, dir string) (admin, anon *tls.Config) {
	t.Helper()
	ca := issue(t, dir, "ca", &x509.Certificate{
		Subject: pkix.Name{CommonName: "dra-voip-admission-ca"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, nil)
	issue(t, dir, "serving", &x509.Certificate{
		Subject: pkix.Name{CommonName: "127.0.0.1"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, &ca)
	pair := issue(t, dir, "admin", &x509.Certificate{
		Subject:  pkix.Name{CommonName: "dra-voip-admission-admin", Organization: []string{"system:masters"}},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, &ca)
	// Only sa.key is used: it signs and verifies service account tokens.
	issue(t, dir, "sa", &x509.Certificate{Subject: pkix.Name{CommonName: "sa"}}, &ca)
	roots := x509.NewCertPool()
	roots.AddCert(ca.Leaf)
	anon = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	admin = anon.Clone()
	admin.Certificates = []tls.Certificate{pair}
	return admin, anon
}

func TestPKI(t *testing.T) {
	dir := t.TempDir()
	admin, anon := writePKI(t, dir)
	if len(anon.Certificates) != 0 || anon.RootCAs == nil || !admin.RootCAs.Equal(anon.RootCAs) {
		t.Fatal("anonymous config has certificates or other roots")
	}
	read := func(name string) *pem.Block {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(b)
		if block == nil {
			t.Fatalf("%s holds no PEM block", name)
		}
		return block
	}
	serving, err := x509.ParseCertificate(read("serving.crt").Bytes)
	if err != nil {
		t.Fatal(err)
	}
	server := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	if _, err := serving.Verify(x509.VerifyOptions{Roots: anon.RootCAs, DNSName: "127.0.0.1", KeyUsages: server}); err != nil {
		t.Errorf("serving certificate: %v", err)
	}
	leaf := admin.Certificates[0].Leaf
	clientAuth := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: anon.RootCAs, KeyUsages: clientAuth}); err != nil {
		t.Errorf("admin certificate: %v", err)
	}
	if got := leaf.Subject.Organization; len(got) != 1 || got[0] != "system:masters" {
		t.Errorf("admin groups %q, want system:masters", got)
	}
	if ca, err := x509.ParseCertificate(read("ca.crt").Bytes); err != nil || !ca.IsCA {
		t.Errorf("ca.crt: %v, IsCA false", err)
	}
	if b := read("sa.key"); b.Type != "EC PRIVATE KEY" {
		t.Errorf("sa.key is %s, want EC PRIVATE KEY", b.Type)
	} else if _, err := x509.ParseECPrivateKey(b.Bytes); err != nil {
		t.Errorf("sa.key: %v", err)
	}
}
