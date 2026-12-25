// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"

	"github.com/blairham/kind-aws/addons/alb"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/podidentity"
	"github.com/blairham/kind-aws/addons/stack"
	"github.com/blairham/kind-aws/internal/lb"
	"github.com/blairham/kind-aws/internal/s3sync"
)

// signalContext ends on SIGTERM or SIGINT.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
}

func healthz(mux *http.ServeMux) {
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("ok\n")); err != nil {
			return // the prober went away
		}
	})
}

// serve runs srv until ctx ends.
func serve(ctx context.Context, srv *http.Server, ln net.Listener, certFile, keyFile string) error {
	errc := make(chan error, 1)
	go func() {
		if certFile != "" {
			errc <- srv.ServeTLS(ln, certFile, keyFile)
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		// ctx is done; shutting down still deserves a few seconds
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}

// WebhookOptions are the webhook's options.
type WebhookOptions struct {
	ConfigSecret string `long:"config-secret" required:"true"`
	TLSDir       string `long:"tls-dir"       required:"true"`
	Listen       string `long:"listen"                        default:":8443"`
	// TrustImage is the image a pod labeled for kind-aws's CAs gets its
	// bundle from (ca-bundle): the webhook's own.
	TrustImage string `long:"trust-image"`
}

// WebhookCommand runs the pod identity webhook (in the cluster).
type WebhookCommand struct {
	Meta
	opts WebhookOptions
}

// Synopsis implements cli.Command.
func (c *WebhookCommand) Synopsis() string {
	return "Run the pod identity webhook (kind-aws's own pods)"
}

// Help implements cli.Command.
func (c *WebhookCommand) Help() string {
	return "Usage: kind-aws webhook -config-secret=<namespace>/<name> -tls-dir=<dir> [-listen=:8443] [-trust-image=<image>]"
}

// Run implements cli.Command.
func (c *WebhookCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdWebhook, false, &c.opts, args); !ok {
		return ExitUsage
	}
	logger := log.New(c.Err, "webhook: ", log.LstdFlags)
	ctx, cancel := signalContext()
	defer cancel()
	source, err := secretConfig(c.opts.ConfigSecret)
	if err != nil {
		return c.result(err)
	}
	go ensureBuckets(ctx, logger, source)
	mux := http.NewServeMux()
	healthz(mux)
	wh := &podidentity.Webhook{Log: logger, Config: source}
	if c.opts.TrustImage != "" {
		cfg, cerr := kube.Config("")
		if cerr != nil {
			return c.result(cerr)
		}
		kc, kerr := kube.New(cfg)
		if kerr != nil {
			return c.result(kerr)
		}
		wh.TrustImage, wh.CAs = c.opts.TrustImage, podidentity.SecretCAs(kc.CS, stack.CertManagerNamespace, stack.CASecret)
	}
	mux.Handle("/mutate", wh)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", c.opts.Listen)
	if err != nil {
		return c.result(err)
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}
	logger.Printf("listening on %s", c.opts.Listen)
	return c.result(serve(ctx, srv, ln, filepath.Join(c.opts.TLSDir, "tls.crt"), filepath.Join(c.opts.TLSDir, "tls.key")))
}

// secretConfig is the in-cluster client's view of the config Secret named
// <namespace>/<name>.
func secretConfig(ref string) (podidentity.ConfigSource, error) {
	ns, name, ok := strings.Cut(ref, "/")
	if !ok || ns == "" || name == "" {
		return nil, fmt.Errorf("-config-secret=%s: want <namespace>/<name>", ref)
	}
	cfg, err := kube.Config("")
	if err != nil {
		return nil, err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return nil, err
	}
	return podidentity.SecretConfig(kc.CS, ns, name), nil
}

// ensureBuckets creates the S3 stand-in's buckets once it answers.
func ensureBuckets(ctx context.Context, logger *log.Logger, source podidentity.ConfigSource) {
	for {
		cfg, err := source(ctx)
		if err == nil && (cfg.Admin == nil || len(cfg.Buckets) == 0) {
			return
		}
		if err == nil {
			c := s3sync.New(cfg.S3Endpoint, cfg.Region, cfg.Admin.AccessKeyID, cfg.Admin.SecretAccessKey)
			if err = s3sync.EnsureBuckets(ctx, c, cfg.Buckets); err == nil {
				logger.Printf("buckets ready: %v", cfg.Buckets)
				return
			}
		}
		logger.Printf("buckets: %v (retrying)", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// AgentOptions are the agent's options.
type AgentOptions struct {
	ConfigSecret string `long:"config-secret" required:"true"`
	// Lifetime is how long a pod's credentials last (EKS's 6h by default);
	// shorter only to watch expiry and refresh happen.
	Lifetime time.Duration `long:"credential-lifetime"`
}

// AgentCommand runs the pod identity agent (on every node).
type AgentCommand struct {
	Meta
	opts AgentOptions
}

// Synopsis implements cli.Command.
func (c *AgentCommand) Synopsis() string { return "Run the pod identity agent (kind-aws's own pods)" }

// Help implements cli.Command.
func (c *AgentCommand) Help() string {
	return "Usage: kind-aws agent -config-secret=<namespace>/<name> [-credential-lifetime=<duration>]"
}

// Run implements cli.Command.
func (c *AgentCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdAgent, false, &c.opts, args); !ok {
		return ExitUsage
	}
	logger := log.New(c.Err, "agent: ", log.LstdFlags)
	ctx, cancel := signalContext()
	defer cancel()
	if err := podidentity.AddAgentAddress(); err != nil {
		return c.result(err)
	}
	cfg, err := kube.Config("")
	if err != nil {
		return c.result(err)
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return c.result(err)
	}
	ns, name, ok := strings.Cut(c.opts.ConfigSecret, "/")
	if !ok || ns == "" || name == "" {
		return c.result(fmt.Errorf("-config-secret=%s: want <namespace>/<name>", c.opts.ConfigSecret))
	}
	mux := http.NewServeMux()
	healthz(mux)
	mux.Handle("/v1/credentials", &podidentity.Agent{
		Log: logger, CS: kc.CS, Config: podidentity.SecretConfig(kc.CS, ns, name), Lifetime: c.opts.Lifetime,
	})
	var lc net.ListenConfig
	addr := net.JoinHostPort(podidentity.AgentAddress, strconv.Itoa(podidentity.AgentPort))
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return c.result(err)
	}
	logger.Printf("listening on %s", addr)
	// Port 80, for pods admitted before the agent moved off it; a failure
	// there leaves the agent serving the pods given AgentPort.
	legacy := net.JoinHostPort(podidentity.AgentAddress, strconv.Itoa(podidentity.LegacyAgentPort))
	if lln, lerr := lc.Listen(ctx, "tcp", legacy); lerr != nil {
		logger.Printf("not listening on %s: %v", legacy, lerr)
	} else {
		logger.Printf("listening on %s", legacy)
		go func() {
			if serr := serve(ctx, &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}, lln, "", ""); serr != nil {
				logger.Printf("%s: %v", legacy, serr)
			}
		}()
	}
	return c.result(serve(ctx, &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}, ln, "", ""))
}

