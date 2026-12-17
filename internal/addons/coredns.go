// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
)

const (
	corefileBegin = "    # kind-aws: begin (managed; edits here are replaced)"
	corefileEnd   = "    # kind-aws: end"
)

// endpoint is a name a data service (RDS, ElastiCache, MSK, ...) answers to in
// AWS, and the stand-in Service in Namespace that answers it here.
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
		eps = append(eps, endpoint{Name: e.PrimaryEndpoint, Service: e.ServiceName()})
		if e.ReaderEndpoint != "" {
			eps = append(eps, endpoint{Name: e.ReaderEndpoint, Service: e.ReaderServiceName()})
		}
	}
	for _, m := range f.MSK {
		for i, b := range m.Brokers {
			eps = append(eps, endpoint{Name: b, Service: m.BrokerServiceName(i)})
		}
	}
	return eps
}

// rewriteBlock is kind-aws's Corefile block for eps: one rewrite per name.
func rewriteBlock(eps []endpoint) []string {
	block := make([]string, 0, 4*len(eps))
	for _, e := range eps {
		block = append(block, rewriteRule(e.Name, e.Service+"."+Namespace+".svc.cluster.local")...)
	}
	return block
}

// corednsRewrite makes each data service endpoint resolve, inside the
// cluster, to its stand-in Service, and answer under the endpoint's own
// name, so clients connect to the hostname they were given.
func corednsRewrite(ctx context.Context, w io.Writer, c *kube.Client, eps []endpoint) error {
	cms := c.CS.CoreV1().ConfigMaps("kube-system")
	cm, err := cms.Get(ctx, "coredns", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading the coredns ConfigMap: %w", err)
	}
	updated, err := SetCorefileBlock(cm.Data["Corefile"], rewriteBlock(eps))
	if err != nil {
		return err
	}
	if updated == cm.Data["Corefile"] {
		return nil
	}
	cm.Data["Corefile"] = updated
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{FieldManager: kube.FieldManager}); err != nil {
		return err
	}
	output.Progress(w, "  coredns: %d endpoint(s) rewritten", len(eps))
	return restartCoreDNS(ctx, c)
}

func rewriteRule(from, to string) []string {
	q := func(s string) string { return "^" + regexp.QuoteMeta(s+".") + "$" }
	return []string{
		"    rewrite stop {",
		"        name regex " + q(from) + " " + to + ".",
		"        answer name " + q(to) + " " + from + ".",
		"    }",
	}
}

// SetCorefileBlock replaces kind-aws's block in the root server block of a
// Corefile (or removes it when lines is empty).
func SetCorefileBlock(corefile string, lines []string) (string, error) {
	var out []string
	in := false
	for l := range strings.SplitSeq(corefile, "\n") {
		switch {
		case l == corefileBegin:
			in = true
		case in && l == corefileEnd:
			in = false
		case !in:
			out = append(out, l)
		}
	}
	if len(lines) == 0 {
		return strings.Join(out, "\n"), nil
	}
	for i, l := range out {
		if strings.HasPrefix(strings.TrimSpace(l), ".:53") {
			block := append(append([]string{corefileBegin}, lines...), corefileEnd)
			res := append(append(append([]string{}, out[:i+1]...), block...), out[i+1:]...)
			return strings.Join(res, "\n"), nil
		}
	}
	return "", fmt.Errorf("the Corefile has no .:53 server block")
}

// restartCoreDNS rolls CoreDNS so the new Corefile takes effect now rather
// than at the reload plugin's next check.
func restartCoreDNS(ctx context.Context, c *kube.Client) error {
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kind-aws/restarted":%q}}}}}`,
		metav1.Now().UTC().Format("2006-01-02T15:04:05Z"))
	_, err := c.CS.AppsV1().Deployments("kube-system").Patch(ctx, "coredns", types.StrategicMergePatchType,
		[]byte(patch), metav1.PatchOptions{FieldManager: kube.FieldManager})
	return err
}
