// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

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
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/podidentity"
)

const (
	webhookName      = "pod-identity-webhook"
	agentName        = "pod-identity-agent"
	webhookTLSSecret = "pod-identity-webhook-tls"
	webhookPort      = 8443
	configMount      = "/etc/kind-aws"
	// ConfigSecret is where the webhook and the agent read the shared config,
	// through the API server, per request (podidentity.SecretConfig).
	ConfigSecret = Namespace + "/" + PodIdentitySecret
	// TLSDir holds the webhook's serving certificate.
	TLSDir = configMount + "/tls"
	// webhookReplicas keeps one webhook serving while another rolls: with
	// failurePolicy Fail, a pod created while none answers is refused until
	// one does (kind-aws#64).
	webhookReplicas = 2
	// webhookDrainSeconds is how long a terminating webhook keeps serving, so
	// the API server stops routing to it before it stops answering.
	webhookDrainSeconds = 5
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
	// The webhook also gives pods the CA (trust.go), so anything that serves
	// the CA's certificates installs it.
	if len(f.PodIdentity) == 0 && f.S3 == nil && !f.NeedsCA() {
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
	if err := c.Apply(ctx, w, podIdentityObjects(o, cfgJSON, tls)...); err != nil {
		return err
	}
	// The STS stand-in answers for the sessions the agent issues.
	if err := applySTS(ctx, w, c, DefaultInstance(), servicePrincipals(f), cfg.SessionKey); err != nil {
		return err
	}
	// The webhook configuration last, once its Service answers: with
	// failurePolicy Fail, pods created before it is ready would be refused.
	if err := c.WaitDeployment(ctx, Namespace, webhookName, 3*time.Minute); err != nil {
		return err
	}
	return c.Apply(ctx, w, mutatingWebhook(tls[corev1.ServiceAccountRootCAKey]))
}

// podIdentityObjects are the webhook's and the agent's objects, with their
// shared config.
func podIdentityObjects(o Options, cfgJSON []byte, tls map[string][]byte) []runtimeObject {
	lbl := labels("pod-identity")
	return []runtimeObject{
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
				Kind:     kindClusterRole,
				Name:     "kind-aws:" + agentName,
			},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: agentName, Namespace: Namespace}},
		},
		// The webhook reads kind-aws's CA certificates (the cluster's, and a
		// services instance's in a pod's namespace) for a pod that asks to trust
		// them (#27), and no other Secret by that rule.
		&rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: "kind-aws:" + webhookName + "-ca", Labels: lbl},
			Rules: []rbacv1.PolicyRule{{
				APIGroups: []string{""}, Resources: []string{resSecrets}, Verbs: []string{verbGet},
				ResourceNames: []string{CASecret},
			}},
		},
		&rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "kind-aws:" + webhookName + "-ca", Labels: lbl},
			RoleRef: rbacv1.RoleRef{
				APIGroup: "rbac.authorization.k8s.io", Kind: kindClusterRole, Name: "kind-aws:" + webhookName + "-ca",
			},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: webhookName, Namespace: Namespace}},
		},
		// Both read the config Secret per request, and only it.
		&rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Name: configReader, Namespace: Namespace, Labels: lbl},
			Rules: []rbacv1.PolicyRule{{
				APIGroups: []string{""}, Resources: []string{resSecrets}, Verbs: []string{verbGet},
				ResourceNames: []string{PodIdentitySecret},
			}},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: configReader, Namespace: Namespace, Labels: lbl},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: configReader},
			Subjects: []rbacv1.Subject{
				{Kind: "ServiceAccount", Name: webhookName, Namespace: Namespace},
				{Kind: "ServiceAccount", Name: agentName, Namespace: Namespace},
			},
		},
		webhookDeployment(o),
		webhookPDB(),
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: webhookName, Namespace: Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{appLabel: webhookName},
				Ports:    []corev1.ServicePort{{Name: "https", Port: 443, TargetPort: intstr.FromInt32(webhookPort)}},
			},
		},
		agentDaemonSet(o),
	}
}

