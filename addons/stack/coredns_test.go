// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"regexp"
	"strings"
	"testing"

	"github.com/kindstack-io/kind-aws/addons/config"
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

// legacyCorefile is kindCorefile with the single block kind-aws wrote before
// instances had sections, exactly as a running cluster has it.
const legacyCorefile = `.:53 {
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

func twoRDS() *config.File {
	return &config.File{RDS: []config.RDS{
		{Endpoint: "app-db.abc123.us-east-1.rds.amazonaws.com"},
		{Endpoint: "other.abc123.us-east-1.rds.amazonaws.com"},
	}}
}

// sectioned is legacyCorefile's block as the default instance's section.
const sectioned = `.:53 {
    # kind-aws: begin (managed; edits here are replaced)
    # kind-aws: instance kind-aws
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

// A kind-aws cluster's next install turns the single block into the default
// instance's section in place: the same rules, once each, and the rest of
// the Corefile untouched.
func TestCorefileLegacyBlockMigrates(t *testing.T) {
	legacy := strings.Replace(kindCorefile, ".:53 {\n    errors\n", legacyCorefile, 1)
	got, err := SetCorefileSection(legacy, Namespace, rewriteBlock(DefaultInstance(), dataEndpoints(twoRDS())))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, sectioned) {
		t.Errorf("Corefile:\n%s\nwant it to start:\n%s", got, sectioned)
	}
	if !strings.HasSuffix(got, "    loadbalance\n}\n") {
		t.Errorf("the rest of the Corefile changed:\n%s", got)
	}
	if n := strings.Count(got, "rewrite stop"); n != 2 {
		t.Errorf("%d rules after migrating, want 2:\n%s", n, got)
	}
	again, err := SetCorefileSection(got, Namespace, rewriteBlock(DefaultInstance(), dataEndpoints(twoRDS())))
	if err != nil || again != got {
		t.Errorf("a second install changed the migrated Corefile (%v):\n%s", err, again)
	}
}

// Before its first install with sections, a kind-aws cluster's legacy block
// is the default instance's: another instance installed alongside it keeps
// those rules, and refuses a name among them.
func TestCorefileLegacyBlockBelongsToTheDefaultInstance(t *testing.T) {
	legacy := strings.Replace(kindCorefile, ".:53 {\n    errors\n", legacyCorefile, 1)
	team := Instance{Namespace: "team-a"}
	got, err := SetCorefileSection(legacy, team.Namespace, rewriteBlock(team, dataEndpoints(cacheFile())))
	if err != nil {
		t.Fatal(err)
	}
	if def := CorefileSection(got, Namespace); len(def) != 8 {
		t.Errorf("default section %q, want the legacy block's 8 lines", def)
	}
	if !strings.Contains(got, "rds-app-db.kind-aws.svc.cluster.local.") ||
		!strings.Contains(got, "elasticache-my-redis.team-a.svc.cluster.local.") {
		t.Errorf("Corefile:\n%s", got)
	}
	_, err = SetCorefileSection(legacy, team.Namespace, rewriteBlock(team, dataEndpoints(twoRDS())))
	if err == nil || !strings.Contains(err.Error(), "app-db.abc123.us-east-1.rds.amazonaws.com") {
		t.Errorf("a name in the legacy block was not refused: %v", err)
	}
}

func cacheFile() *config.File { return &config.File{ElastiCache: []config.ElastiCache{testCache()}} }

