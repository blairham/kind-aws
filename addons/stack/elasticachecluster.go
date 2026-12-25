// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"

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

// cacheClusterScript is each node's entrypoint and readiness probe with
// cluster mode enabled: it names the node, and forms or rejoins the cluster.
//
//go:embed elasticache-cluster.sh
var cacheClusterScript string

const (
	cacheBusPort      = 16379
	cacheConfDir      = "/conf"
	cacheVolConf      = "conf"
	cacheClusterShape = "kind-aws/elasticache-shape"
)

// cacheNodesService is the headless Service whose pod records each node's
// AWS name resolves to.
func cacheNodesService(e config.ElastiCache) string { return e.ServiceName() + "-nodes" }

// cacheNodeHost is node i's pod record, under cacheNodesService.
func cacheNodeHost(e config.ElastiCache, i int) string {
	return fmt.Sprintf("%s-%d.%s", e.ServiceName(), i, cacheNodesService(e))
}

// cacheShape is a cluster's shards and replicas per shard, which its
// installed StatefulSet records: the stand-in cannot reshard one.
func cacheShape(e config.ElastiCache) string {
	return fmt.Sprintf("%dx%d", e.NumNodeGroups, e.ReplicasPerNodeGroup)
}

// checkCacheShape refuses to change an installed cluster's shards or
// replicas, which would put its nodes in other shards than their slots.
func checkCacheShape(ctx context.Context, c *kube.Client, in Instance, e config.ElastiCache) error {
	sts, err := c.CS.AppsV1().StatefulSets(in.Namespace).Get(ctx, e.ServiceName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	if got := sts.Annotations[cacheClusterShape]; got != cacheShape(e) {
		return fmt.Errorf("elasticache %s: the installed cluster has %s shards x replicas and kind-aws.yml asks for "+
			"%s; the stand-in cannot reshard one: kubectl -n %s delete statefulset %s, then install again",
			e.Endpoint(), got, cacheShape(e), in.Namespace, e.ServiceName())
	}
	return nil
}

// cacheClusterObjects are a cluster's Secret, Certificate (with transit
// encryption), entrypoint ConfigMap, Services (the configuration endpoint's,
// over every node, and the headless one for the nodes' own names) and the
// StatefulSet of its nodes, each shard's in turn.
func cacheClusterObjects(in Instance, e config.ElastiCache) []runtimeObject {
	n := e.ServiceName()
	lbl := labels(componentElastiCache)
	lbl[cacheGroup] = e.ReplicationGroupID()
	sel := map[string]string{cacheGroup: e.ReplicationGroupID()}
	var objs []runtimeObject
	if e.TransitEncryptionEnabled {
		objs = append(objs, cacheClusterCertificate(in, e))
	}
	ports := []corev1.ServicePort{{Name: cachePortName, Port: e.Port, TargetPort: intstr.FromInt32(e.Port)}}
	objs = append(objs,
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
			StringData: map[string]string{cacheTokenKey: e.AuthToken},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
			Data:       map[string]string{"cluster.sh": cacheClusterScript},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
			Spec:       corev1.ServiceSpec{Selector: sel, Ports: ports},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: cacheNodesService(e), Namespace: in.Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				ClusterIP: corev1.ClusterIPNone,
				// The nodes find each other by name before any is ready.
				PublishNotReadyAddresses: true,
				Selector:                 sel,
				Ports:                    ports,
			},
		},
		cacheClusterStatefulSet(in, e, lbl, sel),
	)
	return objs
}

func cacheClusterStatefulSet(in Instance, e config.ElastiCache, lbl, sel map[string]string) *appsv1.StatefulSet {
	podLbl := map[string]string{}
	for k, v := range lbl {
		podLbl[k] = v
	}
	script := cacheConfDir + "/cluster.sh"
	c := corev1.Container{
		Name:    e.Engine,
		Image:   in.image(e.Image()),
		Command: append([]string{"sh", script, "start"}, cacheClusterArgs(e)...),
		Env:     cacheClusterEnv(e),
		Ports: []corev1.ContainerPort{
			{Name: cachePortName, ContainerPort: e.Port},
			{Name: "bus", ContainerPort: cacheBusPort},
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"sh", script, "ready"}}},
			PeriodSeconds: 2, TimeoutSeconds: 10,
		},
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("64Mi"),
		}},
	}
	vols := cacheClusterVolumes(e, &c)
	// The token reaches the server through the environment and the script
	// through a volume, so a change to either rolls the nodes only through
	// these checksums.
	token := sha256.Sum256([]byte(e.AuthToken))
	sum := sha256.Sum256([]byte(cacheClusterScript))
	replicas := int32(e.Nodes())
	s := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: e.ServiceName(), Namespace: in.Namespace, Labels: lbl,
			Annotations: map[string]string{cacheClusterShape: cacheShape(e)},
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas:    &replicas,
			ServiceName: cacheNodesService(e),
			// Every node starts at once: the first forms the cluster only
			// when all of them answer.
			PodManagementPolicy: appsv1.ParallelPodManagement,
			Selector:            &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLbl,
					Annotations: map[string]string{
						"kind-aws/auth-token-sha256": hex.EncodeToString(token[:]),
						"kind-aws/script-sha256":     hex.EncodeToString(sum[:]),
					},
				},
				Spec: corev1.PodSpec{Containers: []corev1.Container{c}, Volumes: vols},
			},
		},
	}
	in.pods(&s.Spec.Template.Spec)
	return s
}

