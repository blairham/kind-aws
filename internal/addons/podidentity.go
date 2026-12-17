// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"time"

	admissionregv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/podidentity"
)

const (
	webhookName      = "pod-identity-webhook"
	agentName        = "pod-identity-agent"
	webhookTLSSecret = "pod-identity-webhook-tls"
	webhookPort      = 8443
	configMount      = "/etc/kind-aws"
	// ConfigPath is the shared config's path in the webhook and agent pods.
	ConfigPath = configMount + "/config/config.json"
	// TLSDir holds the webhook's serving certificate.
	TLSDir = configMount + "/tls"
)

// podIdentity installs the webhook and the agent, with their shared config.
func podIdentity(
	ctx context.Context,
	w io.Writer,
	c *kube.Client,
	f *config.File,
	cfg *podidentity.Config,
	o Options,
) error {
	if len(f.PodIdentity) == 0 && f.S3 == nil {
		// Once installed it stays, so that deleting the last association
		// takes it out of the webhook's and agent's config too.
		data, err := existingSecret(ctx, c, PodIdentitySecret)
		if err != nil || len(data) == 0 {
			return err
		}
	}
	cfgJSON, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tls, err := webhookTLS(ctx, c)
	if err != nil {
		return err
	}
	lbl := labels("pod-identity")
	objs := []runtimeObject{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: PodIdentitySecret, Namespace: Namespace, Labels: lbl},
			Data:       map[string][]byte{"config.json": cfgJSON},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: webhookTLSSecret, Namespace: Namespace, Labels: lbl},
			Type:       corev1.SecretTypeTLS,
			Data:       tls,
		},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: webhookName, Namespace: Namespace, Labels: lbl}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: agentName, Namespace: Namespace, Labels: lbl}},
		&rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: "kind-aws:" + agentName, Labels: lbl},
			Rules: []rbacv1.PolicyRule{{
				APIGroups: []string{"authentication.k8s.io"}, Resources: []string{"tokenreviews"}, Verbs: []string{"create"},
			}},
		},
		&rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "kind-aws:" + agentName, Labels: lbl},
			RoleRef: rbacv1.RoleRef{
				APIGroup: "rbac.authorization.k8s.io",
				Kind:     "ClusterRole",
				Name:     "kind-aws:" + agentName,
			},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: agentName, Namespace: Namespace}},
		},
		webhookDeployment(o, cfgJSON),
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: webhookName, Namespace: Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{appLabel: webhookName},
				Ports:    []corev1.ServicePort{{Name: "https", Port: 443, TargetPort: intstr.FromInt32(webhookPort)}},
			},
		},
		agentDaemonSet(o, cfgJSON),
	}
	if err := c.Apply(ctx, w, objs...); err != nil {
		return err
	}
	// The STS stand-in answers for the same keys the agent hands out.
	if err := applySTS(ctx, w, c, DefaultInstance(), stsPrincipals(f, cfg), cfg.SessionKey); err != nil {
		return err
	}
	// The webhook configuration last, once its Service exists: with
	// failurePolicy Ignore, pods created before it is ready get no identity.
	if err := c.WaitDeployment(ctx, Namespace, webhookName, 3*time.Minute); err != nil {
		return err
	}
	return c.Apply(ctx, w, mutatingWebhook(tls[corev1.ServiceAccountRootCAKey]))
}

func podTemplateAnnotations(o Options, cfgJSON []byte) map[string]string {
	return map[string]string{"kind-aws/image-id": o.ImageID, "kind-aws/config": shortHash(cfgJSON)}
}

func shortHash(b []byte) string {
	h := fnv(b)
	return fmt.Sprintf("%016x", h)
}

// fnv is FNV-1a 64: enough to roll pods when the config changes.
func fnv(b []byte) uint64 {
	h := uint64(14695981039346656037)
	for _, c := range b {
		h ^= uint64(c)
		h *= 1099511628211
	}
	return h
}

func webhookDeployment(o Options, cfgJSON []byte) *appsv1.Deployment {
	sel := map[string]string{appLabel: webhookName}
	lbl := labels("pod-identity")
	for k, v := range sel {
		lbl[k] = v
	}
	one := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: webhookName, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: podTemplateAnnotations(o, cfgJSON)},
				Spec: corev1.PodSpec{
					ServiceAccountName: webhookName,
					Containers: []corev1.Container{{
						Name:            "webhook",
						Image:           o.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args: []string{
							"webhook", "-config=" + ConfigPath, "-tls-dir=" + TLSDir,
							fmt.Sprintf("-listen=:%d", webhookPort),
						},
						Ports: []corev1.ContainerPort{{Name: "https", ContainerPort: webhookPort}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Path: "/healthz", Port: intstr.FromInt32(webhookPort), Scheme: corev1.URISchemeHTTPS,
							}},
							PeriodSeconds: 3,
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: volConfig, MountPath: configMount + "/config", ReadOnly: true},
							{Name: "tls", MountPath: TLSDir, ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
						{
							Name:         volConfig,
							VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: PodIdentitySecret}},
						},
						{
							Name:         "tls",
							VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: webhookTLSSecret}},
						},
					},
				},
			},
		},
	}
}

