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

// mskStart is each broker's entrypoint: it fills in the broker's own id and
// names, formats its storage, keeps the SCRAM users in step with the config
// once the broker answers, and runs Kafka.
//
//go:embed msk-start.sh
var mskStart string

const (
	mskCluster = "kind-aws/msk"
	mskConfDir = "/etc/kind-aws"
	mskUserDir = "/etc/kind-aws-users"
	mskTLSDir  = "/tls"
	mskDataDir = "/var/lib/kafka/data"
	// The stand-in's own listeners, between brokers and to the KRaft
	// controllers, on ports MSK gives clients nothing on. They carry
	// plaintext: what clients see is the client listeners.
	mskPortInternal   = 19092
	mskPortController = 19093
	// mskKeystorePassword guards nothing secret (the keystore is the
	// broker certificate from the cluster's own CA), but PKCS#12 needs one.
	mskKeystorePassword = "kind-aws"
	// mskHeap is each broker's JVM heap: enough for a laptop's topics.
	mskHeap = "-Xms128m -Xmx256m"
	// mskToolHeap is the heap of the Kafka tools the entrypoint runs.
	mskToolHeap = "-Xmx128m"
	mskReady    = "/tmp/kind-aws-ready"
	mskVolUsers = "users"
	// mskGroup is the apache/kafka image's group (it runs as 1000:1000, not
	// root). A volume from a real provisioner (EBS) is root's and 0755, and
	// only fsGroup makes it writable; local-path's are 0777 either way.
	mskGroup = int64(1000)
	// keystoreCreate asks cert-manager for a keystore in the Secret.
	keystoreCreate = "create"
)

// msk runs each MSK cluster's brokers; coredns.go makes their names resolve
// to them in the cluster. A cluster with IAM access control gets localiam
// (mskiam.go), with keys (a services instance's) or sessionKey (a kind-aws
// cluster's) for the principals it verifies.
func msk(
	ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File, keys iamKeys, sessionKey string,
) error {
	if err := applyPrivateCAs(ctx, w, c, in, f); err != nil {
		return err
	}
	for _, m := range f.AllMSK() {
		sts, err := c.CS.AppsV1().StatefulSets(in.Namespace).Get(ctx, m.Name(), metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			sts = nil
		case err != nil:
			return err
		default:
			if err := m.Grow(installedMSK(sts)); err != nil {
				return err
			}
		}
		if err := applyMSK(ctx, w, c, in, f, m, keys, sessionKey); err != nil {
			return err
		}
		if mskNeedsRestart(sts) {
			if err := restartMSK(ctx, w, c, in, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// applyMSK applies the users Secret first: its resourceVersion, which
// changes only when its content does, rolls the brokers (hashing the
// passwords into an annotation would publish a fast hash of them).
func applyMSK(
	ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File, m config.MSK,
	keys iamKeys, sessionKey string,
) error {
	passwords, err := mskPasswords(ctx, c, in, m)
	if err != nil {
		return err
	}
	secret := mskSecret(in, m, passwords)
	if err := c.Apply(ctx, w, secret); err != nil {
		return err
	}
	got, err := c.CS.CoreV1().Secrets(in.Namespace).Get(ctx, secret.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	objs := mskObjects(in, m, got.ResourceVersion)
	if m.IAMListener() {
		secrets, err := mskIAMSecrets(in, f, m, keys, sessionKey)
		if err != nil {
			return err
		}
		withMSKIAM(in, f, m, sessionKey, objs)
		// The Secrets first: a new pod mounts them.
		objs = append(secrets, objs...)
	}
	if m.MutualTLS() {
		cas, err := mskClientCAs(ctx, c, in, m)
		if err != nil {
			return err
		}
		withMSKMutualTLS(cas, objs)
		objs = append([]runtimeObject{cas}, objs...)
	}
	return c.Apply(ctx, w, objs...)
}

// mskSecret is a cluster's SCRAM users file.
func mskSecret(in Instance, m config.MSK, passwords map[string]string) *corev1.Secret {
	lbl := labels(componentMSK)
	lbl[mskCluster] = m.Name()
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: m.Name(), Namespace: in.Namespace, Labels: lbl},
		StringData: map[string]string{
			mskVolUsers: mskUsers(m), mskBrokerPWKey: passwords[mskBrokerPWKey], mskIAMPWKey: passwords[mskIAMPWKey],
		},
	}
}

// mskObjects are a cluster's ConfigMap (the broker properties and
// entrypoint), Certificate (with a TLS listener), Services (a headless one
// for the brokers to find each other, and one per broker for its AWS name)
// and StatefulSet (a pod per broker). usersVersion is the users Secret's
// resourceVersion.
func mskObjects(in Instance, m config.MSK, usersVersion string) []runtimeObject {
	n := m.Name()
	lbl := labels(componentMSK)
	lbl[mskCluster] = n
	var objs []runtimeObject
	if m.UsesTLS() {
		objs = append(objs, mskCertificate(in, m))
	}
	objs = append(objs,
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
			Data: map[string]string{
				"voter.properties":  mskProperties(in, m, true),
				"broker.properties": mskProperties(in, m, false),
				"start.sh":          mskStart,
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				ClusterIP: corev1.ClusterIPNone,
				// The controllers must find each other before any is ready.
				PublishNotReadyAddresses: true,
				Selector:                 map[string]string{mskCluster: n},
				Ports: []corev1.ServicePort{
					{Name: "internal", Port: mskPortInternal},
					{Name: "controller", Port: mskPortController},
				},
			},
		},
	)
	for i := range m.Brokers {
		objs = append(objs, mskBrokerService(in, m, i, lbl))
	}
	if m.ServerlessBootstrap() != "" {
		objs = append(objs, mskBootstrapService(in, m, lbl))
	}
	return append(objs, mskStatefulSet(in, m, lbl, usersVersion))
}

// mskListener is a client listener: its Kafka name and security protocol,
// on MSK's port for it.
type mskListener struct {
	name, protocol string
	port           int32
}

// mskClientPorts are the client listeners MSK opens for m.
func mskClientPorts(m config.MSK) []mskListener {
	var ls []mskListener
	if m.PlaintextListener() {
		ls = append(ls, mskListener{"CLIENT", "PLAINTEXT", config.MSKPortPlaintext})
	}
	if m.TLSListener() {
		ls = append(ls, mskListener{"CLIENT_SECURE", "SSL", config.MSKPortTLS})
	}
	if m.ScramListener() {
		ls = append(ls, mskListener{"CLIENT_SASL_SCRAM", "SASL_SSL", config.MSKPortSCRAM})
	}
	return ls
}

func mskBrokerService(in Instance, m config.MSK, i int, lbl map[string]string) *corev1.Service {
	ls := mskClientPorts(m)
	ports := make([]corev1.ServicePort, 0, len(ls))
	for _, l := range ls {
		ports = append(ports, corev1.ServicePort{
			Name: fmt.Sprint("tcp-", l.port), Port: l.port, TargetPort: intstr.FromInt32(l.port),
		})
	}
	if m.IAMListener() {
		ports = append(ports, corev1.ServicePort{
			Name: fmt.Sprint("tcp-", config.MSKPortIAM), Port: config.MSKPortIAM,
			TargetPort: intstr.FromInt32(config.MSKPortIAM),
		})
	}
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: m.BrokerServiceName(i), Namespace: in.Namespace, Labels: lbl},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"statefulset.kubernetes.io/pod-name": fmt.Sprintf("%s-%d", m.Name(), i)},
			Ports:    ports,
		},
	}
}