// cacheClusterArgs are a cluster node's server options; the script adds its
// AWS name. Nodes are named to clients by hostname with transit encryption
// and by address without, as AWS names them.
func cacheClusterArgs(e config.ElastiCache) []string {
	port := strconv.Itoa(int(e.Port))
	args := []string{
		"--protected-mode", "no",
		"--cluster-enabled", "yes",
		"--cluster-config-file", "nodes.conf",
		"--cluster-port", strconv.Itoa(cacheBusPort),
	}
	if e.TransitEncryptionEnabled {
		args = append(args,
			"--port", "0", "--tls-port", port,
			"--tls-cert-file", cacheTLSDir+"/tls.crt",
			"--tls-key-file", cacheTLSDir+"/tls.key",
			"--tls-ca-cert-file", cacheTLSDir+"/ca.crt",
			"--tls-auth-clients", "no",
			"--tls-replication", "yes",
			"--tls-cluster", "yes",
			"--cluster-preferred-endpoint-type", "hostname",
		)
	} else {
		args = append(args, "--port", port, "--cluster-preferred-endpoint-type", "ip")
	}
	if e.AuthToken != "" {
		// $(AUTH_TOKEN) is expanded by the kubelet from the Secret; every
		// node may become a replica.
		args = append(args,
			"--requirepass", "$("+cacheTokenEnv+")", "--masterauth", "$("+cacheTokenEnv+")")
	}
	return append(args, cacheDefaultArgs(e)...)
}

// cacheClusterCertificate is the certificate the nodes serve: AWS's, a
// wildcard over the group's node domain, which covers the configuration
// endpoint and every node's name.
func cacheClusterCertificate(in Instance, e config.ElastiCache) *unstructured.Unstructured {
	return caCertificate(
		in,
		"elasticache",
		e.ServiceName(),
		cacheTLSSecret(e),
		[]any{e.ConfigurationEndpoint, "*." + e.NodeDomain()},
		map[string]any{specCommonName: e.ConfigurationEndpoint},
	)
}

// applyCacheCluster runs a group with cluster mode enabled, in place of one
// with it disabled that an earlier install may have left.
func applyCacheCluster(ctx context.Context, w io.Writer, c *kube.Client, in Instance, e config.ElastiCache) error {
	if err := checkCacheShape(ctx, c, in, e); err != nil {
		return err
	}
	if err := c.Apply(ctx, w, cacheClusterObjects(in, e)...); err != nil {
		return err
	}
	for _, d := range []string{e.ServiceName(), e.ReaderServiceName()} {
		err := c.CS.AppsV1().Deployments(in.Namespace).Delete(ctx, d, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	err := c.CS.CoreV1().Services(in.Namespace).Delete(ctx, e.ReaderServiceName(), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// deleteCacheCluster removes what cluster mode ran for a group that now has
// it disabled.
func deleteCacheCluster(ctx context.Context, c *kube.Client, in Instance, e config.ElastiCache) error {
	err := c.CS.AppsV1().StatefulSets(in.Namespace).Delete(ctx, e.ServiceName(), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	err = c.CS.CoreV1().Services(in.Namespace).Delete(ctx, cacheNodesService(e), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// cacheClusterEnv is what elasticache-cluster.sh is told about its node.
func cacheClusterEnv(e config.ElastiCache) []corev1.EnvVar {
	tls := "no"
	if e.TransitEncryptionEnabled {
		tls = "yes"
	}
	env := []corev1.EnvVar{
		{
			Name:      "POD_NAME",
			ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}},
		},
		{Name: "GROUP", Value: e.ReplicationGroupID()},
		{Name: "NODE_DOMAIN", Value: e.NodeDomain()},
		{Name: "SHARDS", Value: strconv.Itoa(e.NumNodeGroups)},
		{Name: "REPLICAS", Value: strconv.Itoa(e.ReplicasPerNodeGroup)},
		{Name: "PORT", Value: strconv.Itoa(int(e.Port))},
		{Name: "BUS", Value: strconv.Itoa(cacheBusPort)},
		{Name: "TLS", Value: tls},
		{Name: "CLI", Value: e.CLI()},
		{Name: "SERVER", Value: e.Server()},
	}
	if e.AuthToken != "" {
		env = append(env, corev1.EnvVar{
			Name: cacheTokenEnv,
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: e.ServiceName()}, Key: cacheTokenKey,
			}},
		})
	}
	return env
}

// cacheClusterVolumes are a node's entrypoint and, with transit encryption,
// its certificate, mounted into c.
func cacheClusterVolumes(e config.ElastiCache, c *corev1.Container) []corev1.Volume {
	c.VolumeMounts = []corev1.VolumeMount{{Name: cacheVolConf, MountPath: cacheConfDir, ReadOnly: true}}
	vols := []corev1.Volume{{
		Name: cacheVolConf,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: e.ServiceName()},
		}},
	}}
	if e.TransitEncryptionEnabled {
		mode := int32(0o444)
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: cacheVolTLS, MountPath: cacheTLSDir, ReadOnly: true})
		vols = append(vols, corev1.Volume{
			Name: cacheVolTLS,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: cacheTLSSecret(e), DefaultMode: &mode,
			}},
		})
	}
	return vols
}
