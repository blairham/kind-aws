// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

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

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// SeaweedFSImage serves the S3 API (Apache-2.0). Pinned: its identity config
// format is what s3Identities writes.
const SeaweedFSImage = "chrislusf/seaweedfs:4.57"

const (
	s3Name = "s3"
	// PodIdentitySecret holds the webhook's and agent's shared config,
	// including every identity's keys.
	PodIdentitySecret = "pod-identity"
	s3ConfigSecret    = "s3-config"
	s3InternalPort    = 8333
)

// S3Endpoint is the S3 stand-in's in-cluster URL.
func S3Endpoint(f *config.File) string {
	return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", s3Name, Namespace, f.S3.Port)
}

// HostS3Endpoint is the S3 stand-in's URL on this machine, through the load
// balancer controller.
func HostS3Endpoint(f *config.File) string {
	return fmt.Sprintf("http://%s:%d", f.LoadBalancer.Address, f.S3.Port)
}

// sharedConfig builds the pod identity config, keeping any keys and ids
// already issued so a re-install does not invalidate credentials pods hold.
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
			cfg.Admin = &podidentity.Keys{AccessKeyID: "KINDAWSADMIN" + randomHex(4), SecretAccessKey: randomHex(20)}
		}
	}
	isRuntime := map[string]bool{}
	for _, a := range runtime {
		isRuntime[a.Key()] = true
	}
	for _, a := range f.PodIdentity {
		as := podidentity.Association{
			Namespace: a.Namespace, ServiceAccount: a.ServiceAccount, RoleARN: a.RoleARN, Runtime: isRuntime[a.Key()],
		}
		old, ok := prev.Find(a.Namespace, a.ServiceAccount)
		if ok && old.AccessKeyID != "" {
			as.Keys = old.Keys
		} else {
			as.Keys = podidentity.Keys{AccessKeyID: "ASIAKINDAWS" + randomHex(5), SecretAccessKey: randomHex(20)}
		}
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

// s3Identities is SeaweedFS's identity config: the admin, and one identity
// per association allowed exactly the buckets its s3: section names.
func s3Identities(f *config.File, cfg *podidentity.Config) ([]byte, error) {
	ids := []seaweedIdentity{{
		Name:        "kind-aws-admin",
		Credentials: []map[string]string{{"accessKey": cfg.Admin.AccessKeyID, "secretKey": cfg.Admin.SecretAccessKey}},
		Actions:     []string{"Admin", "Read", "Write", "List", "Tagging"},
	}}
	for _, a := range f.PodIdentity {
		if a.S3 == nil {
			continue
		}
		as, _ := cfg.Find(a.Namespace, a.ServiceAccount)
		var actions []string
		for _, b := range a.S3.Read {
			actions = append(actions, "Read:"+b, "List:"+b)
		}
		for _, b := range a.S3.Write {
			actions = append(actions, "Write:"+b, "List:"+b, "Read:"+b)
		}
		slices.Sort(actions)
		ids = append(ids, seaweedIdentity{
			Name:        a.Namespace + "-" + a.ServiceAccount,
			Credentials: []map[string]string{{"accessKey": as.AccessKeyID, "secretKey": as.SecretAccessKey}},
			Actions:     slices.Compact(actions),
		})
	}
	return json.MarshalIndent(map[string]any{"identities": ids}, "", "  ")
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
// key, and each association's grants are a policy the sessions name (pol).
// Default deny: a session whose association grants nothing here reads
// nothing. The static identities (s3Identities) are untouched by it.
func s3IAMConfig(f *config.File, cfg *podidentity.Config) ([]byte, error) {
	policies := []seaweedPolicy{}
	for _, a := range f.PodIdentity {
		if a.S3 == nil {
			continue
		}
		as, ok := cfg.Find(a.Namespace, a.ServiceAccount)
		if !ok {
			continue
		}
		var stmts []seaweedStatement
		if read := slices.Concat(a.S3.Read, a.S3.Write); len(read) > 0 {
			stmts = append(stmts, seaweedStatement{
				Effect: "Allow", Action: []string{"s3:GetObject*", "s3:ListBucket*"}, Resource: bucketARNs(read, true),
			})
		}
		if len(a.S3.Write) > 0 {
			stmts = append(stmts, seaweedStatement{
				Effect:   "Allow",
				Action:   []string{"s3:PutObject*", "s3:DeleteObject*", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"},
				Resource: bucketARNs(a.S3.Write, false),
			})
		}
		policies = append(policies, seaweedPolicy{
			Name:     podidentity.PolicyName(as.ID),
			Document: map[string]any{"Version": "2012-10-17", "Statement": stmts},
		})
	}
	return json.MarshalIndent(map[string]any{
		"sts": map[string]any{
			"issuer": podidentity.SessionIssuer, "signingKey": cfg.SessionKey,
			"tokenDuration": "1h", "maxSessionLength": "12h",
		},
		"policy":   map[string]any{"defaultEffect": "Deny"},
		"policies": policies,
		"roles":    []any{},
	}, "", "  ")
}

// bucketARNs are the buckets' object ARNs, and the buckets' own when
// withBuckets (listing is a bucket action).
func bucketARNs(buckets []string, withBuckets bool) []string {
	var out []string
	for _, b := range slices.Compact(slices.Sorted(slices.Values(buckets))) {
		if withBuckets {
			out = append(out, "arn:aws:s3:::"+b)
		}
		out = append(out, "arn:aws:s3:::"+b+"/*")
	}
	return out
}

// s3 runs SeaweedFS's S3 API with the identities, published on this machine
// through kind-aws's own load balancer class.
func s3(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, cfg *podidentity.Config) error {
	if f.S3 == nil {
		return nil
	}
	ids, err := s3Identities(f, cfg)
	if err != nil {
		return err
	}
	iam, err := s3IAMConfig(f, cfg)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(slices.Concat(ids, iam))
	lbl := labels(s3Name)
	sel := map[string]string{appLabel: s3Name}
	for k, v := range sel {
		lbl[k] = v
	}
	class := config.OwnClass
	objs := []runtimeObject{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: s3ConfigSecret, Namespace: Namespace, Labels: lbl},
			Data:       map[string][]byte{"s3.json": ids, "iam.json": iam},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: s3Name + "-data", Namespace: Namespace, Labels: lbl},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(f.S3.Storage),
				}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: s3Name, Namespace: Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				Type:              corev1.ServiceTypeLoadBalancer,
				LoadBalancerClass: &class,
				Selector:          sel,
				Ports: []corev1.ServicePort{{
					Name: "s3", Port: f.S3.Port, TargetPort: intstr.FromInt32(s3InternalPort),
				}},
			},
		},
		s3Deployment(lbl, sel, hex.EncodeToString(sum[:8])),
	}
	return c.Apply(ctx, w, objs...)
}

// s3Deployment runs SeaweedFS; identities (a hash of its identity config)
// rolls it when the identities change.
func s3Deployment(lbl, sel map[string]string, identities string) *appsv1.Deployment {
	one := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: s3Name, Namespace: Namespace, Labels: lbl},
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
						Name:  "seaweedfs",
						Image: SeaweedFSImage,
						Args: []string{
							"server", "-dir=/data", "-s3", "-s3.config=/etc/seaweedfs/s3.json",
							"-s3.iam.config=/etc/seaweedfs/iam.json",
							fmt.Sprintf("-s3.port=%d", s3InternalPort), "-volume.max=0",
						},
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
}
