// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

const (
	corefileBegin = "    # kind-aws: begin (managed; edits here are replaced)"
	corefileEnd   = "    # kind-aws: end"
	// corefileSection starts an instance's section of the block; its
	// namespace follows. Before sections, the block was one list of rules,
	// all the kind-aws cluster's own (DefaultInstance's).
	corefileSection = "    # kind-aws: instance "
	nameRegex       = "        name regex "
)

// endpoint is a name a data service (RDS, ElastiCache, MSK, ...) answers to in
// AWS, and the stand-in Service in the instance's namespace that answers it
// here.
type endpoint struct {
	Name    string
	Service string
}

// dataEndpoints are every data service's endpoints, in a fixed order (by
// service, then as kind-aws.yml lists them), so the Corefile only changes
// when the file does.
func dataEndpoints(f *config.File) []endpoint {
	eps := make([]endpoint, 0, len(f.RDS)+2*len(f.ElastiCache))
	for _, r := range f.RDS {
		eps = append(eps, endpoint{Name: r.Endpoint, Service: r.ServiceName()})
	}
	for _, e := range f.ElastiCache {
		if e.ClusterModeEnabled() {
			eps = append(eps, endpoint{Name: e.ConfigurationEndpoint, Service: e.ServiceName()})
			for i, n := range e.NodeEndpoints() {
				eps = append(eps, endpoint{Name: n, Service: cacheNodeHost(e, i)})
			}
			continue
		}
		eps = append(eps, endpoint{Name: e.PrimaryEndpoint, Service: e.ServiceName()})
		if e.ReaderEndpoint != "" {
			eps = append(eps, endpoint{Name: e.ReaderEndpoint, Service: e.ReaderServiceName()})
		}
	}
	for _, m := range f.AllMSK() {
		for i, b := range m.Brokers {
			eps = append(eps, endpoint{Name: b, Service: m.BrokerServiceName(i)})
		}
		if b := m.ServerlessBootstrap(); b != "" {
			eps = append(eps, endpoint{Name: b, Service: mskBootstrapServiceName(m)})
		}
	}
	return eps
}

// rewriteBlock is an instance's section of the Corefile block for eps: one
// rewrite per name, to the Service in the instance's namespace.
func rewriteBlock(in Instance, eps []endpoint) []string {
	block := make([]string, 0, 4*len(eps))
	for _, e := range eps {
		block = append(block, rewriteRule(e.Name, in.host(e.Service))...)
	}
	return block
}

// corednsRewrite makes each of an instance's data service endpoints resolve,
// inside the cluster, to its stand-in Service, and answer under the
// endpoint's own name, so clients connect to the hostname they were given.
// Only the instance's own section changes; an empty eps removes it. The
// section is kept where the cluster's CoreDNS keeps configuration across
// restarts: the Corefile's managed block, or on k3s a key of its own in
// coredns-custom (corednscustom.go).
func corednsRewrite(ctx context.Context, w io.Writer, c *kube.Client, in Instance, eps []endpoint) error {
	if in.Corefile != nil {
		return corednsRewriteStore(ctx, w, c, in, eps, in.Corefile)
	}
	lines := rewriteBlock(in, eps)
	changed := false
	// Instances share the ConfigMap: another one's edit in between is read
	// again, never overwritten.
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cfg, err := readCoreDNS(ctx, c.CS)
		if err != nil {
			return err
		}
		ch, err := cfg.write(ctx, c.CS, in.Namespace, lines)
		changed = changed || ch
		return err
	})
	if err != nil || !changed {
		return err
	}
	if len(eps) == 0 {
		output.Progress(w, "  coredns: %s's section removed", in.Namespace)
	} else {
		output.Progress(w, "  coredns: %d endpoint(s) rewritten for %s", len(eps), in.Namespace)
	}
	return restartCoreDNS(ctx, c)
}

const (
	kubeSystem = "kube-system"
	coreDNS    = "coredns"
)

func rewriteRule(from, to string) []string {
	return []string{
		"    rewrite stop {",
		nameRegex + anchored(from) + " " + to + ".",
		"        answer name " + anchored(to) + " " + from + ".",
		"    }",
	}
}

// anchored is the regex matching exactly the name s, and nothing else.
func anchored(s string) string { return "^" + regexp.QuoteMeta(s+".") + "$" }