// LBControllerOptions are the load balancer controller's options.
type LBControllerOptions struct {
	Cluster string   `long:"cluster" required:"true"`
	Image   string   `long:"image"   required:"true"`
	Address string   `long:"address"                 default:"127.0.0.1"`
	Network string   `long:"network"                 default:"kind"`
	Socket  string   `long:"socket"                  default:"/var/run/docker.sock"`
	Classes []string `long:"class"`
	Default bool     `long:"default"`
}

// LBControllerCommand runs the load balancer controller (beside the nodes).
type LBControllerCommand struct {
	Meta
	opts LBControllerOptions
}

// Synopsis implements cli.Command.
func (c *LBControllerCommand) Synopsis() string { return "Run the load balancer controller" }

// Help implements cli.Command.
func (c *LBControllerCommand) Help() string {
	return "Usage: kind-aws lb-controller -cluster=<name> -image=<ref> [-class=<class>]... [-default]\n" +
		"    [-address=127.0.0.1] [-network=kind] [-socket=/var/run/docker.sock]"
}

// Run implements cli.Command.
func (c *LBControllerCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdLBController, false, &c.opts, args); !ok {
		return ExitUsage
	}
	kcData := getenv("KUBECONFIG")
	if kcData == "" {
		return c.result(errors.New("KIND_AWS_KUBECONFIG is not set"))
	}
	cfg, err := kube.ConfigFromBytes([]byte(kcData))
	if err != nil {
		return c.result(err)
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return c.result(err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	ctl := &lb.Controller{
		Log: log.New(c.Err, "lb: ", log.LstdFlags), CS: kc.CS, Cluster: c.opts.Cluster, Image: c.opts.Image,
		Address: c.opts.Address, Network: c.opts.Network, Classes: c.opts.Classes, Default: c.opts.Default,
	}
	return c.result(ctl.Run(ctx, c.opts.Socket, 2*time.Second))
}

// ProxyOptions are a proxy container's options.
type ProxyOptions struct {
	ID   string   `long:"id"`
	Maps []string `long:"map" required:"true"`
}

// ProxyCommand forwards a Service's published ports (a proxy container).
type ProxyCommand struct {
	Meta
	opts ProxyOptions
}

// Synopsis implements cli.Command.
func (c *ProxyCommand) Synopsis() string { return "Forward published ports to node ports" }

// Help implements cli.Command.
func (c *ProxyCommand) Help() string {
	return "Usage: kind-aws proxy -id=<cluster>/<service> -map=PORT=HOST:PORT..."
}

// Run implements cli.Command.
func (c *ProxyCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdProxy, false, &c.opts, args); !ok {
		return ExitUsage
	}
	maps := make([]lb.Mapping, 0, len(c.opts.Maps))
	for _, s := range c.opts.Maps {
		m, err := lb.ParseMapping(s)
		if err != nil {
			return c.usage(cmdProxy, err.Error())
		}
		maps = append(maps, m)
	}
	ctx, cancel := signalContext()
	defer cancel()
	err := lb.Proxy(ctx, log.New(c.Err, "proxy: ", log.LstdFlags), c.opts.ID, maps)
	if err != nil {
		return c.result(fmt.Errorf("proxy: %w", err))
	}
	return 0
}