// verbGet is RBAC's get.
const (
	verbGet    = "get"
	resSecrets = "secrets"
)

// configReader is the Role that lets the webhook and the agent read their
// config Secret.
const configReader = "pod-identity-config-reader"

// podTemplateAnnotations roll the webhook and the agent when their image
// changes. Never the associations: both read those per request, so a change
// to them rolls nothing (kind-aws#61).
func podTemplateAnnotations(o Options) map[string]string {
	return map[string]string{"kind-aws/image-id": o.ImageID}
}

func webhookDeployment(o Options) *appsv1.Deployment {
	sel := map[string]string{appLabel: webhookName}
	lbl := labels("pod-identity")
	for k, v := range sel {
		lbl[k] = v
	}
	replicas := int32(webhookReplicas)
	zero, one := intstr.FromInt32(0), intstr.FromInt32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: webhookName, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			// A new webhook is ready before an old one stops: a roll (a new
			// image) never leaves fewer than webhookReplicas answering.
			Strategy: appsv1.DeploymentStrategy{
				Type:          appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{MaxUnavailable: &zero, MaxSurge: &one},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: podTemplateAnnotations(o)},
				Spec: corev1.PodSpec{
					ServiceAccountName: webhookName,
					// Spread when there are nodes to spread over.
					Affinity: &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{
							Weight: 100,
							PodAffinityTerm: corev1.PodAffinityTerm{
								LabelSelector: &metav1.LabelSelector{MatchLabels: sel},
								TopologyKey:   corev1.LabelHostname,
							},
						}},
					}},
					Containers: []corev1.Container{{
						Name:            "webhook",
						Image:           o.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args: []string{
							"webhook", "-config-secret=" + ConfigSecret, "-tls-dir=" + TLSDir,
							fmt.Sprintf("-listen=:%d", webhookPort), "-trust-image=" + o.Image,
						},
						// Terminating, it keeps serving while the endpoint
						// removal reaches the API server, then drains (the
						// server shuts down gracefully on SIGTERM).
						Lifecycle: &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{
							Sleep: &corev1.SleepAction{Seconds: webhookDrainSeconds},
						}},
						Ports: []corev1.ContainerPort{{Name: "https", ContainerPort: webhookPort}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Path: "/healthz", Port: intstr.FromInt32(webhookPort), Scheme: corev1.URISchemeHTTPS,
							}},
							PeriodSeconds: 3,
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "tls", MountPath: TLSDir, ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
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

// webhookPDB keeps a drain (a node upgrade, kind-aws's own maintenance) from
// taking both webhooks at once.
func webhookPDB() *policyv1.PodDisruptionBudget {
	one := intstr.FromInt32(1)
	return &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Name: webhookName, Namespace: Namespace, Labels: labels("pod-identity")},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: &one,
			Selector:     &metav1.LabelSelector{MatchLabels: map[string]string{appLabel: webhookName}},
		},
	}
}

func agentDaemonSet(o Options) *appsv1.DaemonSet {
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
				ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: podTemplateAnnotations(o)},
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
						Args:            []string{"agent", "-config-secret=" + ConfigSecret},
						SecurityContext: &corev1.SecurityContext{
							RunAsUser: &root,
							Capabilities: &corev1.Capabilities{
								Add: []corev1.Capability{"NET_ADMIN", "NET_BIND_SERVICE"},
							},
						},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Host: podidentity.AgentAddress, Path: "/healthz", Port: intstr.FromInt32(podidentity.AgentPort),
							}},
							PeriodSeconds: 3,
						},
					}},
				},
			},
		},
	}
}

// mutatingWebhook fails closed: a pod the webhook cannot answer for is
// refused, never started without the identity its association gives it. Its
// own namespace and kube-system are left out, so the webhook can always start.
func mutatingWebhook(caBundle []byte) *admissionregv1.MutatingWebhookConfiguration {
	fail := admissionregv1.Fail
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
			FailurePolicy:      &fail,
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
