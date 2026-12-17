// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"strings"
	"testing"

	"github.com/blairham/kind-aws/internal/config"
)

// kindCorefile is the Corefile kind's CoreDNS ships with.
const kindCorefile = `.:53 {
    errors
    health {
       lameduck 5s
    }
    ready
    kubernetes cluster.local in-addr.arpa ip6.arpa {
       pods insecure
       fallthrough in-addr.arpa ip6.arpa
       ttl 30
    }
    forward . /etc/resolv.conf
    cache 30
    loop
    reload
    loadbalance
}
`

// The block an RDS-only file writes is exactly what the RDS-only rewrite wrote before
// the rewrite took other data services' endpoints: changing it would roll
// CoreDNS on every existing cluster's next install.
func TestCorefileRDSOnlyUnchanged(t *testing.T) {
	f := &config.File{RDS: []config.RDS{
		{Endpoint: "app-db.abc123.us-east-1.rds.amazonaws.com"},
		{Endpoint: "other.abc123.us-east-1.rds.amazonaws.com"},
	}}
	got, err := SetCorefileBlock(kindCorefile, rewriteBlock(dataEndpoints(f)))
	if err != nil {
		t.Fatal(err)
	}
	want := `.:53 {
    # kind-aws: begin (managed; edits here are replaced)
    rewrite stop {
        name regex ^app-db\.abc123\.us-east-1\.rds\.amazonaws\.com\.$ rds-app-db.kind-aws.svc.cluster.local.
        answer name ^rds-app-db\.kind-aws\.svc\.cluster\.local\.$ app-db.abc123.us-east-1.rds.amazonaws.com.
    }
    rewrite stop {
        name regex ^other\.abc123\.us-east-1\.rds\.amazonaws\.com\.$ rds-other.kind-aws.svc.cluster.local.
        answer name ^rds-other\.kind-aws\.svc\.cluster\.local\.$ other.abc123.us-east-1.rds.amazonaws.com.
    }
    # kind-aws: end
    errors
`
	if !strings.HasPrefix(got, want) {
		t.Errorf("Corefile:\n%s\nwant it to start:\n%s", got, want)
	}
	if !strings.HasSuffix(got, "    loadbalance\n}\n") {
		t.Errorf("the rest of the Corefile changed:\n%s", got)
	}
}

// Re-setting replaces the block, and an empty block removes it, leaving
// the Corefile as kind wrote it.
func TestCorefileBlockReplacedAndRemoved(t *testing.T) {
	f := &config.File{RDS: []config.RDS{{Endpoint: "a.b.rds.amazonaws.com"}}}
	once, err := SetCorefileBlock(kindCorefile, rewriteBlock(dataEndpoints(f)))
	if err != nil {
		t.Fatal(err)
	}
	twice, err := SetCorefileBlock(once, rewriteBlock(dataEndpoints(f)))
	if err != nil {
		t.Fatal(err)
	}
	if twice != once {
		t.Errorf("setting the same block twice changed the Corefile:\n%s", twice)
	}
	gone, err := SetCorefileBlock(twice, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gone != kindCorefile {
		t.Errorf("removing the block left:\n%s", gone)
	}
}