// Two instances each own a section; removing one leaves the other's
// exactly as it was, and removing the last leaves the Corefile as kind wrote
// it.
func TestCorefileSectionsAreIndependent(t *testing.T) {
	a, b := Instance{Namespace: "team-a"}, Instance{Namespace: "team-b"}
	aLines := rewriteBlock(a, dataEndpoints(twoRDS()))
	bLines := rewriteBlock(b, dataEndpoints(cacheFile()))
	both, err := SetCorefileSection(kindCorefile, a.Namespace, aLines)
	if err != nil {
		t.Fatal(err)
	}
	if both, err = SetCorefileSection(both, b.Namespace, bLines); err != nil {
		t.Fatal(err)
	}
	if got := CorefileSection(both, a.Namespace); strings.Join(got, "\n") != strings.Join(aLines, "\n") {
		t.Errorf("team-a's section after team-b installed:\n%s", strings.Join(got, "\n"))
	}
	onlyB, err := SetCorefileSection(both, a.Namespace, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := CorefileSection(onlyB, b.Namespace); strings.Join(got, "\n") != strings.Join(bLines, "\n") {
		t.Errorf("team-b's section after team-a uninstalled:\n%s", strings.Join(got, "\n"))
	}
	if strings.Contains(onlyB, "team-a") {
		t.Errorf("team-a is still in the Corefile:\n%s", onlyB)
	}
	gone, err := SetCorefileSection(onlyB, b.Namespace, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gone != kindCorefile {
		t.Errorf("removing every section left:\n%s", gone)
	}
}

// A name one instance rewrites is refused to another: CoreDNS would answer
// it from whichever rule came first.
func TestCorefileNameBelongsToOneInstance(t *testing.T) {
	a, b := Instance{Namespace: "team-a"}, Instance{Namespace: "team-b"}
	got, err := SetCorefileSection(kindCorefile, a.Namespace, rewriteBlock(a, dataEndpoints(twoRDS())))
	if err != nil {
		t.Fatal(err)
	}
	_, err = SetCorefileSection(got, b.Namespace, rewriteBlock(b, dataEndpoints(twoRDS())))
	if err == nil || !strings.Contains(err.Error(), "instance team-a already rewrites the name app-db.") {
		t.Errorf("err = %v", err)
	}
	// Re-installing the owner is not a collision.
	if _, err := SetCorefileSection(got, a.Namespace, rewriteBlock(a, dataEndpoints(twoRDS()))); err != nil {
		t.Errorf("re-installing team-a: %v", err)
	}
}

// CoreDNS's rewrite plugin matches with Go's regexp: compiled as it does,
// the rules of two instances rewrite each declared name, to its own
// instance's Service, and no other name, however close.
func TestCorefileRewritesOnlyDeclaredNames(t *testing.T) {
	a, b := Instance{Namespace: "team-a"}, Instance{Namespace: "team-b"}
	cf, err := SetCorefileSection(kindCorefile, a.Namespace, rewriteBlock(a, dataEndpoints(twoRDS())))
	if err != nil {
		t.Fatal(err)
	}
	if cf, err = SetCorefileSection(cf, b.Namespace, rewriteBlock(b, dataEndpoints(cacheFile()))); err != nil {
		t.Fatal(err)
	}
	type rule struct {
		re *regexp.Regexp
		to string
	}
	var rules []rule
	for l := range strings.SplitSeq(cf, "\n") {
		if f := strings.Fields(l); len(f) == 4 && f[0] == "name" && f[1] == "regex" {
			rules = append(rules, rule{regexp.MustCompile(f[2]), f[3]})
		}
	}
	if len(rules) != 4 {
		t.Fatalf("%d rules in:\n%s", len(rules), cf)
	}
	rewrite := func(q string) []string {
		var to []string
		for _, r := range rules {
			if r.re.MatchString(q) {
				to = append(to, r.to)
			}
		}
		return to
	}
	for q, want := range map[string]string{
		"app-db.abc123.us-east-1.rds.amazonaws.com.":        "rds-app-db.team-a.svc.cluster.local.",
		"other.abc123.us-east-1.rds.amazonaws.com.":         "rds-other.team-a.svc.cluster.local.",
		"master.my-redis.abc123.use1.cache.amazonaws.com.":  "elasticache-my-redis.team-b.svc.cluster.local.",
		"replica.my-redis.abc123.use1.cache.amazonaws.com.": "elasticache-my-redis-ro.team-b.svc.cluster.local.",
	} {
		if got := rewrite(q); len(got) != 1 || got[0] != want {
			t.Errorf("%s rewrites to %v, want %s", q, got, want)
		}
	}
	for _, q := range []string{
		"undeclared.abc123.us-east-1.rds.amazonaws.com.",  // another instance in the same account
		"xapp-db.abc123.us-east-1.rds.amazonaws.com.",     // a prefix
		"db.app-db.abc123.us-east-1.rds.amazonaws.com.",   // a subdomain
		"app-db.abc123.us-east-1.rds.amazonaws.com.evil.", // a suffix
		"app-dbXabc123.us-east-1.rds.amazonaws.com.",      // a dot is not a wildcard
		"app-db.abc123.us-east-1.rds.amazonaws.com",       // unqualified
		"rds.us-east-1.amazonaws.com.",                    // the RDS API itself
		"sts.amazonaws.com.",
		"s3.us-east-1.amazonaws.com.",
		"replica2.my-redis.abc123.use1.cache.amazonaws.com.",
	} {
		if got := rewrite(q); len(got) != 0 {
			t.Errorf("undeclared name %s is rewritten to %v", q, got)
		}
	}
}

// vcluster's CoreDNS runs unprivileged: its root server block is .:1053, which
// the Service maps 53 to. The section goes inside that block, and the first
// one, never a block for another zone, and uninstall restores the Corefile.
const vclusterCorefile = `cluster.local:1053 {
    kubernetes cluster.local
}
.:1053 {
    errors
    health
    kubernetes cluster.local in-addr.arpa ip6.arpa {
        pods insecure
        fallthrough in-addr.arpa ip6.arpa
    }
    forward . /etc/resolv.conf
    cache 30
}
import /etc/coredns/custom/*.server`

func TestCorefileRootBlockOnAnyPort(t *testing.T) {
	in := Instance{Namespace: "chaos-1"}
	lines := rewriteBlock(in, dataEndpoints(cacheFile()))
	got, err := SetCorefileSection(vclusterCorefile, in.Namespace, lines)
	if err != nil {
		t.Fatal(err)
	}
	root := strings.Index(got, ".:1053 {")
	if root < 0 || strings.Index(got, corefileBegin) < root ||
		strings.Index(got, corefileBegin) > strings.Index(got, "    errors") {
		t.Errorf("section not at the top of the .:1053 block:\n%s", got)
	}
	if back, err := SetCorefileSection(got, in.Namespace, nil); err != nil || back != vclusterCorefile {
		t.Errorf("uninstall left %v:\n%s", err, back)
	}
	for line, want := range map[string]bool{
		".:53 {": true, ".:1053 {": true, ". {": true, "  .:53{": true,
		"cluster.local:53 {": false, ".:53": false, "# .:53 {": false,
	} {
		if rootServerBlock(line) != want {
			t.Errorf("rootServerBlock(%q) = %v", line, !want)
		}
	}
	if _, err := SetCorefileSection("cluster.local:53 {\n}\n", in.Namespace, lines); err == nil {
		t.Error("a Corefile with no root block took a section")
	}
}
