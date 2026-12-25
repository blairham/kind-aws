// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// opAdd is JSON Patch's add, which also replaces a member that exists.
const opAdd = "add"

// patchOp is one JSON Patch operation.
type patchOp struct {
	Value any    `json:"value"`
	Op    string `json:"op"`
	Path  string `json:"path"`
}

// tokenExpiry is the projected token's lifetime, as EKS sets it.
const tokenExpiry = int64(86400)

// Webhook mutates pods whose service account has an association. Anything in
// the cluster can call it, so it logs what a request says quoted (%q), which
// keeps a line break in it from forging a log entry.
type Webhook struct {
	Log    *log.Logger
	Config ConfigSource
	// TrustImage and CAs give a pod labeled TrustLabel kind-aws's CAs
	// (trust.go); unset, no pod gets them.
	TrustImage string
	CAs        CASource
}

// ServeHTTP handles an AdmissionReview.
func (h *Webhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var review admissionv1.AdmissionReview
	if jerr := json.Unmarshal(body, &review); jerr != nil || review.Request == nil {
		http.Error(w, "not an AdmissionReview", http.StatusBadRequest)
		return
	}
	resp := &admissionv1.AdmissionResponse{UID: review.Request.UID, Allowed: true}
	patch, err := h.mutate(r.Context(), review.Request)
	switch {
	case err != nil:
		// Fail closed: a pod the webhook could not decide on may be one with
		// an association, and admitting it unchanged would start it without
		// its identity, failing later and far from the cause. Its controller
		// retries, so it starts once the webhook can answer.
		h.Log.Printf("pod in %q: %q (refused)", review.Request.Namespace, err.Error())
		resp.Allowed = false
		resp.Result = &metav1.Status{
			Status:  metav1.StatusFailure,
			Code:    http.StatusInternalServerError,
			Reason:  metav1.StatusReasonInternalError,
			Message: "kind-aws pod identity could not decide whether this pod has an association: " + err.Error(),
		}
	case patch != nil:
		pt := admissionv1.PatchTypeJSONPatch
		resp.Patch, resp.PatchType = patch, &pt
	}
	review.Response = resp
	review.Request = nil
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(review); err != nil {
		h.Log.Printf("writing the response: %v", err)
	}
}

func (h *Webhook) mutate(ctx context.Context, req *admissionv1.AdmissionRequest) ([]byte, error) {
	var pod corev1.Pod
	if err := json.Unmarshal(req.Object.Raw, &pod); err != nil {
		return nil, err
	}
	cfg, err := h.Config(ctx)
	if err != nil {
		return nil, err
	}
	ns := pod.Namespace
	if ns == "" {
		ns = req.Namespace
	}
	sa := pod.Spec.ServiceAccountName
	if sa == "" {
		sa = "default"
	}
	changed := false
	if a, ok := cfg.Find(ns, sa); ok && Inject(&pod, cfg, a) {
		changed = true
		h.Log.Printf("pod %q/%q (service account %q): role %s", ns, podName(&pod), sa, a.RoleARN)
	}
	if WantsTrust(&pod) && h.TrustImage != "" && h.CAs != nil {
		cas, err := h.CAs(ctx, ns)
		if err != nil {
			return nil, err
		}
		if len(cas) > 0 && InjectTrust(&pod, h.TrustImage, cas) {
			changed = true
			h.Log.Printf("pod %q/%q: kind-aws's CAs", ns, podName(&pod))
		}
	}
	if !changed {
		return nil, nil
	}
	return json.Marshal([]patchOp{
		{Op: opAdd, Path: "/spec/volumes", Value: pod.Spec.Volumes},
		{Op: opAdd, Path: "/spec/containers", Value: pod.Spec.Containers},
		{Op: opAdd, Path: "/spec/initContainers", Value: nonNil(pod.Spec.InitContainers)},
	})
}

func nonNil(cs []corev1.Container) []corev1.Container {
	if cs == nil {
		return []corev1.Container{}
	}
	return cs
}

func podName(p *corev1.Pod) string {
	if p.Name != "" {
		return p.Name
	}
	return p.GenerateName + "*"
}

// Inject adds EKS Pod Identity's environment and token volume to a pod, the
// way EKS's webhook does, plus the endpoints of the S3 and STS stand-ins. It reports
// false when the pod already has them. a is the pod's association, whose own
// S3 endpoint, when it has one, replaces the cluster's.
func Inject(pod *corev1.Pod, cfg *Config, a *Association) bool {
	for _, v := range pod.Spec.Volumes {
		if v.Name == TokenVolume {
			return false
		}
	}
	exp := tokenExpiry
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
		Name: TokenVolume,
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
				Audience: Audience, ExpirationSeconds: &exp, Path: TokenFile,
			}}},
		}},
	})
	env := []corev1.EnvVar{
		{Name: "AWS_STS_REGIONAL_ENDPOINTS", Value: "regional"},
		{Name: "AWS_DEFAULT_REGION", Value: cfg.Region},
		{Name: "AWS_REGION", Value: cfg.Region},
		{Name: "AWS_CONTAINER_CREDENTIALS_FULL_URI", Value: CredentialsURI},
		{Name: "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", Value: TokenDir + "/" + TokenFile},
	}
	s3 := cfg.S3Endpoint
	if a != nil && a.S3Endpoint != "" {
		s3 = a.S3Endpoint
	}
	if s3 != "" {
		env = append(env, corev1.EnvVar{Name: "AWS_ENDPOINT_URL_S3", Value: s3})
	}
	// The STS stand-in: without it, aws sts get-caller-identity sends these
	// keys to real STS. Every current SDK and the AWS CLI read it.
	sts := cfg.STSEndpoint
	if a != nil && a.STSEndpoint != "" {
		sts = a.STSEndpoint
	}
	if sts != "" {
		env = append(env, corev1.EnvVar{Name: "AWS_ENDPOINT_URL_STS", Value: sts})
	}
	mount := corev1.VolumeMount{Name: TokenVolume, MountPath: TokenDir, ReadOnly: true}
	for _, cs := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for i := range cs {
			cs[i].Env = mergeEnv(cs[i].Env, env)
			cs[i].VolumeMounts = append(cs[i].VolumeMounts, mount)
		}
	}
	return true
}

// mergeEnv adds each variable the container does not set itself.
func mergeEnv(have, add []corev1.EnvVar) []corev1.EnvVar {
	set := map[string]bool{}
	for _, e := range have {
		set[e.Name] = true
	}
	for _, e := range add {
		if !set[e.Name] {
			have = append(have, e)
		}
	}
	return have
}
