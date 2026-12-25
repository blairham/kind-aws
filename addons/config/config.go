// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package config reads kind-aws.yml: the shape of the EKS cluster a kind
// cluster stands in for, and the AWS services it depends on.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"
)

// DefaultFile is the file name looked for when none is given.
const DefaultFile = "kind-aws.yml"

// LegacyFile is the pre-rename name, read when DefaultFile does not exist so
// that a directory written for kind-eks keeps working unchanged.
const LegacyFile = "kind-eks.yml"

// Defaults.
const (
	DefaultRegion = "us-east-1"
	// DefaultInstanceType is what a node group's nodes stand in for without
	// instanceType:, EKS's own default for a managed node group.
	DefaultInstanceType = "t3.medium"
	DefaultAddress      = "127.0.0.1"
	DefaultS3Port       = 8333
	DefaultMySQLPort    = 3306
	DefaultECRPort      = 5001
	// OwnClass is the load balancer class of kind-aws's own Services (the S3
	// endpoint); the load balancer controller always serves it.
	OwnClass = "kind-aws.blairham.github.io/lb"
)

// File is kind-aws.yml.
type File struct {
	S3            *S3             `json:"s3,omitempty"`
	ECR           *ECR            `json:"ecr,omitempty"`
	Name          string          `json:"name"`
	NodeImage     string          `json:"nodeImage,omitempty"`
	Region        string          `json:"region,omitempty"`
	Path          string          `json:"-"`
	Dir           string          `json:"-"`
	NodeGroups    []NodeGroup     `json:"nodeGroups,omitempty"`
	StorageClass  []string        `json:"storageClasses,omitempty"`
	RDS           []RDS           `json:"rds,omitempty"`
	ElastiCache   []ElastiCache   `json:"elasticache,omitempty"`
	MSK           []MSK           `json:"msk,omitempty"`
	MSKServerless []MSKServerless `json:"mskServerless,omitempty"`
	PodIdentity   []Association   `json:"podIdentity,omitempty"`
	LoadBalancer  LoadBalancer    `json:"loadBalancer"`
	// AdoptContext and AdoptKubeconfig (context:, kubeconfig:) make a
	// services-only file for kind-compose's provider target: the services
	// go into a namespace of that existing cluster, and kind-aws creates
	// nothing. The CLI's create and install refuse such a file.
	AdoptContext    string `json:"context,omitempty"`
	AdoptKubeconfig string `json:"kubeconfig,omitempty"`
	// AdoptVCluster (vcluster:) says the adopted context is a vcluster, and
	// where it runs: Pod Identity is then made on its host, as for
	// kind-compose's isolation: vcluster. A caller that makes its own
	// vclusters (kind-compose-provider) sets it.
	AdoptVCluster *AdoptedVCluster `json:"vcluster,omitempty"`
	// TakeOwnership (takeOwnership:) lets kind-compose's provider target take
	// over a cluster kind-aws create made: its first up records the project
	// as the cluster's creator, provided the file's cluster sections match
	// what is installed, and the cluster is then upgraded and deleted as one
	// the provider made. The CLI ignores it.
	TakeOwnership bool `json:"takeOwnership,omitempty"`
	// MountHome (mountHome:) asks kind-compose's provider target to mount the
	// home directory on every node of a cluster it creates, so a project's
	// bind mounts under it reach its pods. Off unless the file asks: it
	// exposes every file in the home directory to the cluster's nodes. The
	// CLI ignores it.
	MountHome bool `json:"mountHome,omitempty"`
	// HostMounts are host paths mounted on every node at the same path. Only
	// kind-compose's provider target sets them (the home directory, with
	// mountHome:); the CLI mounts nothing.
	HostMounts []string `json:"-"`
}

// NodeGroupLabel is the label EKS puts on a managed node group's nodes.
const NodeGroupLabel = "eks.amazonaws.com/nodegroup"

// NodeGroup is an EKS managed node group: Count worker nodes with the same
// labels and taints. GPUs advertises that many nvidia.com/gpu on each node,
// so pods that request a GPU schedule there (they run on the CPU).
type NodeGroup struct {
	Labels map[string]string `json:"labels,omitempty"`
	Name   string            `json:"name"`
	// InstanceType (instanceType:) is the EC2 instance type the nodes stand
	// in for, their node.kubernetes.io/instance-type label; default
	// DefaultInstanceType. Only the label: a node is as big as docker makes it.
	InstanceType string  `json:"instanceType,omitempty"`
	Taints       []Taint `json:"taints,omitempty"`
	// Zones (zones:) are the Availability Zones the nodes are spread over in
	// turn, as EKS spreads a group over its subnets' zones: each node's
	// topology.kubernetes.io/zone label. Default: the region's a, b and c.
	Zones []string `json:"zones,omitempty"`
	Count int      `json:"count,omitempty"`
	GPUs  int      `json:"gpus,omitempty"`
}