// corefileSections are the sections of kind-aws's block in corefile, by
// namespace, and the Corefile with the block taken out. Rules before any
// section marker are a block written before sections existed: they are
// DefaultInstance's.
func corefileSections(corefile string) (rest []string, sections map[string][]string) {
	sections = map[string][]string{}
	in, cur := false, Namespace
	for l := range strings.SplitSeq(corefile, "\n") {
		switch {
		case l == corefileBegin:
			in, cur = true, Namespace
		case in && l == corefileEnd:
			in = false
		case in && strings.HasPrefix(l, corefileSection):
			cur = strings.TrimPrefix(l, corefileSection)
		case in:
			sections[cur] = append(sections[cur], l)
		default:
			rest = append(rest, l)
		}
	}
	return rest, sections
}

// CorefileSection is an instance's section of kind-aws's block in corefile,
// or nil.
func CorefileSection(corefile, namespace string) []string {
	_, sections := corefileSections(corefile)
	return sections[namespace]
}

// SetCorefileSection replaces the namespace's section of kind-aws's block in
// the root server block of a Corefile, or removes it when lines is empty,
// leaving every other instance's section as it was. The block goes when its
// last section does. A name another instance already rewrites is refused:
// CoreDNS would answer it with whichever rule came first.
func SetCorefileSection(corefile, namespace string, lines []string) (string, error) {
	rest, sections := corefileSections(corefile)
	if err := refuseShared(sections, namespace, lines); err != nil {
		return "", err
	}
	delete(sections, namespace)
	if len(lines) > 0 {
		sections[namespace] = lines
	}
	if len(sections) == 0 {
		return strings.Join(rest, "\n"), nil
	}
	names := make([]string, 0, len(sections))
	for ns := range sections {
		names = append(names, ns)
	}
	sort.Strings(names)
	block := []string{corefileBegin}
	for _, ns := range names {
		block = append(block, corefileSection+ns)
		block = append(block, sections[ns]...)
	}
	block = append(block, corefileEnd)
	for i, l := range rest {
		if rootServerBlock(l) {
			res := append(append(append([]string{}, rest[:i+1]...), block...), rest[i+1:]...)
			return strings.Join(res, "\n"), nil
		}
	}
	return "", errors.New("the Corefile has no root server block (.:53 or another port)")
}

// rootBlock is a Corefile's root zone server block opening, on any port:
// kind's and EKS's .:53, vcluster's unprivileged .:1053, or a bare ".".
var rootBlock = regexp.MustCompile(`^\.(:\d+)?\s*\{`)

// rootServerBlock reports whether line opens the root server block.
func rootServerBlock(line string) bool { return rootBlock.MatchString(strings.TrimSpace(line)) }

// refuseShared is an error when lines rewrite a name another namespace's
// section already does.
func refuseShared(sections map[string][]string, namespace string, lines []string) error {
	mine := map[string]bool{}
	for _, n := range rewrittenNames(lines) {
		mine[n] = true
	}
	for ns, ls := range sections {
		if ns == namespace {
			continue
		}
		for _, n := range rewrittenNames(ls) {
			if mine[n] {
				return fmt.Errorf("instance %s already rewrites the name %s; an endpoint name may "+
					"belong to one instance per cluster", ns, n)
			}
		}
	}
	return nil
}

// rewrittenNames are the names a section's rules rewrite.
func rewrittenNames(section []string) []string {
	var names []string
	for _, l := range section {
		if f := strings.Fields(l); strings.HasPrefix(l, nameRegex) && len(f) > 2 {
			names = append(names, regexName(f[2]))
		}
	}
	return names
}

// regexName is the name an anchored regex matches.
func regexName(re string) string {
	re = strings.TrimSuffix(strings.TrimPrefix(re, "^"), "$")
	return strings.TrimSuffix(strings.ReplaceAll(re, `\.`, "."), ".")
}

// restartCoreDNS rolls CoreDNS so the new Corefile takes effect now rather
// than at the reload plugin's next check.
func restartCoreDNS(ctx context.Context, c *kube.Client) error {
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kind-aws/restarted":%q}}}}}`,
		metav1.Now().UTC().Format("2006-01-02T15:04:05Z"))
	_, err := c.CS.AppsV1().Deployments(kubeSystem).Patch(ctx, coreDNS, types.StrategicMergePatchType,
		[]byte(patch), metav1.PatchOptions{FieldManager: kube.FieldManager})
	return err
}
