// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
)

type runtimeObject = runtime.Object

// Names shared by the add-ons' objects.
const (
	appLabel         = "kind-aws/app"
	volConfig        = "config"
	volData          = "data"
	rootPasswordKey  = "MYSQL_ROOT_PASSWORD"
	masterUserScript = "10-master-user.sql"
	mysqlPort        = "mysql"
)

// rds runs one MySQL per instance, with the master user RDS creates, and
// makes the instance's real endpoint resolve to it in the cluster.
func rds(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	if len(f.RDS) == 0 {
		return corednsRewrite(ctx, w, c, nil)
	}
	for _, r := range f.RDS {
		if err := c.Apply(ctx, w, rdsObjects(r)...); err != nil {
			return err
		}
	}
	return corednsRewrite(ctx, w, c, f.RDS)
}

func rdsObjects(r config.RDS) []runtimeObject {
	n := r.ServiceName()
	lbl := labels("rds")
	lbl["kind-aws/rds"] = r.Identifier()
	sel := map[string]string{"kind-aws/rds": r.Identifier()}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: Namespace, Labels: lbl},
		StringData: map[string]string{
			rootPasswordKey: r.MasterPassword,
			// Runs once, on an empty data directory: RDS's master user has
			// every privilege, with grant option, from any host.
			masterUserScript: masterUserSQL(r.MasterUsername, r.MasterPassword),
		},
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: Namespace, Labels: lbl},
		Spec: corev1.ServiceSpec{
			Selector: sel,
			Ports: []corev1.ServicePort{{
				Name: mysqlPort, Port: r.Port, TargetPort: intstr.FromInt32(3306),
			}},
		},
	}
	one := int32(1)
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.StatefulSetSpec{
			Replicas:    &one,
			ServiceName: n,
			Selector:    &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "mysql",
						Image: "mysql:" + r.Version,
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
							{Name: "init", MountPath: "/docker-entrypoint-initdb.d", ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{{
						Name: "init",
						VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: n,
							Items:      []corev1.KeyToPath{{Key: masterUserScript, Path: masterUserScript}},
						}},
					}},
				},
			},
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{
				ObjectMeta: metav1.ObjectMeta{Name: volData},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse(r.Storage),
					}},
				},
			}},
		},
	}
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

const (
	corefileBegin = "    # kind-aws: begin (managed; edits here are replaced)"
	corefileEnd   = "    # kind-aws: end"
)

// corednsRewrite makes each RDS endpoint resolve, inside the cluster, to its
// stand-in Service, and answer under the endpoint's own name, so clients
// connect to the hostname they were given.
func corednsRewrite(ctx context.Context, w io.Writer, c *kube.Client, instances []config.RDS) error {
	cms := c.CS.CoreV1().ConfigMaps("kube-system")
	cm, err := cms.Get(ctx, "coredns", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading the coredns ConfigMap: %w", err)
	}
	var block []string
	for _, r := range instances {
		block = append(block, rewriteRule(r.Endpoint, r.ServiceName()+"."+Namespace+".svc.cluster.local")...)
	}
	updated, err := SetCorefileBlock(cm.Data["Corefile"], block)
	if err != nil {
		return err
	}
	if updated == cm.Data["Corefile"] {
		return nil
	}
	cm.Data["Corefile"] = updated
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{FieldManager: kube.FieldManager}); err != nil {
		return err
	}
	output.Progress(w, "  coredns: %d RDS endpoint(s) rewritten", len(instances))
	return restartCoreDNS(ctx, c)
}

func rewriteRule(from, to string) []string {
	q := func(s string) string { return "^" + regexp.QuoteMeta(s+".") + "$" }
	return []string{
		"    rewrite stop {",
		"        name regex " + q(from) + " " + to + ".",
		"        answer name " + q(to) + " " + from + ".",
		"    }",
	}
}

// SetCorefileBlock replaces kind-aws's block in the root server block of a
// Corefile (or removes it when lines is empty).
func SetCorefileBlock(corefile string, lines []string) (string, error) {
	var out []string
	in := false
	for l := range strings.SplitSeq(corefile, "\n") {
		switch {
		case l == corefileBegin:
			in = true
		case in && l == corefileEnd:
			in = false
		case !in:
			out = append(out, l)
		}
	}
	if len(lines) == 0 {
		return strings.Join(out, "\n"), nil
	}
	for i, l := range out {
		if strings.HasPrefix(strings.TrimSpace(l), ".:53") {
			block := append(append([]string{corefileBegin}, lines...), corefileEnd)
			res := append(append(append([]string{}, out[:i+1]...), block...), out[i+1:]...)
			return strings.Join(res, "\n"), nil
		}
	}
	return "", fmt.Errorf("the Corefile has no .:53 server block")
}

// restartCoreDNS rolls CoreDNS so the new Corefile takes effect now rather
// than at the reload plugin's next check.
func restartCoreDNS(ctx context.Context, c *kube.Client) error {
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kind-aws/restarted":%q}}}}}`,
		metav1.Now().UTC().Format("2006-01-02T15:04:05Z"))
	_, err := c.CS.AppsV1().Deployments("kube-system").Patch(ctx, "coredns", types.StrategicMergePatchType,
		[]byte(patch), metav1.PatchOptions{FieldManager: kube.FieldManager})
	return err
}