// Type is the instance type the group's nodes stand in for.
func (g NodeGroup) Type() string {
	if g.InstanceType == "" {
		return DefaultInstanceType
	}
	return g.InstanceType
}

// GroupZones are the zones a node group's nodes are spread over: its own, or
// the region's first three. They are computed, never written into the file,
// so a saved config stays as the user wrote it.
func (f *File) GroupZones(g NodeGroup) []string {
	if len(g.Zones) > 0 {
		return g.Zones
	}
	return DefaultZones(f.RegionName())
}

// DefaultZones are a region's first three Availability Zones.
func DefaultZones(region string) []string {
	return []string{region + "a", region + "b", region + "c"}
}

// RegionName is the file's region, defaulted for a file that was not loaded.
func (f *File) RegionName() string {
	if f.Region == "" {
		return DefaultRegion
	}
	return f.Region
}

// Taint is a node taint.
type Taint struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

// LoadBalancer configures the stand-in for the AWS Load Balancer Controller.
type LoadBalancer struct {
	// Address is the host address published ports bind to and the address
	// written into each Service's status; default 127.0.0.1.
	Address string `json:"address,omitempty"`
	// Classes are the loadBalancerClass values served, such as
	// service.k8s.aws/nlb.
	Classes []string `json:"classes,omitempty"`
	// Default also serves LoadBalancer Services with no class.
	Default bool `json:"default,omitempty"`
	// ALB, when present, also serves Ingresses of class alb.
	ALB *ALB `json:"alb,omitempty"`
}

// ALB is the Application Load Balancer stand-in: Ingresses of class alb,
// served on the load balancer address.
type ALB struct {
	// Ports publishes a listener port on another port of this machine
	// ("80": 8080), for a port this machine cannot or should not give it.
	Ports map[string]int32 `json:"ports,omitempty"`
	// Default makes alb the cluster's default IngressClass, so Ingresses
	// with no class are served too.
	Default bool `json:"default,omitempty"`
}

// HostPorts is ALB.Ports by number. It is empty without an alb: section and
// assumes Validate passed.
func (f *File) HostPorts() map[int32]int32 {
	out := map[int32]int32{}
	if f.LoadBalancer.ALB == nil {
		return out
	}
	for k, v := range f.LoadBalancer.ALB.Ports {
		n, err := strconv.ParseInt(k, 10, 32)
		if err == nil {
			out[int32(n)] = v
		}
	}
	return out
}

// RDS is one database instance, reached by its real endpoint name.
type RDS struct {
	// Parameters are the instance's DB parameter group: each becomes a
	// mysqld option, or a Postgres setting (-c), as RDS applies them.
	// rds.force_ssl is RDS's own, which localiam's proxy applies.
	Parameters map[string]string `json:"parameters,omitempty"`
	Endpoint   string            `json:"endpoint"`
	// Engine is mysql (the default) or postgres.
	Engine string `json:"engine,omitempty"`
	// Version is aws_db_instance's engine_version: MySQL's image tag, or a
	// Postgres major (and minor), which runs that major's pinned image.
	Version string `json:"version"`
	// DBName is aws_db_instance's db_name: a database created with the
	// instance.
	DBName         string `json:"dbName,omitempty"`
	MasterUsername string `json:"masterUsername"`
	// MasterPassword may name environment variables (${RDS_PASSWORD}); they
	// are expanded when the file is read, so the secret stays out of it.
	MasterPassword string `json:"masterPassword"`
	Storage        string `json:"storage,omitempty"`
	// ResourceID is the instance's resource id (aws_db_instance's
	// resource_id, db-...), which IAM names it by in rds-db:connect ARNs. AWS
	// assigns it, so it is given, never derived; without one the instance is
	// granted only through a * in that place.
	ResourceID string `json:"resourceId,omitempty"`
	Port       int32  `json:"port,omitempty"`
	// IAMDatabaseAuthenticationEnabled is aws_db_instance's
	// iam_database_authentication_enabled: localiam's proxy fronts the
	// instance and takes RDS IAM auth tokens beside the master user's
	// password (rdsiam.go).
	IAMDatabaseAuthenticationEnabled bool `json:"iamDatabaseAuthenticationEnabled,omitempty"`
}

