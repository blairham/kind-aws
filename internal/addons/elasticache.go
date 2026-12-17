// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
)

const (
	cacheTokenKey = "auth-token"
	cacheTokenEnv = "AUTH_TOKEN"
	cacheTLSDir   = "/tls"
	cacheRole     = "kind-aws/elasticache-role"
	cacheGroup    = "kind-aws/elasticache"
	cachePortName = "redis"
	cacheVolTLS   = "tls"
	rolePrimary   = "primary"
	roleReplica   = "replica"
)

// elasticache runs each replication group's primary and read replicas,
// with TLS from the kind-aws CA when transit encryption is on; coredns.go
// makes its endpoint names resolve to them in the cluster.
func elasticache(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	for _, e := range f.ElastiCache {
		if err := c.Apply(ctx, w, elasticacheObjects(e)...); err != nil {
			return err
		}
		if e.Replicas() > 0 {
			continue
		}
		// Down to the primary alone: the replicas of an earlier install go,
		// so the reader endpoint reaches the primary.
		err := c.CS.AppsV1().Deployments(Namespace).Delete(ctx, e.ReaderServiceName(), metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// elasticacheObjects are a replication group's Secret, Certificate (with
// transit encryption), Services and Deployments. The reader Service selects
// the replicas, or the primary when there are none, as AWS's reader
// endpoint does.
func elasticacheObjects(e config.ElastiCache) []runtimeObject {
	n := e.ServiceName()
	lbl := labels("elasticache")
	lbl[cacheGroup] = e.ReplicationGroupID()
	var objs []runtimeObject
	if e.TransitEncryptionEnabled {
		objs = append(objs, cacheCertificate(e))
	}
	objs = append(objs, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: Namespace, Labels: lbl},
		StringData: map[string]string{cacheTokenKey: e.AuthToken},
	})
	readerRole := rolePrimary
	if e.Replicas() > 0 {
		readerRole = roleReplica
	}
	objs = append(objs,
		cacheService(e, n, lbl, rolePrimary),
		cacheService(e, e.ReaderServiceName(), lbl, readerRole),
		cacheDeployment(e, n, lbl, rolePrimary, 1),
	)
	if e.Replicas() > 0 {
		objs = append(objs, cacheDeployment(e, e.ReaderServiceName(), lbl, roleReplica, int32(e.Replicas())))
	}
	return objs
}

func cacheService(e config.ElastiCache, n string, lbl map[string]string, role string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: Namespace, Labels: lbl},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{cacheGroup: e.ReplicationGroupID(), cacheRole: role},
			Ports: []corev1.ServicePort{{
				Name: cachePortName, Port: e.Port, TargetPort: intstr.FromInt32(e.Port),
			}},
		},
	}
}

func cacheDeployment(
	e config.ElastiCache,
	n string,
	lbl map[string]string,
	role string,
	replicas int32,
) *appsv1.Deployment {
	sel := map[string]string{cacheGroup: e.ReplicationGroupID(), cacheRole: role}
	podLbl := map[string]string{}
	for k, v := range lbl {
		podLbl[k] = v
	}
	for k, v := range sel {
		podLbl[k] = v
	}
	// The token reaches the server through the environment, so a new one
	// rolls the pods only through this checksum.
	sum := sha256.Sum256([]byte(e.AuthToken))
	c := corev1.Container{
		Name:  e.Engine,
		Image: e.Image(),
		Args:  cacheServerArgs(e, role),
		Ports: []corev1.ContainerPort{{Name: cachePortName, ContainerPort: e.Port}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
				"sh", "-c", cacheProbe(e, role),
			}}},
			PeriodSeconds: 2, TimeoutSeconds: 5,
		},
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("64Mi"),
		}},
	}
	var vols []corev1.Volume
	if e.AuthToken != "" {
		c.Env = []corev1.EnvVar{{
			Name: cacheTokenEnv,
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: e.ServiceName()}, Key: cacheTokenKey,
			}},
		}}
	}
	if e.TransitEncryptionEnabled {
		mode := int32(0o444)
		c.VolumeMounts = []corev1.VolumeMount{{Name: cacheVolTLS, MountPath: cacheTLSDir, ReadOnly: true}}
		vols = []corev1.Volume{{
			Name: cacheVolTLS,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: cacheTLSSecret(e), DefaultMode: &mode,
			}},
		}}
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      podLbl,
					Annotations: map[string]string{"kind-aws/auth-token-sha256": hex.EncodeToString(sum[:])},
				},
				Spec: corev1.PodSpec{Containers: []corev1.Container{c}, Volumes: vols},
			},
		},
	}
}