// ALBOptions are the ALB router's options.
type ALBOptions struct {
	Namespace string `long:"namespace" required:"true"`
	Service   string `long:"service"   required:"true"`
	Class     string `long:"class"`
	Address   string `long:"address"                   default:"127.0.0.1"`
	// ServiceAddress puts the address the Service is given in the Ingresses'
	// status instead of Address: on a cluster whose own load balancer
	// publishes it.
	ServiceAddress bool     `long:"service-address"`
	Health         string   `long:"health"          default:":10254"`
	Issuer         string   `long:"issuer"`
	HostPorts      []string `long:"host-port"`
}

// ALBCommand runs the ALB stand-in's router (in the cluster).
type ALBCommand struct {
	Meta
	opts ALBOptions
}

// Synopsis implements cli.Command.
func (c *ALBCommand) Synopsis() string { return "Serve Ingresses of class alb" }

// Help implements cli.Command.
func (c *ALBCommand) Help() string {
	return "Usage: kind-aws alb -namespace=<ns> -service=<name> [-class=<class>]\n" +
		"    [-address=127.0.0.1 | -service-address] [-health=:10254] [-issuer=<cluster issuer>]\n" +
		"    [-host-port=LISTEN=HOST]...\n\n" +
		"  Without -class the Service is the cluster's default load balancer's; with\n" +
		"  -service-address the Ingresses' status is the address it gives the Service."
}

