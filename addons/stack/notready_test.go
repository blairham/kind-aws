// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// An install whose stand-in crashloops fails naming the pod, its reason and
// its last exit, and quoting its log; a Pending one says why from its latest
// warning; a refused create is named; a ready pod and a pod that is not
// kind-aws's are not.
func TestAStandInThatNeverGetsReadySaysWhy(t *testing.T) {
	const ns = "svc"
	f := &config.File{MSK: []config.MSK{testMSK()}}
	m := f.MSK[0]
	one := int32(1)
	kindAWS := labels(componentMSK)
	pod := func(name string, lbl map[string]string, st corev1.PodStatus) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: lbl}, Status: st}
	}
	now := metav1.NewTime(time.Now().Add(time.Minute))
	warn := func(name, kind, obj, reason, msg string) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: ns},
			InvolvedObject: corev1.ObjectReference{Kind: kind, Name: obj, Namespace: ns},
			Type:           corev1.EventTypeWarning, Reason: reason, Message: msg, LastTimestamp: now,
		}
	}
	cs := fake.NewClientset(
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: m.Name(), Namespace: ns},
			Spec:       appsv1.StatefulSetSpec{Replicas: &one},
		},
		pod("msk-0", kindAWS, corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name:                 "kafka",
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}},
		}}}),
		pod("msk-1", kindAWS, corev1.PodStatus{Phase: corev1.PodPending}),
		pod("ready", kindAWS, corev1.PodStatus{Conditions: []corev1.PodCondition{{
			Type: corev1.PodReady, Status: corev1.ConditionTrue,
		}}}),
		pod("theirs", map[string]string{"app": "theirs"}, corev1.PodStatus{Phase: corev1.PodPending}),
		warn("e1", "Pod", "msk-1", "FailedScheduling", "0/3 nodes are available: 3 Insufficient memory."),
		warn("e2", "StatefulSet", "msk-other", "FailedCreate",
			`create Pod msk-other-0 in StatefulSet msk-other failed error: pods "msk-other-0" is forbidden`),
	)
	err := waitServices(t.Context(), &kube.Client{CS: cs}, Instance{Namespace: ns}, f, 100*time.Millisecond)
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{
		"waiting for statefulset svc/" + m.Name(),
		"pod msk-0: container kafka CrashLoopBackOff; it exited 1, its log ending: fake logs",
		"pod msk-1: FailedScheduling: 0/3 nodes are available: 3 Insufficient memory.",
		`statefulset msk-other: FailedCreate: create Pod msk-other-0 in StatefulSet msk-other failed error: pods "msk-other-0" is forbidden`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q:\n%v", want, err)
		}
	}
	for _, not := range []string{"pod ready", "theirs"} {
		if strings.Contains(err.Error(), not) {
			t.Errorf("the error names %q:\n%v", not, err)
		}
	}
}
