// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kindstack-io/kind-aws/addons/config"
)

// A cluster with IAM access control gets localiam in each broker pod, as an
// RDS instance with IAM database authentication does: its Kafka proxy takes
// MSK's IAM port (9098) and its TLS, verifies each connection's
// AWS_MSK_IAM or OAUTHBEARER token, and authorizes every request against the
// association's kafka-cluster grants; a localiam server beside it on
// loopback holds the principals and the grants. Behind the proxy the broker
// has a plaintext listener on loopback that advertises the broker's AWS name
// on 9098, so metadata sends clients back through a proxy (RFC 0002 of
// localiam) with nothing rewritten.
const (
	mskIAMListener    = "CLIENT_IAM"
	mskPortIAMBackend = 19098
)

func mskLocaliamName(m config.MSK) string { return m.Name() + "-localiam" }

// mskIAMSecrets are a cluster's localiam Secrets: the principals, and a spec
// per association granting kafka-cluster actions as its msk: statements do
// on this cluster. They are all an association change touches.
func mskIAMSecrets(
	in Instance,
	f *config.File,
	m config.MSK,
	keys iamKeys,
	sessionKey string,
) ([]runtimeObject, error) {
	data, specs, err := localiamFiles(in, f, keys, sessionKey, func(a config.Association) map[string]any {
		perms := f.MSKPermissions(a, m)
		if perms == nil {
			return nil
		}
		return map[string]any{"msk": perms}
	})
	if err != nil {
		return nil, err
	}
	n := mskLocaliamName(m)
	lbl := labels(componentMSK)
	lbl[mskCluster] = m.Name()
	return []runtimeObject{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl}, Data: data},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: n + "-specs", Namespace: in.Namespace, Labels: lbl},
			Data:       specs,
		},
	}, nil
}

// withMSKIAM puts localiam in each broker pod of the cluster's StatefulSet.
func withMSKIAM(in Instance, f *config.File, m config.MSK, sessionKey string, objs []runtimeObject) {
	token := localiamToken(in, mskLocaliamName(m), sessionKey)
	n := mskLocaliamName(m)
	for _, o := range objs {
		sts, ok := o.(*appsv1.StatefulSet)
		if !ok {
			continue
		}
		pod := &sts.Spec.Template.Spec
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
			mskProxyContainer(in, m),
		)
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

// mskProxyContainer is localiam's Kafka proxy on 9098. One spec serves every
// broker, so it names them all: a token must be signed for the broker the
// client dialed (localiam checks the TLS SNI against the list).
func mskProxyContainer(in Instance, m config.MSK) corev1.Container {
	return corev1.Container{
		Name:  localiamProxyName,
		Image: in.image(LocalIAMImage),
		Args: []string{
			localiamProxyCmd, "-verify-url=http://" + localiamAPI,
			fmt.Sprintf("-kafka-listen=:%d", config.MSKPortIAM),
			fmt.Sprintf("-kafka-backend=127.0.0.1:%d", mskPortIAMBackend),
			"-kafka-host=" + strings.Join(mskHosts(m), ","),
			"-kafka-tls-cert=" + mskTLSDir + "/tls.crt", "-kafka-tls-key=" + mskTLSDir + "/tls.key",
			// A super user of the brokers (mskacl.go): IAM clients are not
			// held to Kafka ACLs.
			"-kafka-backend-user=" + mskIAMUser,
		},
		Env: []corev1.EnvVar{{
			Name: "LOCALIAM_KAFKA_BACKEND_PASSWORD",
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: m.Name()}, Key: mskIAMPWKey,
			}},
		}},
		VolumeMounts: []corev1.VolumeMount{{Name: cacheVolTLS, MountPath: mskTLSDir, ReadOnly: true}},
		Ports:        []corev1.ContainerPort{{Name: fmt.Sprint("tcp-", config.MSKPortIAM), ContainerPort: config.MSKPortIAM}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(config.MSKPortIAM)},
			},
			PeriodSeconds: 2,
		},
	}
}
