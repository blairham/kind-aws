// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"fmt"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/internal/config"
)

const (
	pgPasswordKey = "POSTGRES_PASSWORD"
	pgPortName    = "postgres"
	pgContainer   = "postgres"
	// pgRolesScript runs once, on an empty data directory: the roles RDS
	// has on every instance that scripts grant. rds_iam is created whether
	// or not IAM authentication is on, so a change of mind later finds it.
	pgRolesScript = "10-rds-roles.sql"
	pgRolesSQL    = "CREATE ROLE rds_iam;\n"
	// pgData is a directory below the volume's root, which may hold
	// lost+found, and is the same for every major (18's image moved its own
	// default).
	pgDataMount = "/var/lib/postgresql/data"
	pgData      = pgDataMount + "/pgdata"
	// pgSocketDir is the official images' socket directory. With IAM
	// authentication it is shared with localiam's proxy and is the only way
	// in: Postgres listens on no TCP address.
	pgSocketDir    = "/var/run/postgresql"
	pgSocketVolume = "postgres-socket"
	pgSocket       = pgSocketDir + "/.s.PGSQL.5432"
	pgAuthDir      = "/etc/postgresql-auth"
	pgAuthVolume   = "postgres-auth"
	pgHBAKey       = "pg_hba.conf"
	pgIdentKey     = "pg_ident.conf"
	// pgUID is the official (Debian) images' postgres user and group.
	pgUID = 999
	// pgProxyUID is the proxy's OS user, nobody in the Postgres image's
	// passwd: peer authentication names the connecting process's user, and
	// only this one may act as a member of rds_iam. Its group is postgres's,
	// which the socket's 0770 admits.
	pgProxyUID  = 65534
	pgProxyUser = "nobody"
)

