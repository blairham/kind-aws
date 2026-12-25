// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

// SeaweedFSImage serves the S3 API (Apache-2.0). Pinned: its identity config
// format is what s3Identities writes.
const SeaweedFSImage = "chrislusf/seaweedfs:4.57"

const (
	s3Name = "s3"
	// PodIdentitySecret holds the webhook's and agent's shared config,
	// including the session key and the S3 admin's keys.
	PodIdentitySecret = "pod-identity"
	s3ConfigSecret    = "s3-config"
	s3InternalPort    = 8333
	s3IdentitiesFile  = "s3.json"
	s3IAMFile         = "iam.json"
)

// S3Endpoint is the S3 stand-in's in-cluster URL.
func S3Endpoint(f *config.File) string { return s3Endpoint(DefaultInstance(), f.S3.Port) }

// s3Endpoint is an instance's S3 stand-in's in-cluster URL: what
// AWS_ENDPOINT_URL_S3 is set to.
func s3Endpoint(in Instance, port int32) string {
	return fmt.Sprintf("http://%s:%d", in.host(s3Name), port)
}

// HostS3Endpoint is the S3 stand-in's URL on this machine, through the load
// balancer controller.
func HostS3Endpoint(f *config.File) string {
	return fmt.Sprintf("http://%s:%d", f.LoadBalancer.Address, f.S3.Port)
}

// sharedConfig builds the pod identity config, keeping the session key, the
// admin's keys and the ids already issued, so a re-install does not invalidate
// credentials pods hold.
// f's associations are kind-aws.yml's and the runtime ones together
// (withRuntime); runtime says which are which.
func sharedConfig(
	ctx context.Context, c *kube.Client, f *config.File, runtime []config.Association,
) (*podidentity.Config, error) {
	prev, err := previousConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	cfg := &podidentity.Config{
		Region: f.Region, ClusterName: f.ClusterName(), Runtime: runtime, STSEndpoint: STSEndpoint(Namespace),
		SessionKey: prev.SessionKey,
	}
	if cfg.SessionKey == "" {
		cfg.SessionKey = podidentity.NewSessionKey()
	}
	if f.S3 != nil {
		cfg.S3Endpoint = S3Endpoint(f)
		cfg.Buckets = f.S3.Buckets
		cfg.Admin = prev.Admin
		if cfg.Admin == nil {
			cfg.Admin = newS3Admin()
		}
	}
	isRuntime := map[string]bool{}
	for _, a := range runtime {
		isRuntime[a.Key()] = true
	}
	for _, a := range f.PodIdentity {
		as := podidentity.Association{
			Namespace: a.Namespace, ServiceAccount: a.ServiceAccount, RoleARN: a.RoleARN, Runtime: isRuntime[a.Key()],
			S3:         a.S3,
			S3Endpoint: a.S3Endpoint, STSEndpoint: a.STSEndpoint,
		}
		old, ok := prev.Find(a.Namespace, a.ServiceAccount)
		// A deleted and re-created association is a new one, as on EKS: an
		// id is kept only while the association stays of the same kind.
		if ok && old.ID != "" && old.Runtime == as.Runtime {
			as.ID = old.ID
		} else {
			as.ID = podidentity.NewAssociationID()
		}
		cfg.Associations = append(cfg.Associations, as)
	}
	return cfg, nil
}

// newS3Admin is a fresh key pair for the S3 stand-in's admin.
func newS3Admin() *podidentity.Keys {
	return &podidentity.Keys{AccessKeyID: "KINDAWSADMIN" + randomHex(4), SecretAccessKey: randomHex(20)}
}

// previousConfig is the pod identity config the cluster has now, empty
// before the first install.
func previousConfig(ctx context.Context, c *kube.Client) (*podidentity.Config, error) {
	prev := &podidentity.Config{}
	data, err := existingSecret(ctx, c, PodIdentitySecret)
	if err != nil {
		return nil, err
	}
	if b, ok := data["config.json"]; ok {
		// Unreadable keys are an error, not a reason to issue new ones: new
		// keys would lock out every pod holding the old.
		if err := json.Unmarshal(b, prev); err != nil {
			return nil, fmt.Errorf("the %s Secret's config.json: %w", PodIdentitySecret, err)
		}
	}
	return prev, nil
}

// seaweedIdentity is one entry of SeaweedFS's S3 identity config.
type seaweedIdentity struct {
	Name        string              `json:"name"`
	Credentials []map[string]string `json:"credentials"`
	Actions     []string            `json:"actions"`
}

// s3Identities is SeaweedFS's identity config: the admin only. Pods reach
// S3 with their sessions (s3IAMConfig), so no association is an identity
// here, and creating or deleting one leaves this config, and SeaweedFS,
// untouched (kind-aws#61).
func s3Identities(cfg *podidentity.Config) ([]byte, error) {
	return json.MarshalIndent(seaweedIdentities{[]seaweedIdentity{adminIdentity(*cfg.Admin)}}, "", "  ")
}

// seaweedIdentities is SeaweedFS's S3 identity config (-s3.config).
type seaweedIdentities struct {
	Identities []seaweedIdentity `json:"identities"`
}

// s3AdminName is the admin's identity, whose keys create the buckets and
// serve s3 sync and s3 env.
const s3AdminName = "kind-aws-admin"

func adminIdentity(k podidentity.Keys) seaweedIdentity {
	return newIdentity(s3AdminName, k, []string{"Admin", "Read", "Write", "List", "Tagging"})
}

func newIdentity(name string, k podidentity.Keys, actions []string) seaweedIdentity {
	return seaweedIdentity{
		Name:        name,
		Credentials: []map[string]string{{"accessKey": k.AccessKeyID, "secretKey": k.SecretAccessKey}},
		Actions:     actions,
	}
}

