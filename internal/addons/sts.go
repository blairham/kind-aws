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
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// The STS stand-in is localiam's (`localiam server -sts-listen`): it answers
// GetCallerIdentity for the keys kind-aws issues, so `aws sts
// get-caller-identity` in a pod is answered here and never reaches AWS with
// keys AWS did not issue. Like RDS IAM it is told the keys, never issues any.
//
// It is plain HTTP for the reason the S3 stand-in is: the endpoint is an
// in-cluster Service name, which only a client that was pointed at it (the
// webhook's AWS_ENDPOINT_URL_STS) uses, and pods do not trust kind-aws's CA.
// For the same reason sts.amazonaws.com is not rewritten in CoreDNS: a client
// that was not pointed here dials it over TLS, which a stand-in could only
// answer with a certificate the pod rejects.

const (
	stsName = "sts"
	// componentSTS labels the STS stand-in's objects. It is a services
	// component, so a services instance's uninstall and status include it.
	componentSTS = "sts"
	stsPort      = 8081
	// stsServicePort is the Service's port: 80, so the endpoint is a bare
	// http:// URL.
	stsServicePort = 80
	stsHashKey     = "kind-aws/sts"
)

// STSEndpoint is the STS stand-in's in-cluster URL in an instance's
// namespace: what AWS_ENDPOINT_URL_STS is set to.
func STSEndpoint(namespace string) string {
	return "http://" + stsName + "." + namespace + ".svc.cluster.local"
}

// maxSessionName is STS's limit on a role session name.
const maxSessionName = 64

// SessionName is the role session an association's keys answer
// GetCallerIdentity with.
//
// EKS names a Pod Identity session eks-<cluster>-<pod>-<random UUID> (the
// AssumeRoleForPodIdentity API reference). kind-aws's agent hands every pod of
// an association the same keys, so the stand-in cannot tell which pod is
// asking: the service account stands where the pod's name would, and the
// association's id where the UUID would, which keeps the name unique per
// association and stable across installs. The front is cut, never the id,
// when the whole would pass STS's 64 characters.
func SessionName(cluster, serviceAccount, associationID string) string {
	tail := "-" + associationID
	head := "eks-" + cluster + "-" + serviceAccount
	if room := maxSessionName - len(tail); len(head) > room {
		head = head[:room]
	}
	return head + tail
}

// stsPrincipals are the STS stand-in's principals on a kind-aws cluster:
// every association's keys, as the role they stand for.
func stsPrincipals(f *config.File, cfg *podidentity.Config) []localiamPrincipal {
	out := make([]localiamPrincipal, 0, len(cfg.Associations))
	for _, a := range cfg.Associations {
		out = append(out, localiamPrincipal{
			AccessKeyID: a.AccessKeyID, SecretKey: a.SecretAccessKey, ARN: a.RoleARN,
			Service:     a.Namespace + "." + a.ServiceAccount,
			SessionName: SessionName(f.ClusterName(), a.ServiceAccount, a.ID),
		})
	}
	return out
}

// instanceSTSPrincipals are a services instance's: its static keys, which are
// an IAM user's on AWS, so they answer as one. The user is named for the
// association (<namespace>.<serviceAccount>) in the role's account.
func instanceSTSPrincipals(f *config.File, keys iamKeys) []localiamPrincipal {
	out := []localiamPrincipal{}
	for _, a := range f.PodIdentity {
		k, ok := keys[a.Key()]
		if !ok {
			continue
		}
		out = append(out, localiamPrincipal{
			AccessKeyID: k.AccessKeyID, SecretKey: k.SecretAccessKey, Service: serviceName(a),
			ARN: fmt.Sprintf("arn:%s:iam::%s:user/%s", arnPart(a.RoleARN, 1), arnPart(a.RoleARN, 4), serviceName(a)),
		})
	}
	return out
}

// arnPart is one colon-separated field of an ARN (1 the partition, 4 the
// account), empty when it has none.
func arnPart(arn string, i int) string {
	parts := strings.Split(arn, ":")
	if len(parts) <= i {
		return ""
	}
	return parts[i]
}

// applySTS applies the STS stand-in with these principals in an instance's
// namespace.
//
// sessionKey, on a kind-aws cluster, lets it answer the agent's per-pod
// credentials; a services instance has none.
func applySTS(
	ctx context.Context, w io.Writer, c *kube.Client, in Instance, principals []localiamPrincipal, sessionKey string,
) error {
	objs, err := stsObjects(in, principals, sessionKey)
	if err != nil {
		return err
	}
	return c.Apply(ctx, w, objs...)
}

// deleteSTS removes a services instance's STS stand-in once it has no keys
// left to answer for.
func deleteSTS(ctx context.Context, w io.Writer, c *kube.Client, ns string) error {
	sel := servicesSelector(componentSTS)
	for _, k := range []struct{ apiVersion, kind string }{
		{appsAPI, kindDeployment}, {"v1", "Service"}, {"v1", "Secret"},
	} {
		names, err := c.DeleteAll(ctx, k.apiVersion, k.kind, ns, sel)
		if err != nil {
			return err
		}
		for _, n := range names {
			output.Progress(w, "  deleted %s %s/%s", k.kind, ns, n)
		}
	}
	return nil
}

// stsObjects are the stand-in: its principals in a Secret, a localiam server
// serving STS (its verification API on loopback, which nothing uses), and the
// Service the endpoint names. The Deployment rolls when the principals
// change, so an association created or deleted is answered once it is ready.
func stsObjects(in Instance, principals []localiamPrincipal, sessionKey string) ([]runtimeObject, error) {
	sort.Slice(principals, func(i, j int) bool { return principals[i].AccessKeyID < principals[j].AccessKeyID })
	b, err := json.Marshal(principals)
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{principalsFile: b}
	if sessionKey != "" {
		data[sessionKeyFile] = []byte(sessionKey)
	}
	sum := sha256.Sum256(append(b, sessionKey...))
	hash := hex.EncodeToString(sum[:])
	lbl := labels(componentSTS)
	sel := map[string]string{appLabel: stsName}
	for k, v := range sel {
		lbl[k] = v
	}
	one := int32(1)
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: stsName, Namespace: in.Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: map[string]string{stsHashKey: hash[:16]}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "localiam",
						Image: in.image(LocalIAMImage),
						Args: append([]string{
							localiamServer, "-listen=" + localiamAPI, fmt.Sprintf("-sts-listen=:%d", stsPort),
							// Guards only the loopback API, which nothing registers through.
							"-token=" + hash, "-principals=" + localiamDir + "/" + principalsFile,
						}, sessionArgs(sessionKey != "")...),
						Ports: []corev1.ContainerPort{{Name: stsName, ContainerPort: stsPort}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(stsPort)}},
							PeriodSeconds: 3,
						},
						VolumeMounts: []corev1.VolumeMount{{Name: localiamVolume, MountPath: localiamDir, ReadOnly: true}},
					}},
					Volumes: []corev1.Volume{{
						Name:         localiamVolume,
						VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: stsName}},
					}},
				},
			},
		},
	}
	in.pods(&d.Spec.Template.Spec)
	return []runtimeObject{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: stsName, Namespace: in.Namespace, Labels: lbl},
			Data:       data,
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: stsName, Namespace: in.Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				Selector: sel,
				Ports: []corev1.ServicePort{{
					Name: "http", Port: stsServicePort, TargetPort: intstr.FromInt32(stsPort),
				}},
			},
		},
		d,
	}, nil
}
