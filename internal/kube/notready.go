// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"context"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// kindPod is the kind events name a pod by.
const kindPod = "Pod"

// logLines is how many lines of a crashed container's log NotReady quotes.
const logLines = 5

// NotReady says why each pod in ns that selector matches is not Ready: a
// container's waiting reason, with the last lines of its log when it has
// crashed, else the pod's latest warning (a Pending pod: no node with room, a
// volume that will not bind), else its phase; and each controller's
// FailedCreate warning since since (an admission refusal means no pod at
// all). Empty when every pod is ready. A failed list is reported in place of
// what it would have found: this explains another error and never replaces it.
func (c *Client) NotReady(ctx context.Context, ns, selector string, since time.Time) []string {
	pods, err := c.CS.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return []string{"listing pods: " + err.Error()}
	}
	var evs []corev1.Event
	if l, err := c.CS.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"}); err == nil {
		evs = l.Items
	}
	var why []string
	for i := range pods.Items {
		p := &pods.Items[i]
		if podReady(p) {
			continue
		}
		switch r := c.waiting(ctx, p); {
		case r != "":
			why = append(why, "pod "+p.Name+": "+r)
		case latestWarning(evs, kindPod, p.Name, time.Time{}) != "":
			why = append(why, "pod "+p.Name+": "+latestWarning(evs, kindPod, p.Name, time.Time{}))
		default:
			why = append(why, "pod "+p.Name+": "+string(p.Status.Phase))
		}
	}
	seen := map[string]bool{}
	for i := range evs {
		ev := &evs[i]
		o := ev.InvolvedObject
		if ev.Reason != "FailedCreate" || o.Kind == kindPod || seen[o.Kind+"/"+o.Name] || eventTime(ev).Before(since) {
			continue
		}
		seen[o.Kind+"/"+o.Name] = true
		why = append(why, strings.ToLower(o.Kind)+" "+o.Name+": "+latestWarning(evs, o.Kind, o.Name, since))
	}
	sort.Strings(why)
	return why
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// waiting is the first container's reason to wait that is not just starting,
// with, once it has crashed, its last exit and the end of that run's log.
func (c *Client) waiting(ctx context.Context, p *corev1.Pod) string {
	for _, s := range append(p.Status.InitContainerStatuses, p.Status.ContainerStatuses...) {
		w := s.State.Waiting
		if w == nil || w.Reason == "ContainerCreating" || w.Reason == "PodInitializing" {
			continue
		}
		r := "container " + s.Name + " " + w.Reason
		if w.Message != "" {
			r += ": " + clip(w.Message)
		}
		if t := s.LastTerminationState.Terminated; t != nil {
			r += "; it exited " + strconv.Itoa(int(t.ExitCode))
			if log := c.lastLog(ctx, p, s.Name); log != "" {
				r += ", its log ending: " + log
			}
		}
		return r
	}
	return ""
}

// lastLog is the last lines of a container's previous run, on one line.
func (c *Client) lastLog(ctx context.Context, p *corev1.Pod, container string) string {
	n := int64(logLines)
	rc, err := c.CS.CoreV1().Pods(p.Namespace).GetLogs(p.Name, &corev1.PodLogOptions{
		Container: container, Previous: true, TailLines: &n,
	}).Stream(ctx)
	if err != nil {
		return ""
	}
	defer func() { _ = rc.Close() }() //nolint:errcheck // a read-only stream
	b, err := io.ReadAll(io.LimitReader(rc, 4096))
	if err != nil {
		return ""
	}
	return clip(strings.Join(strings.Fields(strings.ReplaceAll(string(b), "\n", " | ")), " "))
}

// latestWarning is the newest warning about kind/name since since.
func latestWarning(evs []corev1.Event, kind, name string, since time.Time) string {
	var latest *corev1.Event
	for i := range evs {
		ev := &evs[i]
		if ev.InvolvedObject.Kind != kind || ev.InvolvedObject.Name != name || eventTime(ev).Before(since) {
			continue
		}
		if latest == nil || eventTime(ev).After(eventTime(latest)) {
			latest = ev
		}
	}
	if latest == nil {
		return ""
	}
	return latest.Reason + ": " + clip(latest.Message)
}

// eventTime is when ev was last seen.
func eventTime(ev *corev1.Event) time.Time {
	switch {
	case ev.Series != nil && !ev.Series.LastObservedTime.IsZero():
		return ev.Series.LastObservedTime.Time
	case !ev.LastTimestamp.IsZero():
		return ev.LastTimestamp.Time
	case !ev.EventTime.IsZero():
		return ev.EventTime.Time
	}
	return ev.CreationTimestamp.Time
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return s[:400] + "..."
	}
	return s
}