// mskProperties is a broker's server.properties, with @ID@, @HOST@ and
// @POD@ and @RACK@ for the entrypoint to fill in: the stand-in's listeners and KRaft
// quorum, then MSK's default configuration, then configurationInfo's, which
// wins (the last of a repeated key does).
func mskProperties(in Instance, m config.MSK, voter bool) string {
	n := m.Name()
	internal := func(pod string) string { return pod + "." + in.host(n) }
	voters := make([]string, m.Voters())
	for i := range voters {
		voters[i] = fmt.Sprintf("%d@%s:%d", i+1, internal(fmt.Sprintf("%s-%d", n, i)), mskPortController)
	}
	ls := mskClientPorts(m)
	protos := make([]string, 0, 2+len(ls))
	protos = append(protos, "INTERNAL:"+mskSASLPlaintext, "CONTROLLER:"+mskSASLPlaintext)
	listeners := make([]string, 0, 2+len(ls))
	listeners = append(listeners, fmt.Sprintf("INTERNAL://:%d", mskPortInternal))
	advertised := make([]string, 0, 1+len(ls))
	advertised = append(advertised, fmt.Sprintf("INTERNAL://%s:%d", internal("@POD@"), mskPortInternal))
	roles := "broker"
	if voter {
		roles = "broker,controller"
		listeners = append(listeners, fmt.Sprintf("CONTROLLER://:%d", mskPortController))
	}
	for _, l := range ls {
		protos = append(protos, l.name+":"+l.protocol)
		listeners = append(listeners, fmt.Sprintf("%s://:%d", l.name, l.port))
		advertised = append(advertised, fmt.Sprintf("%s://@HOST@:%d", l.name, l.port))
	}
	if m.IAMListener() {
		// Behind localiam's proxy (mskiam.go): on loopback only, advertising
		// the broker's AWS name on the proxy's port.
		protos = append(protos, mskIAMListener+":"+mskSASLPlaintext)
		listeners = append(listeners, fmt.Sprintf("%s://127.0.0.1:%d", mskIAMListener, mskPortIAMBackend))
		advertised = append(advertised, fmt.Sprintf("%s://@HOST@:%d", mskIAMListener, config.MSKPortIAM))
	}
	lines := []string{
		"# kind-aws: the MSK stand-in for " + m.ClusterName,
		"node.id=@ID@",
		"broker.rack=@RACK@",
		"process.roles=" + roles,
		"controller.quorum.voters=" + strings.Join(voters, ","),
		"controller.listener.names=CONTROLLER",
		"inter.broker.listener.name=INTERNAL",
		"listener.security.protocol.map=" + strings.Join(protos, ","),
		"listeners=" + strings.Join(listeners, ","),
		"advertised.listeners=" + strings.Join(advertised, ","),
		"log.dirs=" + mskDataDir + "/logs",
	}
	lines = append(lines, mskAuthProperties(m)...)
	if m.UsesTLS() {
		lines = append(lines,
			"ssl.keystore.type=PKCS12",
			"ssl.keystore.location="+mskTLSDir+"/keystore.p12",
			"ssl.keystore.password="+mskKeystorePassword,
			"ssl.client.auth=none",
		)
		lines = append(lines, mskMutualTLSProperties(m)...)
	}
	if m.ScramListener() {
		// MSK's SASL/SCRAM is SCRAM-SHA-512.
		lines = append(lines,
			"sasl.enabled.mechanisms=SCRAM-SHA-512",
			"listener.name.client_sasl_scram.scram-sha-512.sasl.jaas.config="+
				"org.apache.kafka.common.security.scram.ScramLoginModule required;",
		)
	}
	lines = append(lines, mskDefaults(m)...)
	for _, kv := range m.ServerProperties() {
		lines = append(lines, kv[0]+"="+kv[1])
	}
	return strings.Join(lines, "\n") + "\n"
}