// S3 is the S3 stand-in.
type S3 struct {
	Storage string   `json:"storage,omitempty"`
	Buckets []string `json:"buckets,omitempty"`
	Port    int32    `json:"port,omitempty"`
}

// ECR is the ECR stand-in: a registry every node pulls the named ECR
// registries' images from, and nothing else.
type ECR struct {
	Storage    string   `json:"storage,omitempty"`
	Registries []string `json:"registries"`
	Port       int32    `json:"port,omitempty"`
}

// ecrRegistry is an ECR registry host.
var ecrRegistry = regexp.MustCompile(`^[0-9]{12}\.dkr\.ecr(-fips)?\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

// HostAddress is the address this machine reaches published ports at.
func (f *File) HostAddress() string {
	switch f.LoadBalancer.Address {
	case "0.0.0.0", "::", "[::]":
		return DefaultAddress // bound everywhere, reached on loopback
	}
	return f.LoadBalancer.Address
}

// RegistryHost is the ECR stand-in's host:port on this machine: where
// kind-aws push and docker push send images.
func (f *File) RegistryHost() string {
	return fmt.Sprintf("%s:%d", f.HostAddress(), f.ECR.Port)
}

// MirroredHosts are the registry hosts every node pulls from the ECR
// stand-in: the ECR registries, and its own name on this machine, so an
// image pushed as <host:port>/<repo> runs under that name too.
func (f *File) MirroredHosts() []string {
	if f.ECR == nil {
		return nil
	}
	hosts := append([]string{}, f.ECR.Registries...)
	hosts = append(hosts, f.RegistryHost())
	if strings.HasPrefix(f.RegistryHost(), DefaultAddress+":") {
		hosts = append(hosts, fmt.Sprintf("localhost:%d", f.ECR.Port))
	}
	return hosts
}

// Association is an EKS Pod Identity association: pods running as the
// service account get the role's credentials.
type Association struct {
	S3             *S3Access          `json:"s3,omitempty"`
	RDS            *RDSAccess         `json:"rds,omitempty"`
	ElastiCache    *ElastiCacheAccess `json:"elastiCache,omitempty"`
	MSK            *MSKAccess         `json:"msk,omitempty"`
	Namespace      string             `json:"namespace"`
	ServiceAccount string             `json:"serviceAccount"`
	RoleARN        string             `json:"roleArn"`
	// S3Endpoint is the S3 stand-in this association's pods are given as
	// AWS_ENDPOINT_URL_S3, when it is not the cluster's own: kind-compose's
	// provider target points a project's pods at its own instance.
	S3Endpoint string `json:"s3Endpoint,omitempty"`
	// STSEndpoint is the STS stand-in its pods are given as
	// AWS_ENDPOINT_URL_STS, when it is not the cluster's own: a project in a
	// vcluster, which cannot resolve the cluster's, uses its instance's.
	STSEndpoint string `json:"stsEndpoint,omitempty"`
}

// AdoptedVCluster is a vcluster the file adopts: its name, and the host
// cluster's context and kubeconfig and the namespace it runs in there.
type AdoptedVCluster struct {
	Name           string `json:"name"`
	HostContext    string `json:"hostContext"`
	HostKubeconfig string `json:"hostKubeconfig,omitempty"`
	HostNamespace  string `json:"hostNamespace"`
}

// S3Access is what the role may do in the S3 stand-in.
type S3Access struct {
	Read  []string `json:"read,omitempty"`
	Write []string `json:"write,omitempty"`
}

// Key names an association uniquely.
func (a Association) Key() string { return a.Namespace + "/" + a.ServiceAccount }

// Identifier is the instance identifier: the endpoint's first label.
func (r RDS) Identifier() string {
	id, _, _ := strings.Cut(r.Endpoint, ".")
	return id
}

// ServiceName is the in-cluster Service the endpoint resolves to.
func (r RDS) ServiceName() string { return "rds-" + r.Identifier() }

// Load reads kind-aws.yml from path, or when path is empty from DefaultFile,
// falling back to LegacyFile only when DefaultFile does not exist.
func Load(path string) (*File, error) { return LoadWithEnv(path, os.Getenv) }

// LoadWithEnv is Load, expanding ${VAR} in the file's passwords with getenv
// instead of the process environment: a library caller passes the
// environment it was given.
func LoadWithEnv(path string, getenv func(string) string) (*File, error) {
	if path == "" {
		path = DefaultPath(".")
	}
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := parse(b, getenv, filepath.Dir(abs))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f.Path = abs
	return f, nil
}

// Parse is LoadWithEnv for a file's bytes, expanding ${VAR} with getenv (nil
// expands every variable to empty). It reads nothing else: no file, and not
// the process's environment. A relative path in it is relative to the
// current directory.
func Parse(b []byte, getenv func(string) string) (*File, error) {
	if getenv == nil {
		getenv = noEnv
	}
	return parse(b, getenv, "")
}

// parse reads and checks a cluster's file, with dir as its directory.
func parse(b []byte, getenv func(string) string, dir string) (*File, error) {
	var f File
	if err := yaml.UnmarshalStrict(b, &f); err != nil {
		return nil, err
	}
	f.Dir = dir
	f.defaultsWith(getenv)
	if f.Adopted() {
		return nil, errors.New("context: and kubeconfig: make a services-only file for kind-compose; " +
			"install its services with kind-aws services install -context instead")
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// DefaultPath is the file Load reads in dir when no path is given: DefaultFile,
// unless only LegacyFile exists there.
func DefaultPath(dir string) string {
	p := filepath.Join(dir, DefaultFile)
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		if _, lerr := os.Stat(filepath.Join(dir, LegacyFile)); lerr == nil {
			return filepath.Join(dir, LegacyFile)
		}
	}
	return p
}

// defaults fills what the file leaves out, expanding ${VAR} in passwords from
// the process environment.
func (f *File) defaults() { f.defaultsWith(os.Getenv) }

// defaultsWith is defaults, expanding ${VAR} with getenv.
func (f *File) defaultsWith(getenv func(string) string) {
	if f.Region == "" {
		f.Region = DefaultRegion
	}
	if f.LoadBalancer.Address == "" {
		f.LoadBalancer.Address = DefaultAddress
	}
	for i := range f.NodeGroups {
		if f.NodeGroups[i].Count == 0 {
			f.NodeGroups[i].Count = 1
		}
	}
	for i := range f.RDS {
		f.RDS[i].defaults(getenv)
	}
	for i := range f.ElastiCache {
		f.ElastiCache[i].defaults(getenv)
	}
	for i := range f.MSK {
		f.MSK[i].defaults(getenv)
		f.MSK[i].region = f.Region
	}
	if f.S3 != nil {
		if f.S3.Port == 0 {
			f.S3.Port = DefaultS3Port
		}
		if f.S3.Storage == "" {
			f.S3.Storage = "50Gi"
		}
	}
	if f.ECR != nil {
		if f.ECR.Port == 0 {
			f.ECR.Port = DefaultECRPort
		}
		if f.ECR.Storage == "" {
			f.ECR.Storage = "50Gi"
		}
	}
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// instanceType is an EC2 instance type: family (with generation and
// attributes) and size, as m5.large, m7gd.2xlarge or u-6tb1.metal.
var instanceType = regexp.MustCompile(`^[a-z][a-z0-9-]*\.[a-z0-9]+$`)

// isZoneOf reports whether z is an Availability Zone name of region: the
// region and one letter, as us-east-1a.
func isZoneOf(z, region string) bool {
	l, ok := strings.CutPrefix(z, region)
	return ok && len(l) == 1 && l[0] >= 'a' && l[0] <= 'z'
}

// Validate reports every problem in the file at once.
func (f *File) Validate() error {
	var errs []error
	if !dnsLabel.MatchString(f.Name) {
		errs = append(errs, fmt.Errorf("name %q: must be a DNS label (the kind cluster is kind-<name>)", f.Name))
	}
	errs = append(errs, f.validateNodeGroups()...)
	errs = append(errs, f.validateServices()...)
	errs = append(errs, f.validateECR()...)
	if alb := f.LoadBalancer.ALB; alb != nil {
		for k, v := range alb.Ports {
			if n, err := strconv.ParseInt(k, 10, 32); err != nil || n < 1 || n > 65535 {
				errs = append(errs, fmt.Errorf("loadBalancer.alb.ports: %q is not a port", k))
			}
			if v < 1 || v > 65535 {
				errs = append(errs, fmt.Errorf("loadBalancer.alb.ports %s: %d is not a port", k, v))
			}
		}
	}
	errs = append(errs, f.validateAssociations()...)
	errs = append(errs, f.validateRDSAccess()...)
	errs = append(errs, f.validateMSKAccess()...)
	errs = append(errs, f.validateElastiCacheAccess()...)
	if v := f.AdoptVCluster; v != nil {
		switch {
		case f.AdoptContext == "":
			errs = append(errs, errors.New("vcluster: names the vcluster that context: adopts, so it needs a context"))
		case v.Name == "" || v.HostContext == "" || v.HostNamespace == "":
			errs = append(errs, errors.New("vcluster: needs name, hostContext and hostNamespace"))
		}
	}
	return errors.Join(errs...)
}

// validateAssociations checks the podIdentity associations: each names a
// service account and a role, a service account has one association (EKS
// refuses a second), and S3 grants need the S3 stand-in.
func (f *File) validateAssociations() []error {
	var errs []error
	seen := map[string]bool{}
	for _, a := range f.PodIdentity {
		if a.Namespace == "" || a.ServiceAccount == "" || a.RoleARN == "" {
			errs = append(errs, fmt.Errorf("podIdentity: namespace, serviceAccount and roleArn are required (%s)", a.Key()))
		}
		if seen[a.Key()] {
			errs = append(errs, fmt.Errorf("podIdentity %s: the service account has two associations; EKS allows one", a.Key()))
		}
		seen[a.Key()] = true
		// One with an S3 endpoint of its own grants access there (a services
		// instance), not in this file's S3.
		if a.S3 != nil && f.S3 == nil && a.S3Endpoint == "" {
			errs = append(errs, fmt.Errorf("podIdentity %s: grants S3 access but there is no s3: section", a.Key()))
		}
	}
	return errs
}

// validateServices checks the services sections: RDS, ElastiCache and MSK.
func (f *File) validateServices() []error {
	var errs []error
	for _, r := range f.RDS {
		errs = append(errs, r.validateEngine()...)
		if r.Endpoint == "" || r.Version == "" || r.MasterUsername == "" {
			errs = append(errs, fmt.Errorf("rds %q: endpoint, version and masterUsername are required", r.Endpoint))
		}
	}
	errs = append(errs, f.validateRDSIAM()...)
	errs = append(errs, f.validateElastiCache()...)
	errs = append(errs, f.validateMSK()...)
	return append(errs, f.validateMSKServerless()...)
}

// LoadServices reads the services sections of kind-aws.yml (rds,
// elasticache, msk, s3, and podIdentity's grants) for an install into any cluster: the rest of the file
// must parse but is neither checked nor used, so the file a kind-aws cluster
// is made from serves as it is.
func LoadServices(path string) (*File, error) {
	if path == "" {
		path = DefaultPath(".")
	}
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := ParseServices(b, os.Getenv)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f.Path, f.Dir = abs, filepath.Dir(abs)
	return f, nil
}

// ParseServices is LoadServices for a file's bytes, expanding ${VAR} with
// getenv (nil expands every variable to empty). It reads nothing else: no
// file, and not the process's environment.
func ParseServices(b []byte, getenv func(string) string) (*File, error) {
	if getenv == nil {
		getenv = noEnv
	}
	var f File
	if err := yaml.UnmarshalStrict(b, &f); err != nil {
		return nil, err
	}
	f.defaultsWith(getenv)
	errs := append(f.validateServices(), f.validateRDSAccess()...)
	errs = append(errs, f.validateMSKAccess()...)
	errs = append(errs, f.validateElastiCacheAccess()...)
	if err := errors.Join(append(errs, f.validateInstanceS3()...)...); err != nil {
		return nil, err
	}
	if !f.HasServices() {
		return nil, errors.New("no rds, elasticache, msk or s3 section")
	}
	return &f, nil
}

// validateInstanceS3 checks what a services instance with S3 needs of the
// file. An S3 grant without an s3: section is not an error here, as it is for
// a kind-aws cluster: the file's associations may be another cluster's, where
// the buckets are.
func (f *File) validateInstanceS3() []error {
	if f.S3 == nil {
		return nil
	}
	var errs []error
	seen := map[string]bool{}
	for _, a := range f.PodIdentity {
		// One identity each, as EKS allows one association.
		if seen[a.Key()] {
			errs = append(errs, fmt.Errorf("podIdentity %s: the service account has two associations; EKS allows one", a.Key()))
		}
		seen[a.Key()] = true
	}
	return errs
}

// HasServices reports whether f asks for any data service.
func (f *File) HasServices() bool {
	return len(f.RDS)+len(f.ElastiCache)+len(f.MSK)+len(f.MSKServerless) > 0 || f.S3 != nil
}

func (f *File) validateECR() []error {
	if f.ECR == nil {
		return nil
	}
	var errs []error
	if len(f.ECR.Registries) == 0 {
		errs = append(errs, errors.New("ecr: registries is required (<account>.dkr.ecr.<region>.amazonaws.com)"))
	}
	for _, r := range f.ECR.Registries {
		if !ecrRegistry.MatchString(r) {
			errs = append(errs, fmt.Errorf("ecr: %q is not an ECR registry host (<account>.dkr.ecr.<region>.amazonaws.com)", r))
		}
	}
	if f.ECR.Port < 1 || f.ECR.Port > 65535 {
		errs = append(errs, fmt.Errorf("ecr: port %d is out of range", f.ECR.Port))
	}
	if f.S3 != nil && f.S3.Port == f.ECR.Port {
		errs = append(errs, fmt.Errorf("ecr: port %d is also the S3 stand-in's", f.ECR.Port))
	}
	return errs
}

func (f *File) validateNodeGroups() []error {
	var errs []error
	seen := map[string]bool{}
	for _, g := range f.NodeGroups {
		if !dnsLabel.MatchString(g.Name) {
			errs = append(errs, fmt.Errorf("nodeGroups: name %q must be a DNS label", g.Name))
		}
		if seen[g.Name] {
			errs = append(errs, fmt.Errorf("nodeGroups: %q appears twice", g.Name))
		}
		seen[g.Name] = true
		if g.InstanceType != "" && !instanceType.MatchString(g.InstanceType) {
			errs = append(
				errs,
				fmt.Errorf(
					"nodeGroups %s: instanceType %q is not an EC2 instance type (family.size, as m5.large)",
					g.Name,
					g.InstanceType,
				),
			)
		}
		zoneSeen := map[string]bool{}
		for _, z := range g.Zones {
			if !isZoneOf(z, f.RegionName()) {
				errs = append(
					errs,
					fmt.Errorf(
						"nodeGroups %s: zone %q is not an Availability Zone of %s (as %sa)",
						g.Name,
						z,
						f.RegionName(),
						f.RegionName(),
					),
				)
			}
			if zoneSeen[z] {
				errs = append(errs, fmt.Errorf("nodeGroups %s: zone %s appears twice", g.Name, z))
			}
			zoneSeen[z] = true
		}
		for _, t := range g.Taints {
			switch t.Effect {
			case "NoSchedule", "PreferNoSchedule", "NoExecute":
			default:
				errs = append(errs, fmt.Errorf("nodeGroups %s: taint %s has effect %q", g.Name, t.Key, t.Effect))
			}
		}
	}
	return errs
}

// ValidateSecrets reports secrets that came out empty: only install needs
// them, so commands that never apply the add-ons work without them set.
func (f *File) ValidateSecrets() error {
	var errs []error
	for _, r := range f.RDS {
		if r.MasterPassword == "" {
			errs = append(errs, fmt.Errorf("rds %s: masterPassword is empty (is its environment variable set?)", r.Endpoint))
		}
	}
	errs = append(errs, f.validateElastiCacheSecrets(), f.validateMSKSecrets())
	return errors.Join(errs...)
}

// ClusterName is the kind cluster's name.
func (f *File) ClusterName() string { return f.Name }

// Context is the kube context kind writes for the cluster.
func (f *File) Context() string { return "kind-" + f.Name }

// Classes is every load balancer class the controller serves.
func (f *File) Classes() []string { return append([]string{OwnClass}, f.LoadBalancer.Classes...) }

// Adopted is whether the file names an existing cluster (context: or
// kubeconfig:): a services-only file, which kind-compose's provider target
// installs into that cluster rather than creating one.
func (f *File) Adopted() bool { return f.AdoptContext != "" || f.AdoptKubeconfig != "" }

// ForCluster is the file for a cluster named name that declares nothing
// else: every default, the add-ons every kind-aws cluster has, and no data
// services.
func ForCluster(name string) (*File, error) {
	f := &File{Name: name}
	f.defaultsWith(noEnv)
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return f, nil
}

// noEnv is an empty environment.
func noEnv(string) string { return "" }

// defaults fills what an RDS instance leaves out, expanding ${VAR} in its
// master password with getenv.
func (r *RDS) defaults(getenv func(string) string) {
	if r.Engine == "" {
		r.Engine = EngineMySQL
	}
	if r.Port == 0 {
		r.Port = r.DefaultPort()
	}
	if r.Storage == "" {
		r.Storage = "20Gi"
	}
	r.MasterPassword = os.Expand(r.MasterPassword, getenv)
}