// Run implements cli.Command.
func (c *ALBCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdALB, false, &c.opts, args); !ok {
		return ExitUsage
	}
	hostPorts := map[int32]int32{}
	for _, hp := range c.opts.HostPorts {
		l, h, ok := strings.Cut(hp, "=")
		ln, lerr := strconv.ParseInt(l, 10, 32)
		hn, herr := strconv.ParseInt(h, 10, 32)
		if !ok || lerr != nil || herr != nil {
			return c.usage(cmdALB, fmt.Sprintf("-host-port=%s: want LISTEN=HOST", hp))
		}
		hostPorts[int32(ln)] = int32(hn)
	}
	cfg, err := kube.Config("")
	if err != nil {
		return c.result(err)
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return c.result(err)
	}
	var dyn dynamic.Interface
	if c.opts.Issuer != "" {
		if dyn, err = dynamic.NewForConfig(cfg); err != nil {
			return c.result(err)
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	logger := log.New(c.Err, "alb: ", log.LstdFlags)
	mux := http.NewServeMux()
	healthz(mux)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", c.opts.Health)
	if err != nil {
		return c.result(err)
	}
	go func() {
		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		if err := serve(ctx, srv, ln, "", ""); err != nil {
			logger.Printf("health: %v", err)
		}
	}()
	s := &alb.Server{
		CS:        kc.CS,
		Log:       logger,
		Namespace: c.opts.Namespace,
		Service:   c.opts.Service,
		Class:     c.opts.Class,
		Selector: map[string]string{
			"kind-aws/app": c.opts.Service,
		},
		Address:   albAddress(c.opts),
		HostPorts: hostPorts,
		Dyn:       dyn,
		Issuer:    c.opts.Issuer,
		Labels:    map[string]string{"app.kubernetes.io/managed-by": "kind-aws", "app.kubernetes.io/component": "alb"},
	}
	return c.result(s.Run(ctx, 2*time.Second))
}

// getenv reads KIND_AWS_<name>, falling back to the pre-rename KIND_EKS_<name>
// so a setting made for kind-eks keeps working.
func getenv(name string) string {
	if v := os.Getenv("KIND_AWS_" + name); v != "" {
		return v
	}
	return os.Getenv("KIND_EKS_" + name)
}

// CABundleOptions are ca-bundle's.
type CABundleOptions struct {
	Out    string `long:"out"    required:"true"`
	System string `long:"system"                 default:"/etc/ssl/certs/ca-certificates.crt"`
}

// CABundleCommand writes a pod's trust bundle (podidentity.InjectTrust): this
// image's public roots plus kind-aws's CAs, from KIND_AWS_CA.
type CABundleCommand struct {
	Meta
	opts CABundleOptions
}

// Synopsis implements cli.Command.
func (c *CABundleCommand) Synopsis() string {
	return "Write a pod's trust bundle with kind-aws's CAs (kind-aws's own init container)"
}

// Help implements cli.Command.
func (c *CABundleCommand) Help() string {
	return "Usage: kind-aws ca-bundle -out=<dir> [-system=/etc/ssl/certs/ca-certificates.crt]"
}

// Run implements cli.Command.
func (c *CABundleCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdCABundle, false, &c.opts, args); !ok {
		return ExitUsage
	}
	system, err := os.ReadFile(c.opts.System)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c.result(err)
	}
	write := func(name string) func([]byte) error {
		return func(b []byte) error { return os.WriteFile(filepath.Join(c.opts.Out, name), b, 0o644) } //nolint:gosec // public certificates
	}
	return c.result(podidentity.WriteBundle(system, []byte(os.Getenv(podidentity.CAEnv)),
		write(podidentity.TrustBundleFile), write(podidentity.TrustCAFile)))
}

// albAddress is the address the router writes into the Ingresses' status:
// empty, the Service's own, with -service-address.
func albAddress(o ALBOptions) string {
	if o.ServiceAddress {
		return ""
	}
	return o.Address
}
