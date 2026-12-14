// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package lb stands in for a cloud load balancer controller (the AWS Load
// Balancer Controller's service.k8s.aws/nlb, for one): for each LoadBalancer
// Service of a class it serves, it runs a small proxy container beside the
// kind nodes that publishes the Service's ports on this machine and forwards
// them to the Service's node ports, and writes the address into the
// Service's status, as a cloud controller writes the NLB's.
//
// It runs as a container on the kind network, beside the nodes, with the
// docker socket, because the proxies it starts are containers there too.
package lb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Labels on the proxy containers.
const (
	LabelCluster = "kind-eks.lb/cluster"
	labelService = "kind-eks.lb/service"
	labelSpec    = "kind-eks.lb/spec"
)

// Controller reconciles LoadBalancer Services into proxy containers.
type Controller struct {
	CS      kubernetes.Interface
	Log     *log.Logger
	docker  *dockerAPI
	Cluster string
	Image   string
	Address string
	Network string
	Classes []string
	Default bool
}

// Run reconciles every interval until ctx ends.
func (c *Controller) Run(ctx context.Context, socket string, interval time.Duration) error {
	c.docker = newDockerAPI(socket)
	c.Log.Printf("serving LoadBalancer classes %s on %s", strings.Join(c.Classes, ", "), c.Address)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := c.reconcile(ctx); err != nil {
			c.Log.Printf("reconcile: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// proxySpec is what one Service's proxy container must be.
type proxySpec struct {
	name  string
	key   string
	hash  string
	ports []portMap
}

type portMap struct {
	port, nodePort int32
}

func (c *Controller) serves(s *corev1.Service) bool {
	if s.Spec.Type != corev1.ServiceTypeLoadBalancer {
		return false
	}
	if s.Spec.LoadBalancerClass == nil {
		return c.Default
	}
	return slices.Contains(c.Classes, *s.Spec.LoadBalancerClass)
}

func (c *Controller) reconcile(ctx context.Context) error {
	svcs, err := c.CS.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	want := map[string]proxySpec{}
	for i := range svcs.Items {
		s := &svcs.Items[i]
		if !c.serves(s) {
			continue
		}
		spec, ok := c.spec(s)
		if !ok {
			continue // node ports not allocated yet
		}
		want[spec.key] = spec
		if serr := c.setStatus(ctx, s); serr != nil {
			c.Log.Printf("%s: status: %v", spec.key, serr)
		}
	}
	have, err := c.docker.list(ctx, LabelCluster+"="+c.Cluster)
	if err != nil {
		return err
	}
	for _, ct := range have {
		key := ct.Labels[labelService]
		w, ok := want[key]
		if ok && ct.Labels[labelSpec] == w.hash && ct.State == "running" {
			delete(want, key)
			continue
		}
		c.Log.Printf("%s: removing proxy %s", key, strings.Join(ct.Names, ","))
		if err := c.docker.remove(ctx, ct.ID); err != nil {
			return err
		}
	}
	for _, w := range want {
		if err := c.start(ctx, w); err != nil {
			c.Log.Printf("%s: %v", w.key, err)
		}
	}
	return nil
}

func (c *Controller) spec(s *corev1.Service) (proxySpec, bool) {
	key := s.Namespace + "/" + s.Name
	var ports []portMap
	for _, p := range s.Spec.Ports {
		if p.Protocol != "" && p.Protocol != corev1.ProtocolTCP {
			c.Log.Printf("%s: port %d/%s skipped (TCP only)", key, p.Port, p.Protocol)
			continue
		}
		if p.NodePort == 0 {
			return proxySpec{}, false
		}
		ports = append(ports, portMap{port: p.Port, nodePort: p.NodePort})
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].port < ports[j].port })
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%s|%v", c.Image, c.Address, c.Cluster, ports))
	return proxySpec{
		name:  containerName(c.Cluster, s.Namespace, s.Name),
		key:   key,
		ports: ports,
		hash:  hex.EncodeToString(sum[:])[:16],
	}, true
}

// containerName is a docker-valid name for a Service's proxy.
func containerName(cluster, ns, n string) string {
	return "kind-eks-lb-" + cluster + "-" + ns + "-" + n
}

func (c *Controller) start(ctx context.Context, w proxySpec) error {
	target := c.Cluster + "-control-plane"
	req := createRequest{
		Image:        c.Image,
		Cmd:          []string{"proxy"},
		Labels:       map[string]string{LabelCluster: c.Cluster, labelService: w.key, labelSpec: w.hash},
		ExposedPorts: map[string]struct{}{},
		HostConfig: hostConfig{
			NetworkMode:   c.Network,
			RestartPolicy: map[string]string{"Name": "unless-stopped"},
			PortBindings:  map[string][]portBinding{},
		},
	}
	for _, p := range w.ports {
		port := strconv.Itoa(int(p.port))
		req.Cmd = append(req.Cmd, fmt.Sprintf("-map=%d=%s:%d", p.port, target, p.nodePort))
		req.ExposedPorts[port+"/tcp"] = struct{}{}
		req.HostConfig.PortBindings[port+"/tcp"] = []portBinding{{HostIP: c.Address, HostPort: port}}
	}
	id, err := c.docker.create(ctx, w.name, req)
	if err != nil {
		return err
	}
	if err := c.docker.start(ctx, id); err != nil {
		if rerr := c.docker.remove(ctx, id); rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	c.Log.Printf("%s: publishing %s on %s", w.key, portList(w.ports), c.Address)
	return nil
}

func portList(ps []portMap) string {
	s := make([]string, 0, len(ps))
	for _, p := range ps {
		s = append(s, strconv.Itoa(int(p.port)))
	}
	return strings.Join(s, ",")
}

func (c *Controller) setStatus(ctx context.Context, s *corev1.Service) error {
	ing := s.Status.LoadBalancer.Ingress
	if len(ing) == 1 && ing[0].IP == c.Address {
		return nil
	}
	s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: c.Address}}
	_, err := c.CS.CoreV1().Services(s.Namespace).UpdateStatus(ctx, s, metav1.UpdateOptions{FieldManager: "kind-eks"})
	return err
}

// Cleanup removes every proxy container of a cluster (on delete).
func Cleanup(ctx context.Context, socket, cluster string) error {
	d := newDockerAPI(socket)
	cs, err := d.list(ctx, LabelCluster+"="+cluster)
	if err != nil {
		return err
	}
	for _, ct := range cs {
		if err := d.remove(ctx, ct.ID); err != nil {
			return err
		}
	}
	return nil
}