// cacheServerArgs are the server's options: where and how it listens, then
// ElastiCache's defaults for what clients notice, then the cache parameter
// group, which wins (the server takes the last of a repeated option).
func cacheServerArgs(e config.ElastiCache, role string) []string {
	port := fmt.Sprint(e.Port)
	args := []string{e.Server(), "--protected-mode", "no"}
	if e.TransitEncryptionEnabled {
		// TLS on the same port, as AWS serves it; no client certificates.
		args = append(args,
			"--port", "0", "--tls-port", port,
			"--tls-cert-file", cacheTLSDir+"/tls.crt",
			"--tls-key-file", cacheTLSDir+"/tls.key",
			"--tls-ca-cert-file", cacheTLSDir+"/ca.crt",
			"--tls-auth-clients", "no",
			"--tls-replication", "yes",
		)
	} else {
		args = append(args, "--port", port)
	}
	if e.AuthToken != "" {
		// $(AUTH_TOKEN) is expanded by the kubelet from the Secret.
		args = append(args, "--requirepass", "$("+cacheTokenEnv+")")
	}
	if role == roleReplica {
		replicaof := "--replicaof"
		if strings.HasPrefix(e.EngineVersion, "4.") {
			replicaof = "--slaveof" // replicaof is Redis OSS 5.0's name for it
		}
		args = append(args, replicaof, e.ServiceName()+"."+Namespace+".svc.cluster.local", port)
		if e.AuthToken != "" {
			args = append(args, "--masterauth", "$("+cacheTokenEnv+")")
		}
	}
	// ElastiCache keeps no data on disk unless backups are asked for, and
	// its default parameter groups evict volatile keys first:
	// https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/ParameterGroups.Engine.html
	args = append(args, "--save", "", "--appendonly", "no", "--maxmemory-policy", "volatile-lru")
	keys := make([]string, 0, len(e.Parameters))
	for k := range e.Parameters {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--"+k, e.Parameters[k])
	}
	return args
}

// cacheProbe is ready when the server answers, and for a replica when its
// link to the primary is up, so install waits for the replicas to sync.
func cacheProbe(e config.ElastiCache, role string) string {
	cli := e.CLI() + " -h 127.0.0.1 -p " + fmt.Sprint(e.Port)
	if e.TransitEncryptionEnabled {
		cli += " --tls --cacert " + cacheTLSDir + "/ca.crt"
	}
	if e.AuthToken != "" {
		cli += ` --no-auth-warning -a "$` + cacheTokenEnv + `"`
	}
	if role == roleReplica {
		return cli + " info replication | grep -q master_link_status:up"
	}
	return cli + " ping | grep -q PONG"
}

func cacheTLSSecret(e config.ElastiCache) string { return e.ServiceName() + "-tls" }

// cacheCertificate is the certificate the nodes serve, from the kind-aws
// CA, for the endpoint names (what clients verify) and the Services (what
// the replicas verify). The servers read it once, at start, so it lasts as
// long as the CA rather than being renewed under them.
func cacheCertificate(e config.ElastiCache) *unstructured.Unstructured {
	names := []any{e.PrimaryEndpoint}
	if e.ReaderEndpoint != "" {
		names = append(names, e.ReaderEndpoint)
	}
	for _, s := range []string{e.ServiceName(), e.ReaderServiceName()} {
		names = append(names, s+"."+Namespace+".svc.cluster.local", s+"."+Namespace+".svc")
	}
	return certManagerObject("Certificate", e.ServiceName(), Namespace, map[string]any{
		specSecretName: cacheTLSSecret(e),
		"commonName":   e.PrimaryEndpoint,
		"dnsNames":     names,
		"duration":     "43800h",
		"privateKey":   map[string]any{"algorithm": "ECDSA", "size": int64(256)},
		"issuerRef":    clusterIssuerRef(CAIssuer),
	})
}