// seaweedStatement is one statement of an IAM policy document.
type seaweedStatement struct {
	Effect   string   `json:"Effect"`
	Action   []string `json:"Action"`
	Resource []string `json:"Resource"`
}

// seaweedPolicy is a named policy in SeaweedFS's IAM config.
type seaweedPolicy struct {
	Document map[string]any `json:"document"`
	Name     string         `json:"name"`
}

// s3IAMConfig is SeaweedFS's advanced IAM config (-s3.iam.config): its STS
// verifies the per-pod sessions the agent issues with the cluster's session
// key. Every session names podidentity.BasePolicy, which allows every S3
// action, and carries its association's grants as its session policy, which
// SeaweedFS requires to allow too; so the config holds no association and
// never changes with one. Default deny: a session naming no policy reads
// nothing.
func s3IAMConfig(cfg *podidentity.Config) ([]byte, error) {
	return json.MarshalIndent(map[string]any{
		"sts": map[string]any{
			"issuer": podidentity.SessionIssuer, "signingKey": cfg.SessionKey,
			"tokenDuration": "1h", "maxSessionLength": "12h",
		},
		"policy": map[string]any{"defaultEffect": "Deny"},
		"policies": []seaweedPolicy{{
			Name: podidentity.BasePolicy,
			Document: map[string]any{"Version": "2012-10-17", "Statement": []seaweedStatement{{
				Effect: "Allow", Action: []string{"s3:*"}, Resource: []string{"arn:aws:s3:::*", "arn:aws:s3:::*/*"},
			}}},
		}},
		"roles": []any{},
	}, "", "  ")
}

// s3 runs SeaweedFS's S3 API with the identities, published on this machine
// through kind-aws's own load balancer class.
func s3(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, cfg *podidentity.Config) error {
	if f.S3 == nil {
		return nil
	}
	objs, err := s3Objects(f, cfg)
	if err != nil {
		return err
	}
	return c.Apply(ctx, w, objs...)
}

// s3Objects are a kind-aws cluster's SeaweedFS objects.
func s3Objects(f *config.File, cfg *podidentity.Config) ([]runtimeObject, error) {
	ids, err := s3Identities(cfg)
	if err != nil {
		return nil, err
	}
	iam, err := s3IAMConfig(cfg)
	if err != nil {
		return nil, err
	}
	return seaweedObjects(DefaultInstance(), f.S3, ids, iam), nil
}

// seaweedObjects are SeaweedFS's objects in an instance, with its identity
// config and, when it verifies sessions, its IAM config. A kind-aws cluster's
// is published on this machine; a services instance has no load balancer
// controller, and is reached in the cluster or through a port forward.
func seaweedObjects(in Instance, s *config.S3, ids, iam []byte) []runtimeObject {
	sum := sha256.Sum256(slices.Concat(ids, iam))
	lbl := labels(componentS3)
	sel := map[string]string{appLabel: s3Name}
	for k, v := range sel {
		lbl[k] = v
	}
	data := map[string][]byte{s3IdentitiesFile: ids}
	if iam != nil {
		data[s3IAMFile] = iam
	}
	svc := corev1.ServiceSpec{
		Selector: sel,
		Ports:    []corev1.ServicePort{{Name: "s3", Port: s.Port, TargetPort: intstr.FromInt32(s3InternalPort)}},
	}
	if in.Namespace == Namespace {
		class := config.OwnClass
		svc.Type, svc.LoadBalancerClass = corev1.ServiceTypeLoadBalancer, &class
	}
	return []runtimeObject{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: s3ConfigSecret, Namespace: in.Namespace, Labels: lbl},
			Data:       data,
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: s3Name + "-data", Namespace: in.Namespace, Labels: lbl},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName: in.storageClass(),
				Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(s.Storage),
				}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: s3Name, Namespace: in.Namespace, Labels: lbl}, Spec: svc,
		},
		s3Deployment(in, lbl, sel, hex.EncodeToString(sum[:8]), iam != nil),
	}
}

// s3Deployment runs SeaweedFS; identities (a hash of its identity config)
// rolls it when that changes. On a kind-aws cluster an association change
// never does, only a new admin key or session key; in a services instance a
// changed grant is a changed identity. sessions adds the IAM config.
func s3Deployment(in Instance, lbl, sel map[string]string, identities string, sessions bool) *appsv1.Deployment {
	one := int32(1)
	args := []string{"server", "-dir=/data", "-s3", "-s3.config=/etc/seaweedfs/" + s3IdentitiesFile}
	if sessions {
		args = append(args, "-s3.iam.config=/etc/seaweedfs/"+s3IAMFile)
	}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: s3Name, Namespace: in.Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      lbl,
					Annotations: map[string]string{"kind-aws/identities": identities},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  seaweedContainer,
						Image: in.image(SeaweedFSImage),
						Args:  append(args, fmt.Sprintf("-s3.port=%d", s3InternalPort), "-volume.max=0"),
						Ports: []corev1.ContainerPort{{Name: "s3", ContainerPort: s3InternalPort}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{
								Port: intstr.FromInt32(s3InternalPort),
							}},
							PeriodSeconds: 3,
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: volData, MountPath: "/data"},
							{Name: volConfig, MountPath: "/etc/seaweedfs", ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: volData, VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: s3Name + "-data"},
						}},
						{Name: volConfig, VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{SecretName: s3ConfigSecret},
						}},
					},
				},
			},
		},
	}
	in.pods(&d.Spec.Template.Spec)
	return d
}
