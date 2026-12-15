package test

import (
	"testing"
)

// TestCertManager runs an Elasticsearch whose HTTP certificate cert-manager
// issues from a private CA. The certificate names only es-cm.search.test, and
// not a Service, so dbfwd must take the name from the certificate and the CA
// from the Secret for the driver to accept it (D19).
func TestCertManager(t *testing.T) {
	skip(t)
	c.operator(t, "cert-manager", "certificates.cert-manager.io", installCertManager)
	c.operator(t, "ECK", "elasticsearches.elasticsearch.k8s.elastic.co", installECK)
	suite{
		name: "cert-manager",
		fixture: `
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: selfsigned}
spec: {selfSigned: {}}
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: test-ca}
spec:
  isCA: true
  commonName: dbfwd test ca
  secretName: test-ca
  privateKey: {algorithm: ECDSA, size: 256}
  issuerRef: {name: selfsigned, kind: Issuer}
---
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: test-ca}
spec: {ca: {secretName: test-ca}}
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: es-cm-http}
spec:
  secretName: es-cm-http
  dnsNames: [es-cm.search.test]
  issuerRef: {name: test-ca, kind: Issuer}
---
apiVersion: elasticsearch.k8s.elastic.co/v1
kind: Elasticsearch
metadata: {name: es-cm}
spec:
  version: 9.2.0
  http: {tls: {certificate: {secretName: es-cm-http}}}
  nodeSets:
  - name: default
    count: 1
    config: {node.store.allow_mmap: false}
    podTemplate:
      spec:
        containers:
        - name: elasticsearch
          resources: {requests: {memory: 2Gi}, limits: {memory: 2Gi}}
`,
		ready: func(t *testing.T, ns string) {
			t.Helper()
			waitFor(t, ns, "elasticsearches.elasticsearch.k8s.elastic.co/es-cm", "--for=jsonpath={.status.health}=green")
		},
		listed: []row{
			{kind: "Elasticsearch", name: "es-cm", user: "elastic", database: ""},
		},
		checks: func(t *testing.T, ns string) []check {
			t.Helper()
			return []check{
				{url: "k+eck://es-cm." + ns + "/", user: "elastic", database: "", kind: "Elasticsearch"},
				{url: "k://es-cm-es-http." + ns + "/", user: "elastic", database: "", kind: "Service"},
			}
		},
	}.run(t)
}