// postgresObjects run one Postgres per instance, with the master user RDS
// creates: the image's bootstrap superuser, with the master password.
func postgresObjects(in Instance, r config.RDS) []runtimeObject {
	n := r.ServiceName()
	lbl := labels(componentRDS)
	lbl[rdsInstance] = r.Identifier()
	sel := map[string]string{rdsInstance: r.Identifier()}
	db := r.DBName
	if db == "" {
		// RDS creates only the postgres database without a db_name; the image
		// would otherwise name one after the master user.
		db = "postgres"
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		StringData: map[string]string{pgPasswordKey: r.MasterPassword, pgRolesScript: pgRolesSQL},
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		Spec: corev1.ServiceSpec{
			Selector: sel,
			Ports: []corev1.ServicePort{{
				Name: pgPortName, Port: r.Port, TargetPort: intstr.FromInt32(config.DefaultPostgresPort),
			}},
		},
	}
	args := make([]string, 0, 2*len(r.Parameters))
	for _, k := range r.PostgresParameters() {
		args = append(args, "-c", k+"="+r.Parameters[k])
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
						Name:  pgContainer,
						Image: in.image(r.Image()),
						Args:  args,
						Env: []corev1.EnvVar{
							{Name: "POSTGRES_USER", Value: r.MasterUsername},
							{Name: pgPasswordKey, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: n}, Key: pgPasswordKey,
							}}},
							{Name: "POSTGRES_DB", Value: db},
							{Name: "PGDATA", Value: pgData},
						},
						Ports: []corev1.ContainerPort{{Name: pgPortName, ContainerPort: config.DefaultPostgresPort}},
						ReadinessProbe: &corev1.Probe{
							// The entrypoint's temporary server answers on the
							// socket during init; the real one is PID 1, which
							// the entrypoint becomes with exec.
							ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
								"sh", "-c", "grep -qx postgres /proc/1/comm && pg_isready -q -h " + pgSocketDir,
							}}},
							PeriodSeconds: 5, TimeoutSeconds: 5,
						},
						Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
							corev1.ResourceMemory: resource.MustParse("256Mi"),
						}},
						VolumeMounts: []corev1.VolumeMount{
							{Name: volData, MountPath: pgDataMount},
							{Name: volInit, MountPath: initDir, ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{{
						Name: volInit,
						VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: n,
							Items:      []corev1.KeyToPath{{Key: pgRolesScript, Path: pgRolesScript}},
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

// pgHBA is the instance's pg_hba.conf with IAM authentication: members of
// rds_iam log in over the socket only, as the proxy's OS user, and never with
// a password; every other role with its password. pg_ident.conf names
// +rds_iam only from Postgres 16; on 14 and 15 the line is trust, and the
// socket's 0770 (postgres's user and group) is the gate. See kind-aws#52 for
// the measurements.
func pgHBA(r config.RDS) string {
	iam := "peer map=rds_iam"
	if !r.MajorAtLeast(16) {
		iam = "trust"
	}
	return "# kind-aws: RDS IAM database authentication through localiam's proxy\n" +
		"local all +rds_iam " + iam + "\n" +
		"local all all scram-sha-256\n"
}

func pgIdent() string { return "rds_iam " + pgProxyUser + " +rds_iam\n" }

// withPostgresIAM moves Postgres to its socket only, behind the proxy, with
// the pg_hba.conf above.
func withPostgresIAM(objs []runtimeObject, r config.RDS) {
	for _, o := range objs {
		switch v := o.(type) {
		case *corev1.Secret:
			if v.Name == r.ServiceName() {
				v.StringData[pgHBAKey], v.StringData[pgIdentKey] = pgHBA(r), pgIdent()
			}
		case *appsv1.StatefulSet:
			pod := &v.Spec.Template
			pg := &pod.Spec.Containers[0]
			pg.Args = append(pg.Args,
				"-c", "listen_addresses=",
				"-c", "unix_socket_permissions=0770",
				"-c", "hba_file="+pgAuthDir+"/"+pgHBAKey,
				"-c", "ident_file="+pgAuthDir+"/"+pgIdentKey)
			pg.Ports = nil
			pg.VolumeMounts = append(pg.VolumeMounts,
				corev1.VolumeMount{Name: pgSocketVolume, MountPath: pgSocketDir},
				corev1.VolumeMount{Name: pgAuthVolume, MountPath: pgAuthDir, ReadOnly: true})
			pod.Spec.Volumes = append(pod.Spec.Volumes,
				corev1.Volume{Name: pgSocketVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				corev1.Volume{Name: pgAuthVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName: r.ServiceName(),
					Items:      []corev1.KeyToPath{{Key: pgHBAKey, Path: pgHBAKey}, {Key: pgIdentKey, Path: pgIdentKey}},
				}}})
		}
	}
}

// pgProxyContainer is localiam's proxy in front of Postgres's socket.
func pgProxyContainer(in Instance, r config.RDS) corev1.Container {
	args := []string{
		"proxy", "-verify-url=http://" + localiamAPI,
		fmt.Sprintf("-pg-listen=:%d", config.DefaultPostgresPort), "-pg-backend-socket=" + pgSocket,
		// What the SDK signs: the endpoint and port the client dials.
		"-pg-host=" + r.Endpoint, "-pg-port=" + strconv.Itoa(int(r.Port)),
		"-pg-tls-cert=" + rdsTLSDir + "/tls.crt", "-pg-tls-key=" + rdsTLSDir + "/tls.key",
	}
	if r.ForceSSL() {
		args = append(args, "-pg-force-ssl")
	}
	uid, gid := int64(pgProxyUID), int64(pgUID)
	return corev1.Container{
		Name:  "localiam-proxy",
		Image: in.image(LocalIAMImage),
		Args:  args,
		VolumeMounts: []corev1.VolumeMount{
			{Name: rdsTLSVolume, MountPath: rdsTLSDir, ReadOnly: true},
			{Name: pgSocketVolume, MountPath: pgSocketDir},
		},
		SecurityContext: &corev1.SecurityContext{RunAsUser: &uid, RunAsGroup: &gid, RunAsNonRoot: new(true)},
		Ports:           []corev1.ContainerPort{{Name: pgPortName, ContainerPort: config.DefaultPostgresPort}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{
				Port: intstr.FromInt32(config.DefaultPostgresPort),
			}},
			PeriodSeconds: 5,
		},
	}
}
