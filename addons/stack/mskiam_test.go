// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/kindstack-io/kind-aws/addons/config"
)

const kafkaARNPrefix = "arn:aws:kafka:us-east-1:111122223333:"

func mskIAMTestFile() (*config.File, config.MSK) {
	m := testMSK()
	m.ClientAuthentication = &config.MSKClientAuthentication{Sasl: &config.MSKSasl{IAM: true}}
	m.ScramSecrets = nil
	f := &config.File{
		Region: "us-east-1", MSK: []config.MSK{m},
		PodIdentity: []config.Association{
			{
				Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::111122223333:role/api",
				MSK: &config.MSKAccess{Statements: []config.MSKStatement{
					{Actions: []string{"kafka-cluster:Connect"}, Resources: []string{kafkaARNPrefix + "cluster/orders/*"}},
					{
						Actions:   []string{"kafka-cluster:ReadData", "kafka-cluster:WriteData"},
						Resources: []string{kafkaARNPrefix + "topic/orders/*/events"},
					},
				}},
			},
			{Namespace: "app", ServiceAccount: "s3-only", RoleARN: "arn:aws:iam::111122223333:role/s3"},
		},
	}
	return f, m
}

func mskIAMStatefulSet(t *testing.T, f *config.File, m config.MSK) *appsv1.StatefulSet {
	t.Helper()
	objs := mskObjects(DefaultInstance(), m, "1")
	withMSKIAM(DefaultInstance(), f, m, testSessionKey, objs)
	for _, o := range objs {
		if s, ok := o.(*appsv1.StatefulSet); ok {
			return s
		}
	}
	t.Fatal("no StatefulSet")
	return nil
}

// The broker listens for IAM on loopback only, advertising its AWS name on
// 9098, where localiam's proxy listens, serving the cluster's certificate
// and naming every broker; each broker's Service has 9098.
func TestAnIAMClusterIsFrontedByLocalIAM(t *testing.T) {
	t.Parallel()
	f, m := mskIAMTestFile()
	p := props(mskProperties(DefaultInstance(), m, true))
	if !strings.Contains(p["listeners"], "CLIENT_IAM://127.0.0.1:19098") ||
		!strings.Contains(p["advertised.listeners"], "CLIENT_IAM://@HOST@:9098") ||
		!strings.Contains(p["listener.security.protocol.map"], "CLIENT_IAM:SASL_PLAINTEXT") {
		t.Errorf("properties: listeners %q advertised %q", p["listeners"], p["advertised.listeners"])
	}
	if strings.Contains(p["listeners"], "://:9098") {
		t.Error("the broker listens on 9098 itself")
	}
	sts := mskIAMStatefulSet(t, f, m)
	pod := sts.Spec.Template.Spec
	var proxy *corev1.Container
	for i := range pod.Containers {
		if pod.Containers[i].Name == localiamProxyName {
			proxy = &pod.Containers[i]
		}
	}
	if proxy == nil || len(pod.Containers) != 3 {
		t.Fatalf("containers: %d", len(pod.Containers))
	}
	args := strings.Join(proxy.Args, " ")
	for _, want := range []string{
		"-kafka-listen=:9098", "-kafka-backend=127.0.0.1:19098",
		"-kafka-host=" + strings.Join(m.Brokers, ","), "-kafka-tls-cert=/tls/tls.crt",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("proxy args lack %q: %s", want, args)
		}
	}
	svc := mskBrokerService(DefaultInstance(), m, 1, map[string]string{})
	if !slices.ContainsFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool { return p.Port == 9098 }) {
		t.Errorf("broker Service ports %v lack 9098", svc.Spec.Ports)
	}
}

// The association's statements are its localiam msk: spec; one with no
// grant here is refused.
func TestMSKGrantsAreLocalIAMSpecs(t *testing.T) {
	t.Parallel()
	f, m := mskIAMTestFile()
	objs, err := mskIAMSecrets(DefaultInstance(), f, m, nil, testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	specs := objs[1].(*corev1.Secret).Data //nolint:forcetypeassert // mskIAMSecrets' order
	var api, other struct {
		PodIdentity struct {
			Permissions map[string]any `json:"permissions"`
		} `json:"podIdentity"`
	}
	if err := json.Unmarshal(specs["app.api.yaml"], &api); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(specs["app.s3-only.yaml"], &other); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"cluster": true, "readTopics": []any{"events"}, "writeTopics": []any{"events"},
	}
	if got := api.PodIdentity.Permissions["msk"]; !reflect.DeepEqual(got, want) {
		t.Errorf("app.api msk: %v, want %v", got, want)
	}
	if got := other.PodIdentity.Permissions; got["msk"] != nil || got["elastiCache"] != false {
		t.Errorf("app.s3-only: %v", got)
	}
}

// A grant change changes only the Secrets, never the pod template.
func TestAnMSKGrantChangeRestartsNothing(t *testing.T) {
	t.Parallel()
	f, m := mskIAMTestFile()
	before := mskIAMStatefulSet(t, f, m)
	f.PodIdentity = f.PodIdentity[:1]
	f.PodIdentity[0].MSK.Statements = f.PodIdentity[0].MSK.Statements[:1]
	after := mskIAMStatefulSet(t, f, m)
	if !reflect.DeepEqual(before.Spec.Template, after.Spec.Template) {
		t.Error("the pod template changed with the grants")
	}
}

func TestAnIAMClustersLocalIAMIsWaitedFor(t *testing.T) {
	t.Parallel()
	f, m := mskIAMTestFile()
	if !slices.ContainsFunc(localiamHolders(f), func(h localiamHolder) bool {
		_, ok := h.secrets[mskLocaliamName(m)+"-specs"]
		return ok && strings.Contains(h.selector, m.Name())
	}) {
		t.Error("the cluster's localiam is not a holder")
	}
}
