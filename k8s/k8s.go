// Package k8s is the Kubernetes backend of dbfwd. It registers itself as
// k8s, and exports nothing else:
//
//	import _ "github.com/xo/dbfwd/k8s"
//
// It reads a URL such as k+cnpg://pg.prod/app or k://pg-rw.prod/, finds the
// database with kubectl, reads its credentials from the cluster, and starts
// kubectl port-forward. docs/URL.md and docs/LOOKUP.md hold the rules.
package k8s

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xo/dburl"

	"github.com/xo/dbfwd"
)

// name is the name of the backend and of its scheme.
const name = "k8s"

// podWait is how long dbfwd and kubectl port-forward wait for a pod to run,
// as when an operator replaces the pod. A Service with no pod, such as the
// replicas of a cluster with one instance, then fails in this time rather
// than in a minute.
const podWait = 20 * time.Second

func init() {
	dbfwd.Register(name, backend{newRunner: func(cfg dbfwd.Config) runner { return newExecRunner(cfg) }})
}

// backend is the Kubernetes backend.
type backend struct {
	// newRunner builds the runner of one call. A test replaces it.
	newRunner func(dbfwd.Config) runner
}

// Lookup runs the lookup for u. It reads no Secret and starts no forward.
func (b backend) Lookup(ctx context.Context, u *dburl.URL, cfg dbfwd.Config) (*dbfwd.Match, error) {
	l, f, err := b.find(ctx, u, cfg)
	if err != nil {
		return nil, err
	}
	return &dbfwd.Match{Target: f.target, Steps: l.steps}, nil
}

// Open finds the database that u names, reads its credentials and starts
// kubectl port-forward. It returns once the forward is ready.
func (b backend) Open(ctx context.Context, u *dburl.URL, cfg dbfwd.Config) (*dbfwd.Opened, error) {
	l, f, err := b.find(ctx, u, cfg)
	if err != nil {
		return nil, err
	}
	k, req := l.k, l.req
	acct, err := pickAccount(ctx, k, req, f)
	if err != nil {
		return nil, err
	}
	user, err := acct.user.resolve(ctx, k)
	if err != nil {
		return nil, err
	}
	password, err := acct.password.resolve(ctx, k)
	if err != nil {
		return nil, err
	}
	database := req.database
	if database == "" {
		if database, err = f.database.resolve(ctx, k); err != nil {
			return nil, err
		}
	}
	port := f.port
	if req.port != 0 {
		port = req.port
	}
	tls, err := tlsOf(ctx, k, f)
	if err != nil {
		return nil, err
	}
	t, err := startManaged(ctx, k, &picker{k: k, forward: f.forward, pods: f.pods, port: port}, reconnectWait)
	if err != nil {
		return nil, fmt.Errorf("forwarding to %s: %w", f.target, err)
	}
	return &dbfwd.Opened{
		URL:      localURL(f.scheme, user, password, t.port(), database, tls, req.query),
		User:     user,
		Database: database,
		Target:   f.target,
		Tunnel:   t,
	}, nil
}

// find parses u and runs the lookup.
func (b backend) find(ctx context.Context, u *dburl.URL, cfg dbfwd.Config) (*lookup, *found, error) {
	req, err := parseRequest(u)
	if err != nil {
		return nil, nil, err
	}
	r := b.newRunner(cfg)
	context, namespace, err := current(ctx, r, req.context)
	if err != nil {
		return nil, nil, err
	}
	if req.namespace != "" {
		namespace = req.namespace
	}
	k := &kube{r: r, context: req.context, namespace: namespace}
	// The first call that reaches the cluster gets the terminal, so that a
	// credential plugin can prompt. It asks which kinds the cluster has, which
	// every lookup needs, and which prints nothing when it works.
	installed, err := k.resources(ctx)
	switch {
	case errors.Is(err, dbfwd.ErrUnauthorized), errors.Is(err, dbfwd.ErrNoTool), ctx.Err() != nil:
		return nil, nil, err
	case err != nil:
		// the cluster did not say which kinds it has, so each step asks for
		// itself
		installed = nil
	}
	l := &lookup{
		k:         k,
		req:       req,
		scope:     []dbfwd.Field{{Name: "context", Value: context}, {Name: "namespace", Value: namespace}},
		installed: installed,
	}
	f, err := l.run(ctx)
	if err != nil {
		return nil, nil, err
	}
	f.target.Backend = name
	f.target.Scope = l.scope
	if f.target.Type == "" {
		f.target.Type = f.scheme
	}
	return l, f, nil
}