// mskDefaults is MSK's default configuration, which depends on the number of
// Availability Zones; the internal topics follow the default replication
// factor, so a two-broker cluster can hold them:
// https://docs.aws.amazon.com/msk/latest/developerguide/msk-default-configuration.html
func mskDefaults(m config.MSK) []string {
	rf, isr := 3, 2
	if m.Zones() == 2 {
		rf, isr = 2, 1
	}
	return []string{
		"# MSK's default configuration",
		"auto.create.topics.enable=false",
		"auto.leader.rebalance.enable=true",
		fmt.Sprintf("default.replication.factor=%d", rf),
		fmt.Sprintf("min.insync.replicas=%d", isr),
		"num.partitions=1",
		"unclean.leader.election.enable=true",
		"allow.everyone.if.no.acl.found=true",
		fmt.Sprintf("offsets.topic.replication.factor=%d", rf),
		fmt.Sprintf("transaction.state.log.replication.factor=%d", rf),
		fmt.Sprintf("transaction.state.log.min.isr=%d", isr),
		"# configurationInfo",
	}
}

// mskUsers is the SCRAM users file the entrypoint reads: "username
// password" per line (Validate keeps whitespace out of both).
func mskUsers(m config.MSK) string {
	var b strings.Builder
	for _, s := range m.ScramSecrets {
		b.WriteString(s.Username + " " + s.Password + "\n")
	}
	return b.String()
}

