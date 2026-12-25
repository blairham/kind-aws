// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

// S3 in a services instance. There is no Pod Identity to issue sessions and
// inject an endpoint, so it works as the instance's RDS IAM and STS do: a pod
// is given the association's static keys (IAMKeysSecret) and the explicit
// endpoint, AWS_ENDPOINT_URL_S3. The real S3 names are not rewritten: clients
// dial them over TLS, and pods do not trust the instance's CA.

// s3Actions are the SeaweedFS actions an association's grants allow, each on
// one bucket: read gets and lists, write also puts and deletes, as
// podidentity.SessionPolicy has it on a kind-aws cluster. Never nil: an
// identity without grants is known and refused, not unknown.
func s3Actions(grants *config.S3Access) []string {
	actions := []string{}
	if grants == nil {
		return actions
	}
	for _, b := range slices.Concat(grants.Read, grants.Write) {
		actions = append(actions, "Read:"+b, "List:"+b)
	}
	for _, b := range grants.Write {
		actions = append(actions, "Write:"+b)
	}
	slices.Sort(actions)
	return slices.Compact(actions)
}

// instanceIdentities is a services instance's SeaweedFS identity config: its
// admin, and every association's static keys with its grants.
func instanceIdentities(f *config.File, admin podidentity.Keys, keys iamKeys) ([]byte, error) {
	ids := []seaweedIdentity{adminIdentity(admin)}
	for _, a := range f.PodIdentity {
		if k, ok := keys[a.Key()]; ok {
			ids = append(ids, newIdentity(serviceName(a), k, s3Actions(a.S3)))
		}
	}
	return json.MarshalIndent(seaweedIdentities{ids}, "", "  ")
}

// instanceS3 runs a services instance's S3 stand-in, keeping the admin's keys
// an earlier install made.
func instanceS3(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File, keys iamKeys) error {
	if f.S3 == nil {
		return nil
	}
	admin, found, err := instanceS3Admin(ctx, c, in.Namespace)
	if err != nil {
		return err
	}
	if !found {
		admin = *newS3Admin()
	}
	ids, err := instanceIdentities(f, admin, keys)
	if err != nil {
		return err
	}
	var iam []byte
	if in.SessionKey != "" {
		if iam, err = s3IAMConfig(&podidentity.Config{SessionKey: in.SessionKey}); err != nil {
			return err
		}
	}
	return c.Apply(ctx, w, seaweedObjects(in, f.S3, ids, iam)...)
}

// instanceS3Admin is the admin's keys in an instance's S3 config, and
// whether it has one.
func instanceS3Admin(ctx context.Context, c *kube.Client, ns string) (admin podidentity.Keys, found bool, err error) {
	s, err := c.CS.CoreV1().Secrets(ns).Get(ctx, s3ConfigSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return admin, false, nil
	}
	if err != nil {
		return admin, false, err
	}
	var ids seaweedIdentities
	if err := json.Unmarshal(s.Data[s3IdentitiesFile], &ids); err != nil {
		return admin, false, fmt.Errorf("the %s/%s Secret's %s: %w", ns, s3ConfigSecret, s3IdentitiesFile, err)
	}
	for _, id := range ids.Identities {
		if id.Name == s3AdminName && len(id.Credentials) > 0 {
			return podidentity.Keys{
				AccessKeyID: id.Credentials[0]["accessKey"], SecretAccessKey: id.Credentials[0]["secretKey"],
			}, true, nil
		}
	}
	return admin, false, fmt.Errorf("the %s/%s Secret has no %s identity", ns, s3ConfigSecret, s3AdminName)
}

// createBuckets creates the instance's buckets with SeaweedFS's own shell,
// run in its pod, so nothing on this machine needs an S3 client or a port
// forward to it. The shell's exit status does not say whether a bucket was
// made (it exits 0 when it cannot reach its master, and 1 for a bucket that
// already exists), so the buckets are listed after and each must be there.
func createBuckets(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File) error {
	if f.S3 == nil || len(f.S3.Buckets) == 0 {
		return nil
	}
	var last error
	// SeaweedFS's pod is ready a moment before its master answers the shell.
	err := kube.Poll(ctx, time.Minute, func(ctx context.Context) (bool, error) {
		last = ensureBuckets(ctx, c, in.Namespace, f.S3.Buckets)
		return last == nil, nil
	})
	if err != nil {
		return errors.Join(err, last)
	}
	for _, b := range f.S3.Buckets {
		output.Progress(w, "  bucket %s", b)
	}
	return nil
}

