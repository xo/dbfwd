package k8s

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/url"
	"testing"
	"time"
)

// issue makes a CA and a server certificate that it signs for the names, as
// cert-manager does with a CA issuer. It returns both as PEM text.
func issue(t *testing.T, names ...string) (string, string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "server"},
		DNSNames:     names,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	enc := func(der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	return enc(caDER), enc(leafDER)
}

func TestServerName(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		names []string
		want  string
	}{
		{"holds the service", []string{"es.example.com", "es-es-http.search.svc"}, "es-es-http.search.svc"},
		{"wildcard of the namespace", []string{"*.search.svc"}, "es-es-http.search.svc"},
		{"other name", []string{"es.example.com"}, "es.example.com"},
		{"other wildcard", []string{"*.example.com"}, "es-es-http.example.com"},
		{"no name", nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, cert := issue(t, test.names...)
			if got := serverName(cert, "es-es-http.search.svc", "es-es-http"); got != test.want {
				t.Errorf("serverName = %q, expected %q", got, test.want)
			}
		})
	}
	if got := serverName("fake-tls.crt", "es-es-http.search.svc", "es-es-http"); got != "" {
		t.Errorf("serverName of text with no certificate = %q, expected none", got)
	}
}

// TestCertManagerCertificates checks the local URL of endpoints whose
// certificate the person supplies, such as one that cert-manager issues.
func TestCertManagerCertificates(t *testing.T) {
	t.Parallel()
	ca, cert := issue(t, "search.example.com")
	for _, test := range []struct {
		name, raw  string
		add        func(r *fakeRunner)
		ca, server string
	}{
		{
			name: "eck private ca", raw: "k://es.search/",
			add: func(r *fakeRunner) {
				addECK(r, false)
				r.add("secret", secret("es-es-http-certs-public", map[string]string{"ca.crt": ca, "tls.crt": cert}))
			},
			ca: ca, server: "search.example.com",
		},
		{
			name: "eck public ca", raw: "k://es.search/",
			add: func(r *fakeRunner) {
				// a public CA leaves no ca.crt, and the driver checks against
				// the system roots
				addECK(r, false)
				r.add("secret", secret("es-es-http-certs-public", map[string]string{"tls.crt": cert}))
			},
			server: "search.example.com",
		},
		{
			name: "opensearch ca secret", raw: "k://os.search/",
			add: func(r *fakeRunner) {
				addOpenSearch(r, map[string]any{"secret": map[string]any{"name": "os-tls"}, "caSecret": map[string]any{"name": "os-ca"}})
				r.add("secret", secret("os-tls", map[string]string{"tls.crt": cert}))
				r.add("secret", secret("os-ca", map[string]string{"ca.crt": ca}))
			},
			ca: ca, server: "search.example.com",
		},
		{
			name: "opensearch one secret", raw: "k://os.search/",
			add: func(r *fakeRunner) {
				addOpenSearch(r, map[string]any{"secret": map[string]any{"name": "os-tls"}})
				r.add("secret", secret("os-tls", map[string]string{"tls.crt": cert, "ca.crt": ca}))
			},
			ca: ca, server: "search.example.com",
		},
		{
			name: "solr", raw: "k://solr.search/",
			add: func(r *fakeRunner) {
				r.add("solrclouds.solr.apache.org", map[string]any{
					"metadata": meta("solr", nil),
					"spec":     map[string]any{"solrTLS": map[string]any{"pkcs12Secret": map[string]any{"name": "solr-tls", "key": "keystore.p12"}}},
				})
				addService(r, "solr-solrcloud-common")
				r.add("secret", secret("solr-tls", map[string]string{"tls.crt": cert, "ca.crt": ca, "keystore.p12": "store"}))
			},
			ca: ca, server: "search.example.com",
		},
		{
			name: "solr with no secret", raw: "k://solr.search/",
			add: func(r *fakeRunner) {
				r.add("solrclouds.solr.apache.org", map[string]any{
					"metadata": meta("solr", nil),
					"spec":     map[string]any{"solrTLS": map[string]any{"pkcs12Secret": map[string]any{"name": "solr-tls", "key": "keystore.p12"}}},
				})
				addService(r, "solr-solrcloud-common")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newFake()
			test.add(r)
			o, err := open(t, r, test.raw)
			if err != nil {
				t.Fatalf("Open error = %v", err)
			}
			q := localOf(t, o).Query()
			want := url.Values{"tls": {"true"}}
			if test.ca != "" {
				want.Set("tls_ca", test.ca)
			}
			if test.server != "" {
				want.Set("tls_server_name", test.server)
			}
			for _, k := range []string{"tls", "tls_ca", "tls_server_name"} {
				if q.Get(k) != want.Get(k) {
					t.Errorf("%s = %q, expected %q", k, q.Get(k), want.Get(k))
				}
			}
		})
	}
}

// addOpenSearch adds the OpenSearchCluster os with HTTP TLS from a Secret
// that the person names, and its node pod and admin Secret.
func addOpenSearch(r *fakeRunner, http map[string]any) {
	r.add("opensearchclusters.opensearch.org", map[string]any{
		"apiVersion": "opensearch.org/v1",
		"metadata":   meta("os", nil),
		"spec": map[string]any{
			"general":   map[string]any{"httpPort": 9200},
			"nodePools": []any{map[string]any{"component": "nodes"}},
			"security":  map[string]any{"tls": map[string]any{"http": http}},
		},
	})
	r.add("pod", map[string]any{"metadata": meta("os-nodes-0", map[string]string{
		"opensearch.org/opensearch-cluster":  "os",
		"opensearch.org/opensearch-nodepool": "nodes",
	})})
	r.add("secret", secret("os-admin-password", map[string]string{"username": "admin", "password": "admin-pass"}))
}