func agentDaemonSet(o Options, cfgJSON []byte) *appsv1.DaemonSet {
	sel := map[string]string{appLabel: agentName}
	lbl := labels("pod-identity")
	for k, v := range sel {
		lbl[k] = v
	}
	root := int64(0)
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: agentName, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: podTemplateAnnotations(o, cfgJSON)},
				Spec: corev1.PodSpec{
					ServiceAccountName: agentName,
					HostNetwork:        true,
					// on every node, the tainted node groups' included
					Tolerations: tolerateAll(),
					DNSPolicy:   corev1.DNSClusterFirstWithHostNet,
					Containers: []corev1.Container{{
						Name:            "agent",
						Image:           o.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args:            []string{"agent", "-config=" + ConfigPath},
						SecurityContext: &corev1.SecurityContext{
							RunAsUser: &root,
							Capabilities: &corev1.Capabilities{
								Add: []corev1.Capability{"NET_ADMIN", "NET_BIND_SERVICE"},
							},
						},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Host: podidentity.AgentAddress, Path: "/healthz", Port: intstr.FromInt32(80),
							}},
							PeriodSeconds: 3,
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: volConfig, MountPath: configMount + "/config", ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
						{
							Name:         volConfig,
							VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: PodIdentitySecret}},
						},
					},
				},
			},
		},
	}
}

func mutatingWebhook(caBundle []byte) *admissionregv1.MutatingWebhookConfiguration {
	ignore := admissionregv1.Ignore
	none := admissionregv1.SideEffectClassNone
	path := "/mutate"
	port := int32(443)
	timeout := int32(5)
	never := admissionregv1.NeverReinvocationPolicy
	return &admissionregv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: "kind-aws-pod-identity", Labels: labels("pod-identity")},
		Webhooks: []admissionregv1.MutatingWebhook{{
			Name:                    "pod-identity.kind-aws.blairham.github.io",
			AdmissionReviewVersions: []string{"v1"},
			ClientConfig: admissionregv1.WebhookClientConfig{
				Service:  &admissionregv1.ServiceReference{Namespace: Namespace, Name: webhookName, Path: &path, Port: &port},
				CABundle: caBundle,
			},
			Rules: []admissionregv1.RuleWithOperations{{
				Operations: []admissionregv1.OperationType{admissionregv1.Create},
				Rule: admissionregv1.Rule{
					APIGroups: []string{""}, APIVersions: []string{"v1"}, Resources: []string{"pods"},
				},
			}},
			NamespaceSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpNotIn,
				Values: []string{Namespace, "kube-system"},
			}}},
			FailurePolicy:      &ignore,
			SideEffects:        &none,
			TimeoutSeconds:     &timeout,
			ReinvocationPolicy: &never,
		}},
	}
}

// webhookTLS returns the webhook's CA and serving pair, generating them on
// the first install.
func webhookTLS(ctx context.Context, c *kube.Client) (map[string][]byte, error) {
	data, err := existingSecret(ctx, c, webhookTLSSecret)
	if err != nil {
		return nil, err
	}
	if len(data[corev1.TLSCertKey]) > 0 && len(data[corev1.ServiceAccountRootCAKey]) > 0 {
		return data, nil
	}
	return GenerateTLS(fmt.Sprintf("%s.%s.svc", webhookName, Namespace))
}

// GenerateTLS makes a CA and a serving certificate for dnsName, valid ten
// years: a local cluster's lifetime.
func GenerateTLS(dnsName string) (map[string][]byte, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kind-aws webhook CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caTmpl, &key.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	enc := func(typ string, b []byte) []byte {
		return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: b})
	}
	return map[string][]byte{
		corev1.ServiceAccountRootCAKey: enc("CERTIFICATE", caDER),
		corev1.TLSCertKey:              enc("CERTIFICATE", der),
		corev1.TLSPrivateKeyKey:        enc("EC PRIVATE KEY", keyDER),
	}, nil
}
