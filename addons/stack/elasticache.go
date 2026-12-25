// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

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

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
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
//
// A group with IAM users gets localiam in front (elasticacheiam.go), with
// keys (a services instance's) or sessionKey (a kind-aws cluster's) for the
// principals it verifies.
func elasticache(
	ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File, keys iamKeys, sessionKey string,
) error {
	for _, e := range f.ElastiCache {
		if e.ClusterModeEnabled() {
			if err := applyCacheCluster(ctx, w, c, in, e); err != nil {
				return err
			}
			continue
		}
		if err := deleteCacheCluster(ctx, c, in, e); err != nil {
			return err
		}
		objs := elasticacheObjects(in, e)
		if len(e.IAMUsers) > 0 {
			pw, err := cacheProxyPassword(ctx, c, in, e)
			if err != nil {
				return err
			}
			secrets, err := cacheIAMSecrets(in, f, e, keys, sessionKey)
			if err != nil {
				return err
			}
			withCacheIAM(in, f, e, sessionKey, objs)
			// The Secrets first: a new pod mounts them.
			objs = append(append(secrets, pw), objs...)
		}
		if err := c.Apply(ctx, w, objs...); err != nil {
			return err
		}
		if e.Replicas() > 0 {
			continue
		}
		// Down to the primary alone: the replicas of an earlier install go,
		// so the reader endpoint reaches the primary.
		err := c.CS.AppsV1().Deployments(in.Namespace).Delete(ctx, e.ReaderServiceName(), metav1.DeleteOptions{})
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
func elasticacheObjects(in Instance, e config.ElastiCache) []runtimeObject {
	n := e.ServiceName()
	lbl := labels(componentElastiCache)
	lbl[cacheGroup] = e.ReplicationGroupID()
	var objs []runtimeObject
	if e.TransitEncryptionEnabled {
		objs = append(objs, cacheCertificate(in, e))
	}
	objs = append(objs, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		StringData: map[string]string{cacheTokenKey: e.AuthToken},
	})
	readerRole := rolePrimary
	if e.Replicas() > 0 {
		readerRole = roleReplica
	}
	objs = append(objs,
		cacheService(in, e, n, lbl, rolePrimary),
		cacheService(in, e, e.ReaderServiceName(), lbl, readerRole),
		cacheDeployment(in, e, n, lbl, rolePrimary, 1),
	)
	if e.Replicas() > 0 {
		objs = append(objs, cacheDeployment(in, e, e.ReaderServiceName(), lbl, roleReplica, int32(e.Replicas())))
	}
	return objs
}

func cacheService(in Instance, e config.ElastiCache, n string, lbl map[string]string, role string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{cacheGroup: e.ReplicationGroupID(), cacheRole: role},
			Ports: []corev1.ServicePort{{
				Name: cachePortName, Port: e.Port, TargetPort: intstr.FromInt32(e.Port),
			}},
		},
	}
}

func cacheDeployment(
	in Instance,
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
		Image: in.image(e.Image()),
		Args:  cacheServerArgs(in, e, role),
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
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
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
	in.pods(&d.Spec.Template.Spec)
	return d
}

// cacheServerArgs are the server's options: where and how it listens, then
// ElastiCache's defaults for what clients notice, then the cache parameter
// group, which wins (the server takes the last of a repeated option).
func cacheServerArgs(in Instance, e config.ElastiCache, role string) []string {
	port := fmt.Sprint(e.Port)
	args := []string{e.Server(), "--protected-mode", "no"}
	switch {
	case len(e.IAMUsers) > 0:
		// Behind localiam's proxy, which serves the TLS: plaintext on
		// loopback, with the certificate kept for a replica's TLS link to
		// the primary, which goes through the primary's proxy.
		args = append(args,
			"--bind", "127.0.0.1", "--port", fmt.Sprint(cacheBackendPort),
			"--tls-cert-file", cacheTLSDir+"/tls.crt",
			"--tls-key-file", cacheTLSDir+"/tls.key",
			"--tls-ca-cert-file", cacheTLSDir+"/ca.crt",
			"--tls-replication", "yes",
		)
		args = append(args, cacheIAMUserArgs(e)...)
	case e.TransitEncryptionEnabled:
		// TLS on the same port, as AWS serves it; no client certificates.
		args = append(args,
			"--port", "0", "--tls-port", port,
			"--tls-cert-file", cacheTLSDir+"/tls.crt",
			"--tls-key-file", cacheTLSDir+"/tls.key",
			"--tls-ca-cert-file", cacheTLSDir+"/ca.crt",
			"--tls-auth-clients", "no",
			"--tls-replication", "yes",
		)
	default:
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
		args = append(args, replicaof, in.host(e.ServiceName()), port)
		if e.AuthToken != "" {
			args = append(args, "--masterauth", "$("+cacheTokenEnv+")")
		}
	}
	return append(args, cacheDefaultArgs(e)...)
}

// cacheDefaultArgs are ElastiCache's defaults for what clients notice, then
// the cache parameter group, which wins (the server takes the last of a
// repeated option).
func cacheDefaultArgs(e config.ElastiCache) []string {
	// ElastiCache keeps no data on disk unless backups are asked for, and
	// its default parameter groups evict volatile keys first:
	// https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/ParameterGroups.Engine.html
	args := make([]string, 0, 6+2*len(e.Parameters))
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
	if len(e.IAMUsers) > 0 {
		cli = e.CLI() + " -h 127.0.0.1 -p " + fmt.Sprint(cacheBackendPort) // plaintext, behind the proxy
	} else if e.TransitEncryptionEnabled {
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
func cacheCertificate(in Instance, e config.ElastiCache) *unstructured.Unstructured {
	names := []any{e.PrimaryEndpoint}
	if e.ReaderEndpoint != "" {
		names = append(names, e.ReaderEndpoint)
	}
	for _, s := range []string{e.ServiceName(), e.ReaderServiceName()} {
		names = append(names, in.host(s), s+"."+in.Namespace+".svc")
	}
	return caCertificate(
		in,
		"elasticache",
		e.ServiceName(),
		cacheTLSSecret(e),
		names,
		map[string]any{specCommonName: e.PrimaryEndpoint},
	)
}
