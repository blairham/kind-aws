// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// A replication group with IAM users gets localiam in front, as an RDS
// instance with IAM database authentication does: the server moves to
// loopback, localiam's proxy takes the group's port and its TLS, and a
// localiam server beside it on loopback holds the principals and the grants.
// The proxy verifies an IAM user's token and logs it in to the server as that
// user with a password only the proxy has; every other login (the default
// user's authToken, a replica's) it passes on for the server to decide.
const (
	cacheBackendPort = 6380
	// cacheProxyPassEnv names the proxy's backend password in both
	// containers: localiam reads it, and the server's --user expands it.
	cacheProxyPassEnv = "LOCALIAM_REDIS_BACKEND_PASSWORD"
	cacheProxyPassKey = "password"
)

func cacheLocaliamName(e config.ElastiCache) string { return e.ServiceName() + "-localiam" }

func cacheProxySecret(e config.ElastiCache) string { return cacheLocaliamName(e) + "-backend" }

// cacheIAMSecrets are a group's localiam Secrets: the principals, and a spec
// per association granting elasticache:Connect as its elastiCache: section
// does for this group. They are all an association change touches.
func cacheIAMSecrets(
	in Instance, f *config.File, e config.ElastiCache, keys iamKeys, sessionKey string,
) ([]runtimeObject, error) {
	data, specs, err := localiamFiles(in, f, keys, sessionKey, func(a config.Association) map[string]any {
		users := f.ElastiCacheConnectUsers(a, e)
		if users == nil {
			return nil
		}
		return map[string]any{"elastiCache": true, "elastiCacheUsers": users}
	})
	if err != nil {
		return nil, err
	}
	n := cacheLocaliamName(e)
	lbl := cacheLabels(e)
	return []runtimeObject{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl}, Data: data},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: n + "-specs", Namespace: in.Namespace, Labels: lbl},
			Data:       specs,
		},
	}, nil
}

func cacheLabels(e config.ElastiCache) map[string]string {
	lbl := labels(componentElastiCache)
	lbl[cacheGroup] = e.ReplicationGroupID()
	return lbl
}

// cacheProxyPassword is the password the proxy logs IAM users in to the
// server with: made once and kept, since the running servers hold it.
func cacheProxyPassword(
	ctx context.Context, c *kube.Client, in Instance, e config.ElastiCache,
) (*corev1.Secret, error) {
	pw := randomHex(24)
	s, err := c.CS.CoreV1().Secrets(in.Namespace).Get(ctx, cacheProxySecret(e), metav1.GetOptions{})
	switch {
	case err == nil && len(s.Data[cacheProxyPassKey]) > 0:
		pw = string(s.Data[cacheProxyPassKey])
	case err != nil && !apierrors.IsNotFound(err):
		return nil, err
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: cacheProxySecret(e), Namespace: in.Namespace, Labels: cacheLabels(e)},
		Data:       map[string][]byte{cacheProxyPassKey: []byte(pw)},
	}, nil
}

// withCacheIAM puts localiam in front of each of the group's Deployments.
func withCacheIAM(in Instance, f *config.File, e config.ElastiCache, sessionKey string, objs []runtimeObject) {
	token := localiamToken(in, cacheLocaliamName(e), sessionKey)
	for _, o := range objs {
		d, ok := o.(*appsv1.Deployment)
		if !ok {
			continue
		}
		pod := &d.Spec.Template.Spec
		server := &pod.Containers[0]
		server.Ports = nil
		server.Env = append(server.Env, cacheProxyPassVar(e))
		pod.Containers = append(pod.Containers,
			corev1.Container{
				Name:  localiamServerName,
				Image: in.image(LocalIAMImage),
				Args: append([]string{
					localiamServer, "-listen=" + localiamAPI, "-region=" + f.Region, "-token=" + token,
					"-principals=" + localiamDir + "/" + principalsFile, "-specs=" + localiamSpecsDir, localiamReload,
				}, sessionArgs(sessionKey != "")...),
				VolumeMounts: []corev1.VolumeMount{
					{Name: localiamVolume, MountPath: localiamDir, ReadOnly: true},
					{Name: localiamSpecsVolume, MountPath: localiamSpecsDir, ReadOnly: true},
				},
			},
			cacheProxyContainer(in, e),
		)
		n := cacheLocaliamName(e)
		pod.Volumes = append(pod.Volumes,
			corev1.Volume{
				Name:         localiamVolume,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: n}},
			},
			corev1.Volume{
				Name:         localiamSpecsVolume,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: n + "-specs"}},
			},
		)
	}
}

func cacheProxyPassVar(e config.ElastiCache) corev1.EnvVar {
	return corev1.EnvVar{
		Name: cacheProxyPassEnv,
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: cacheProxySecret(e)}, Key: cacheProxyPassKey,
		}},
	}
}

// cacheProxyContainer is localiam's Redis proxy on the group's port, serving
// the group's certificate.
func cacheProxyContainer(in Instance, e config.ElastiCache) corev1.Container {
	users := make([]string, 0, len(e.IAMUsers))
	for _, u := range e.IAMUsers {
		users = append(users, u.UserID)
	}
	return corev1.Container{
		Name:  localiamProxyName,
		Image: in.image(LocalIAMImage),
		Args: []string{
			localiamProxyCmd, "-verify-url=http://" + localiamAPI,
			fmt.Sprintf("-redis-listen=:%d", e.Port), fmt.Sprintf("-redis-backend=127.0.0.1:%d", cacheBackendPort),
			// What the client signs: the replication group's id.
			"-redis-replication-group=" + e.ReplicationGroupID(),
			"-redis-tls-cert=" + cacheTLSDir + "/tls.crt", "-redis-tls-key=" + cacheTLSDir + "/tls.key",
			"-redis-iam-users=" + strings.Join(users, ","),
		},
		Env:          []corev1.EnvVar{cacheProxyPassVar(e)},
		VolumeMounts: []corev1.VolumeMount{{Name: cacheVolTLS, MountPath: cacheTLSDir, ReadOnly: true}},
		Ports:        []corev1.ContainerPort{{Name: cachePortName, ContainerPort: e.Port}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(e.Port)}},
			PeriodSeconds: 2,
		},
	}
}

// cacheIAMUserArgs are the server's IAM users: each with its access string
// and the proxy's password, which no client is given.
//
// Each rule is an argument of its own: the server takes the words after an
// option up to the next one, and one argument with spaces in it would be
// read as a single word, the user's name.
func cacheIAMUserArgs(e config.ElastiCache) []string {
	var args []string
	for _, u := range e.IAMUsers {
		args = append(append(append(args, "--user", u.UserID), strings.Fields(u.Access())...),
			">$("+cacheProxyPassEnv+")")
	}
	return args
}