// pickAccount returns the account that the user part asks for (D6).
func pickAccount(ctx context.Context, k *kube, req request, f *found) (account, error) {
	switch {
	case req.secretForm:
		data, err := k.secret(ctx, req.secret)
		if err != nil {
			return account{}, err
		}
		v, ok := data[req.field]
		if !ok {
			return account{}, fmt.Errorf("reading the key %s of the secret %s: %w", req.field, req.secret, dbfwd.ErrNotFound)
		}
		acct := account{user: f.account.user, password: literal(v)}
		if u, ok := data["username"]; ok {
			acct.user = literal(u)
		}
		return acct, nil
	case req.userSet:
		if acct, ok := f.users[req.user]; ok {
			return acct, nil
		}
		return account{}, fmt.Errorf("finding the user %s in %s: %w", req.user, f.target, dbfwd.ErrNotFound)
	}
	// a database with no auth, such as Scylla by default, has no account
	return f.account, nil
}

// tlsInfo is what the local URL says about the TLS of the endpoint.
type tlsInfo struct {
	// on is set when the endpoint serves TLS.
	on bool

	// ca is the PEM text of the certificate authority, and serverName a name
	// that the certificate holds. Each is empty when dbfwd did not find it.
	ca, serverName string
}

// tlsOf reads the certificate authority and the certificate of an endpoint
// that serves TLS (D19). A Secret that dbfwd cannot read leaves the driver to
// check the certificate as it does without it, so a missing or forbidden
// Secret is not an error.
func tlsOf(ctx context.Context, k *kube, f *found) (tlsInfo, error) {
	info := tlsInfo{on: f.tls}
	if !f.tls {
		return info, nil
	}
	ca, err := readOptional(ctx, k, f.ca)
	if err != nil {
		return tlsInfo{}, err
	}
	cert, err := readOptional(ctx, k, f.cert)
	if err != nil {
		return tlsInfo{}, err
	}
	want := ""
	if f.serverName != "" {
		want = f.serverName + "." + k.namespace + ".svc"
	}
	info.ca = ca
	info.serverName = serverName(cert, want, f.serverName)
	if info.serverName == "" && ca != "" {
		// the operator signs the certificate with this CA, and names want
		info.serverName = want
	}
	if info.serverName == "" {
		// a CA without a name to check fails on 127.0.0.1
		info.ca = ""
	}
	return info, nil
}

// readOptional reads a credential that dbfwd can do without: one with no
// source, or in a Secret that is missing or that RBAC forbids.
func readOptional(ctx context.Context, k *kube, c credential) (string, error) {
	if !c.known() {
		return "", nil
	}
	v, err := c.resolve(ctx, k)
	if errors.Is(err, errNotFound) || errors.Is(err, dbfwd.ErrForbidden) {
		return "", nil
	}
	return v, err
}

// serverName returns a name that the certificate in the PEM text holds:
// want when the certificate holds it, else its first DNS name. A wildcard
// name gets service as its first label. It returns empty when the text holds
// no certificate with a DNS name.
func serverName(text, want, service string) string {
	b := []byte(text)
	for {
		var block *pem.Block
		block, b = pem.Decode(b)
		if block == nil {
			return ""
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		// the first certificate is that of the server
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return ""
		}
		if want != "" && cert.VerifyHostname(want) == nil {
			return want
		}
		for _, name := range cert.DNSNames {
			if rest, ok := strings.CutPrefix(name, "*."); ok {
				if service == "" {
					continue
				}
				name = service + "." + rest
			}
			return name
		}
		return ""
	}
}

// localURL builds the URL of the local end.
func localURL(scheme, user, password string, port int, database string, tls tlsInfo, query url.Values) string {
	u := url.URL{Scheme: scheme, Host: "127.0.0.1:" + strconv.Itoa(port)}
	switch {
	case user != "" && password != "":
		u.User = url.UserPassword(user, password)
	case user != "":
		u.User = url.User(user)
	}
	q := url.Values{}
	maps.Copy(q, query)
	if tls.on && !q.Has("tls") {
		// the drivers of usql for these databases read tls from the query
		q.Set("tls", "true")
	}
	// the drivers refuse tls_ca with tls_skip_verify, and a person who sets
	// any of these keys chooses the check
	if tls.serverName != "" && q.Get("tls") == "true" && !q.Has("tls_ca") && !q.Has("tls_server_name") && !q.Has("tls_skip_verify") {
		// with no CA, the driver checks the certificate against the system
		// roots, as for one that a public CA signs
		if tls.ca != "" {
			q.Set("tls_ca", tls.ca)
		}
		q.Set("tls_server_name", tls.serverName)
	}
	if database != "" {
		if scheme == "sqlserver" {
			q.Set("database", database)
		} else {
			u.Path = "/" + database
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}