func mskStatefulSet(in Instance, m config.MSK, lbl map[string]string, usersVersion string) *appsv1.StatefulSet {
	n := m.Name()
	sel := map[string]string{mskCluster: n}
	replicas := int32(len(m.Brokers))
	// The users and properties reach the brokers through files read once, at
	// start, so a change rolls the pods only through these annotations.
	sum := sha256.Sum256([]byte(mskProperties(in, m, true) + mskProperties(in, m, false) + mskStart))
	mode := int32(0o555)
	group, onMismatch := mskGroup, corev1.FSGroupChangeOnRootMismatch
	c := corev1.Container{
		Name:    "kafka",
		Image:   in.image(m.Image()),
		Command: []string{"bash", mskConfDir + "/start.sh"},
		Env: []corev1.EnvVar{
			{Name: "MSK_BROKERS", Value: strings.Join(m.Brokers, ",")},
			{Name: "MSK_VOTERS", Value: fmt.Sprint(m.Voters())},
			{Name: "MSK_RACKS", Value: strings.Join(m.Racks(), ",")},
			{Name: "MSK_CLUSTER_ID", Value: m.KafkaClusterID()},
			{Name: "MSK_HEAP", Value: mskHeap},
			{Name: "MSK_TOOL_HEAP", Value: mskToolHeap},
			{Name: "MSK_INTERNAL_PORT", Value: fmt.Sprint(mskPortInternal)},
			{Name: mskEnvAdminCfg, Value: mskAdminConfig},
		},
		Ports: mskContainerPorts(m),
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"test", "-f", mskReady}}},
			PeriodSeconds: 2,
		},
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("512Mi"),
			corev1.ResourceCPU:    resource.MustParse("100m"),
		}},
		VolumeMounts: []corev1.VolumeMount{
			{Name: volData, MountPath: mskDataDir},
			{Name: "conf", MountPath: mskConfDir, ReadOnly: true},
			{Name: mskVolUsers, MountPath: mskUserDir, ReadOnly: true},
		},
	}
	vols := []corev1.Volume{
		{Name: "conf", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: n}, DefaultMode: &mode,
		}}},
		{Name: mskVolUsers, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: n}}},
	}
	if m.UsesTLS() {
		ro := int32(0o444)
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: cacheVolTLS, MountPath: mskTLSDir, ReadOnly: true})
		vols = append(
			vols,
			corev1.Volume{Name: cacheVolTLS, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: mskTLSSecret(m), DefaultMode: &ro,
			}}},
		)
	}
	podLbl := map[string]string{}
	for k, v := range lbl {
		podLbl[k] = v
	}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		Spec: appsv1.StatefulSetSpec{
			Replicas:    &replicas,
			ServiceName: n,
			// All at once: a KRaft quorum of two or three cannot elect a
			// leader while the first broker waits alone to be ready.
			PodManagementPolicy: appsv1.ParallelPodManagement,
			Selector:            &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLbl,
					Annotations: map[string]string{
						"kind-aws/config-sha256": hex.EncodeToString(sum[:]),
						"kind-aws/users-version": usersVersion,
					},
				},
				Spec: corev1.PodSpec{
					Containers:      []corev1.Container{c},
					Volumes:         vols,
					SecurityContext: &corev1.PodSecurityContext{FSGroup: &group, FSGroupChangePolicy: &onMismatch},
				},
			},
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{in.dataClaim("1Gi", lbl)},
		},
	}
	in.pods(&sts.Spec.Template.Spec)
	return sts
}

func mskContainerPorts(m config.MSK) []corev1.ContainerPort {
	ls := mskClientPorts(m)
	ps := make([]corev1.ContainerPort, 0, 2+len(ls))
	ps = append(ps,
		corev1.ContainerPort{Name: "internal", ContainerPort: mskPortInternal},
		corev1.ContainerPort{Name: "controller", ContainerPort: mskPortController},
	)
	for _, l := range ls {
		ps = append(ps, corev1.ContainerPort{Name: fmt.Sprint("tcp-", l.port), ContainerPort: l.port})
	}
	return ps
}

func mskTLSSecret(m config.MSK) string { return m.Name() + "-tls" }

// mskCertificate is the certificate the brokers' TLS listeners serve, from
// the kind-aws CA, for the brokers' domain (as AWS's wildcard certificate
// is) and each broker name, as a PKCS#12 keystore Kafka reads at start.
func mskCertificate(in Instance, m config.MSK) *unstructured.Unstructured {
	_, domain, _ := strings.Cut(m.Brokers[0], ".")
	hosts := mskHosts(m)
	names := make([]any, 0, 1+len(hosts))
	names = append(names, "*."+domain)
	for _, b := range hosts {
		names = append(names, b)
	}
	return caCertificate(in, componentMSK, m.Name(), mskTLSSecret(m), names, map[string]any{
		"keystores": map[string]any{"pkcs12": map[string]any{
			keystoreCreate: true, "password": mskKeystorePassword, "profile": "Modern2023",
		}},
	})
}

// installedMSK is an installed cluster's brokers, KRaft voters and
// Availability Zones. A cluster installed before the zones were recorded
// counted them from its brokers, as config.MSK.Zones does without subnets.
func installedMSK(sts *appsv1.StatefulSet) (brokers, voters, zones int) {
	if sts.Spec.Replicas != nil {
		brokers = int(*sts.Spec.Replicas)
	}
	voters, zones = min(brokers, 3), 2
	if brokers%3 == 0 {
		zones = 3
	}
	for _, c := range sts.Spec.Template.Spec.Containers {
		for _, e := range c.Env {
			switch e.Name {
			case "MSK_VOTERS":
				if v, err := strconv.Atoi(e.Value); err == nil && v > 0 {
					voters = v
				}
			case "MSK_RACKS":
				zones = len(strings.Split(e.Value, ","))
			}
		}
	}
	return brokers, voters, zones
}
