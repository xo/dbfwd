package test

import (
	"context"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/xo/dburl"

	"github.com/xo/dbfwd"
)

// row is a database that List must show in the namespace of a suite, and what
// its URL must reach.
type row struct {
	// kind and name name the target of the row, such as Cluster pg.
	kind, name string

	// user and database are what the connection through the URL of the row
	// must report.
	user, database string
}

// listed lists the namespace of a suite. It checks that the listing holds
// each row once and nothing else, and that the URL of each row reaches the
// database of the row.
func (cl *cluster) listed(t *testing.T, ns string, rows []row) {
	t.Helper()
	t.Run("list", func(t *testing.T) {
		u, err := dburl.Parse(cl.withContext("k://*." + ns))
		if err != nil {
			t.Fatalf("parsing the scope of %s: %v", ns, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		l, err := dbfwd.List(ctx, u, cl.options("")...)
		if err != nil {
			t.Fatalf("listing %s: %v", ns, err)
		}
		var got, want []string
		for _, e := range l.Entries {
			got = append(got, e.Target.Kind+" "+e.Target.Name)
		}
		for _, r := range rows {
			want = append(want, r.kind+" "+r.name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("listing %s = %q, expected %q", ns, got, want)
		}
		for _, r := range rows {
			i := slices.IndexFunc(l.Entries, func(e dbfwd.Entry) bool {
				return e.Target.Kind == r.kind && e.Target.Name == r.name
			})
			if i < 0 {
				continue
			}
			// the URL of a StatefulSet row can match a Service of the same
			// name first, which reaches the same database, so the kind is not
			// checked
			raw := withoutContext(t, l.Entries[i].URL)
			t.Run(caseName(raw), func(t *testing.T) {
				cl.connect(t, "", check{url: raw, user: r.user, database: r.database})
			})
		}
	})
}

// withoutContext removes the context from the URL of a row, because connect
// adds it.
func withoutContext(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parsing the URL of a row %s: %v", raw, err)
	}
	q := u.Query()
	q.Del("context")
	u.RawQuery = q.Encode()
	return u.String()
}
