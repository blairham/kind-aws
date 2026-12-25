// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

type runtimeObject = runtime.Object

// Names shared by the add-ons' objects.
const (
	appLabel    = "kind-aws/app"
	rdsInstance = "kind-aws/rds"
	volConfig   = "config"
	volData     = "data"
	// volInit holds the scripts the official images run on an empty data
	// directory, from initDir.
	volInit          = "init"
	initDir          = "/docker-entrypoint-initdb.d"
	rootPasswordKey  = "MYSQL_ROOT_PASSWORD"
	masterUserScript = "10-master-user.sql"
	mysqlPort        = "mysql"
)

// rds runs one MySQL or Postgres (rdspostgres.go) per instance, with the master user RDS creates, and
// coredns.go makes the instance's real endpoint resolve to it in the cluster.
// An instance with IAM database authentication gets localiam in front,
// verifying tokens signed with keys (rdsiam.go).
//
// sessionKey, on a kind-aws cluster, is the Pod Identity session key, with
// which localiam verifies the agent's per-pod credentials; a services
// instance has none.
func rds(
	ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File, keys iamKeys, sessionKey string,
) error {
	for _, r := range f.RDS {
		objs := rdsObjects(in, r)
		if r.Engine == config.EnginePostgres && !r.IAMDatabaseAuthenticationEnabled {
			objs = withPostgresTLS(in, r, objs)
		}
		if r.IAMDatabaseAuthenticationEnabled {
			var err error
			if objs, err = withLocalIAM(in, f, r, keys, sessionKey, objs); err != nil {
				return err
			}
		}
		if err := c.Apply(ctx, w, objs...); err != nil {
			return err
		}
	}
	return nil
}

func rdsObjects(in Instance, r config.RDS) []runtimeObject {
	if r.Engine == config.EnginePostgres {
		return postgresObjects(in, r)
	}
	n := r.ServiceName()
	lbl := labels(componentRDS)
	lbl[rdsInstance] = r.Identifier()
	sel := map[string]string{rdsInstance: r.Identifier()}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		StringData: map[string]string{
			rootPasswordKey: r.MasterPassword,
			// Runs once, on an empty data directory: RDS's master user has
			// every privilege, with grant option, from any host.
			masterUserScript: masterUserSQL(r.MasterUsername, r.MasterPassword),
		},
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		Spec: corev1.ServiceSpec{
			Selector: sel,
			Ports: []corev1.ServicePort{{
				Name: mysqlPort, Port: r.Port, TargetPort: intstr.FromInt32(3306),
			}},
		},
	}
	one := int32(1)
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		Spec: appsv1.StatefulSetSpec{
			Replicas:    &one,
			ServiceName: n,
			Selector:    &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "mysql",
						Image: in.image(r.Image()),
						Args:  mysqldArgs(r),
						Env: []corev1.EnvVar{{
							Name: rootPasswordKey,
							ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: n}, Key: rootPasswordKey,
							}},
						}},
						Ports: []corev1.ContainerPort{{Name: mysqlPort, ContainerPort: 3306}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
								"sh", "-c", `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -h127.0.0.1 -e 'SELECT 1'`,
							}}},
							PeriodSeconds: 5, TimeoutSeconds: 5,
						},
						Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
							corev1.ResourceMemory: resource.MustParse("512Mi"),
						}},
						VolumeMounts: []corev1.VolumeMount{
							{Name: volData, MountPath: "/var/lib/mysql"},
							{Name: volInit, MountPath: initDir, ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{{
						Name: volInit,
						VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: n,
							Items:      []corev1.KeyToPath{{Key: masterUserScript, Path: masterUserScript}},
						}},
					}},
				},
			},
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{in.dataClaim(r.Storage, nil)},
		},
	}
	in.pods(&sts.Spec.Template.Spec)
	return []runtimeObject{secret, svc, sts}
}

// mysqldArgs are RDS's defaults for what clients notice, then the
// instance's parameter group, which wins (mysqld takes the last of a
// repeated option).
func mysqldArgs(r config.RDS) []string {
	keys := make([]string, 0, len(r.Parameters))
	for k := range r.Parameters {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]string, 0, 1+len(keys))
	args = append(args, "--max-allowed-packet=64M")
	for _, k := range keys {
		args = append(args, "--"+k+"="+r.Parameters[k])
	}
	return args
}

// masterUserSQL creates RDS's master user. root keeps the same password.
func masterUserSQL(user, password string) string {
	if user == "root" {
		return "SELECT 1;\n"
	}
	return fmt.Sprintf(
		"CREATE USER IF NOT EXISTS %s@'%%' IDENTIFIED BY %s;\nGRANT ALL PRIVILEGES ON *.* TO %s@'%%' WITH GRANT OPTION;\n",
		sqlString(user),
		sqlString(password),
		sqlString(user),
	)
}

// sqlString quotes s as a MySQL string literal.
func sqlString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	return "'" + r.Replace(s) + "'"
}

// tolerateAll lets kind-aws's own pods run on tainted node groups too.
func tolerateAll() []corev1.Toleration {
	return []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
}