// ensureBuckets creates each bucket that is missing in the namespace's
// SeaweedFS, then checks every one is listed.
func ensureBuckets(ctx context.Context, c *kube.Client, ns string, buckets []string) error {
	pods, err := c.CS.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: servicesSelector(componentS3)})
	if err != nil {
		return err
	}
	i := slices.IndexFunc(pods.Items, podReady)
	if i < 0 {
		return fmt.Errorf("the S3 stand-in in namespace %s has no ready pod", ns)
	}
	out, errOut, err := c.Exec(ctx, ns, pods.Items[i].Name, seaweedContainer,
		[]string{"weed", "shell"}, strings.NewReader(bucketScript(buckets)))
	if missing := missingBuckets(out, buckets); len(missing) > 0 {
		return errors.Join(fmt.Errorf("SeaweedFS in namespace %s does not list bucket %s: %s",
			ns, strings.Join(missing, ", "), strings.TrimSpace(out+errOut)), err)
	}
	return nil
}

// seaweedContainer is SeaweedFS's container in its pod.
const seaweedContainer = "seaweedfs"

// bucketScript is weed shell's input: create each bucket, then list them
// all. Creating one that exists only prints that it does.
func bucketScript(buckets []string) string {
	var b strings.Builder
	for _, name := range buckets {
		fmt.Fprintf(&b, "s3.bucket.create -name %s\n", name)
	}
	b.WriteString("s3.bucket.list\n")
	return b.String()
}

// missingBuckets are the buckets weed shell's s3.bucket.list output does not
// show. Each bucket is a line of its own, its name first, indented.
func missingBuckets(out string, buckets []string) []string {
	listed := map[string]bool{}
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			continue
		}
		if fields := strings.Fields(line); len(fields) > 1 && strings.HasPrefix(fields[1], "size:") {
			listed[fields[0]] = true
		}
	}
	var missing []string
	for _, b := range buckets {
		if !listed[b] {
			missing = append(missing, b)
		}
	}
	return missing
}

// S3Access is admin access to a services instance's S3 stand-in.
type S3Access struct {
	Admin     podidentity.Keys
	Namespace string
	Region    string
	// Port is its Service's port.
	Port int32
}

// InstanceS3 reads how to reach the S3 stand-in of the instance in ns.
func InstanceS3(ctx context.Context, c *kube.Client, ns string) (*S3Access, error) {
	if ns == Namespace {
		return nil, errors.New("namespace " + Namespace + " is a kind-aws cluster's own instance: " +
			"run this without -context and -namespace")
	}
	admin, found, err := instanceS3Admin(ctx, c, ns)
	if err != nil {
		return nil, err
	}
	st, err := c.CS.CoreV1().ConfigMaps(ns).Get(ctx, StateConfigMap, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	port, err := instanceS3Port(ctx, c, ns)
	if err != nil {
		return nil, err
	}
	if !found || port == 0 {
		return nil, fmt.Errorf("the services instance in namespace %s has no S3 stand-in: "+
			"give its file an s3: section and run services install", ns)
	}
	region := st.Data[stateRegion]
	if region == "" {
		region = config.DefaultRegion
	}
	return &S3Access{Admin: admin, Namespace: ns, Region: region, Port: port}, nil
}

// Forward opens a port forward to the stand-in and returns its URL on this
// machine, good until stop is called.
func (s *S3Access) Forward(ctx context.Context, c *kube.Client) (endpoint string, stop func(), err error) {
	pods, err := c.CS.CoreV1().
		Pods(s.Namespace).
		List(ctx, metav1.ListOptions{LabelSelector: servicesSelector(componentS3)})
	if err != nil {
		return "", nil, err
	}
	i := slices.IndexFunc(pods.Items, podReady)
	if i < 0 {
		return "", nil, fmt.Errorf("the S3 stand-in in namespace %s has no ready pod", s.Namespace)
	}
	local, stop, err := c.Forward(ctx, s.Namespace, pods.Items[i].Name, s3InternalPort)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("http://127.0.0.1:%d", local), stop, nil
}

// podReady reports whether a pod is ready and not on its way out.
func podReady(p corev1.Pod) bool {
	if p.DeletionTimestamp != nil {
		return false
	}
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

// instanceS3Port is the S3 stand-in's Service port in ns, 0 without one.
func instanceS3Port(ctx context.Context, c *kube.Client, ns string) (int32, error) {
	svcs, err := c.CS.CoreV1().Services(ns).List(ctx, metav1.ListOptions{LabelSelector: servicesSelector(componentS3)})
	if err != nil || len(svcs.Items) == 0 || len(svcs.Items[0].Spec.Ports) == 0 {
		return 0, err
	}
	return svcs.Items[0].Spec.Ports[0].Port, nil
}

// instanceS3Endpoint is the S3 stand-in's in-cluster URL in ns, "" without
// one.
func instanceS3Endpoint(ctx context.Context, c *kube.Client, ns string) (string, error) {
	port, err := instanceS3Port(ctx, c, ns)
	if err != nil || port == 0 {
		return "", err
	}
	return s3Endpoint(Instance{Namespace: ns}, port), nil
}
