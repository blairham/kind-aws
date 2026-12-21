// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// MSKAccess is what a role may do in an MSK cluster with IAM access control:
// the Allow statements of its policy that name kafka-cluster actions, as IAM
// writes them, so a role's Terraform policy can be copied in unchanged:
//
//	statements:
//	  - actions: [kafka-cluster:Connect]
//	    resources: [arn:aws:kafka:us-east-1:111122223333:cluster/orders/*]
//	  - actions: [kafka-cluster:DescribeTopic, kafka-cluster:WriteData]
//	    resources: [arn:aws:kafka:us-east-1:111122223333:topic/orders/*/events]
type MSKAccess struct {
	Statements []MSKStatement `json:"statements"`
}

// MSKStatement is one Allow statement: its actions and resources.
type MSKStatement struct {
	Actions   []string `json:"actions"`
	Resources []string `json:"resources"`
}

// localiam's msk: grants, and the resource kinds of a kafka-cluster ARN.
const (
	grantCluster     = "cluster"
	grantRead        = "readTopics"
	grantWrite       = "writeTopics"
	grantAdmin       = "adminTopics"
	grantGroups      = "groups"
	grantTxn         = "transactionalIds"
	kindCluster      = "cluster"
	kindTopic        = "topic"
	kindGroup        = "group"
	kindTxn          = "transactional-id"
	anyResource      = "*"
	kafkaActionScope = "kafka-cluster:"
)

// mskActions are the kafka-cluster actions localiam enforces, by the grant
// each falls under in its policy. The others (Describe*, AlterCluster, ...)
// are accepted and grant nothing here.
var mskActions = map[string]string{
	"connect":                             grantCluster,
	"readdata":                            grantRead,
	"writedata":                           grantWrite,
	"writedataidempotently":               grantCluster,
	"createtopic":                         grantAdmin,
	"deletetopic":                         grantAdmin,
	"altertopic":                          grantAdmin,
	"altergroup":                          grantGroups,
	"describegroup":                       grantGroups,
	"deletegroup":                         grantGroups,
	"altertransactionalid":                grantTxn,
	"describetransactionalid":             grantTxn,
	"describetopic":                       "",
	"describetopicdynamicconfiguration":   "",
	"altertopicdynamicconfiguration":      "",
	"describecluster":                     "",
	"describeclusterdynamicconfiguration": "",
	"altercluster":                        "",
	"alterclusterdynamicconfiguration":    "",
}

// mskResourceKinds are the resources each grant applies to.
var mskResourceKinds = map[string]string{
	grantCluster: kindCluster, grantRead: kindTopic, grantWrite: kindTopic, grantAdmin: kindTopic,
	grantGroups: kindGroup, grantTxn: kindTxn,
}

// mskARN is a kafka-cluster resource: its kind, cluster name and, below the
// cluster, the topic, group or transactional id.
type mskARN struct {
	Region, Kind, Cluster, Name string
}

var mskARNPattern = regexp.MustCompile(
	`^arn:(aws|aws-cn|aws-us-gov):kafka:([a-z0-9-]+|\*):([0-9]{12}|\*):` +
		`(cluster|topic|group|transactional-id)/([^/]+)/([^/]+)(?:/(.+))?$`,
)

func parseMSKARN(s string) (mskARN, error) {
	if s == anyResource {
		return mskARN{Region: anyResource, Kind: anyResource, Cluster: anyResource, Name: anyResource}, nil
	}
	m := mskARNPattern.FindStringSubmatch(s)
	if len(m) != 8 || (m[4] == kindCluster) != (m[7] == "") {
		return mskARN{}, fmt.Errorf("%q is not a kafka-cluster resource "+
			"(arn:aws:kafka:<region>:<account>:cluster/<name>/<uuid>, or topic/, group/ or "+
			"transactional-id/<cluster>/<uuid>/<name>)", s)
	}
	a := mskARN{Region: m[2], Kind: m[4], Cluster: m[5], Name: m[7]}
	// localiam matches a name exactly or by a trailing *, as IAM does for
	// these in practice; anything else would grant wider or narrower than it
	// reads.
	for _, part := range []string{a.Cluster, a.Name} {
		if i := strings.IndexAny(part, "*?"); i >= 0 && (part[i] == '?' || i != len(part)-1) {
			return mskARN{}, fmt.Errorf("%q: a wildcard must end the cluster name or the resource name", s)
		}
	}
	return a, nil
}

// matchesCluster reports whether the resource is in cluster m in region.
func (a mskARN) matchesCluster(m MSK, region string) bool {
	if a.Region != anyResource && a.Region != region {
		return false
	}
	return a.Cluster == anyResource || a.Cluster == m.ClusterName ||
		(strings.HasSuffix(a.Cluster, "*") && strings.HasPrefix(m.ClusterName, strings.TrimSuffix(a.Cluster, "*")))
}

// mskActionsFor are the actions a statement's action pattern names:
// kafka-cluster:<name> with IAM's * and ? anywhere in the name, or * alone;
// case-insensitive, as IAM's action matching is.
func mskActionsFor(pattern string) []string {
	p := strings.ToLower(pattern)
	if p != anyResource {
		var ok bool
		if p, ok = strings.CutPrefix(p, kafkaActionScope); !ok {
			return nil
		}
	}
	var out []string
	for name := range mskActions {
		// Action names have no "/", so path.Match is exactly IAM's glob.
		if ok, err := path.Match(p, name); err == nil && ok {
			out = append(out, name)
		}
	}
	return out
}

// IAMMSKClusters are the MSK clusters with IAM access control.
func (f *File) IAMMSKClusters() []MSK {
	var out []MSK
	for _, m := range f.AllMSK() {
		if m.IAMListener() {
			out = append(out, m)
		}
	}
	return out
}

// statementGrants are the grants statement s makes on cluster m: each grant
// with the names of the resources it covers.
func (f *File) statementGrants(s MSKStatement, m MSK) map[string][]string {
	out := map[string][]string{}
	var grants []string
	for _, pattern := range s.Actions {
		for _, action := range mskActionsFor(pattern) {
			if g := mskActions[action]; g != "" {
				grants = append(grants, g)
			}
		}
	}
	for _, r := range s.Resources {
		arn, err := parseMSKARN(r)
		if err != nil || !arn.matchesCluster(m, f.Region) {
			continue
		}
		for _, g := range grants {
			if arn.Kind == anyResource || arn.Kind == mskResourceKinds[g] {
				out[g] = append(out[g], arn.Name)
			}
		}
	}
	return out
}

// MSKPermissions is association a's grant on cluster m as localiam's msk:
// policy, or nil when it grants nothing there.
func (f *File) MSKPermissions(a Association, m MSK) map[string]any {
	if a.MSK == nil || !m.IAMListener() {
		return nil
	}
	lists := map[string][]string{}
	for _, s := range a.MSK.Statements {
		for g, names := range f.statementGrants(s, m) {
			lists[g] = append(lists[g], names...)
		}
	}
	if len(lists) == 0 {
		return nil
	}
	out := map[string]any{grantCluster: len(lists[grantCluster]) > 0}
	delete(lists, grantCluster)
	for k, v := range lists {
		slices.Sort(v)
		out[k] = slices.Compact(v)
	}
	return out
}

// validateMSKAccess checks the associations' msk: grants.
func (f *File) validateMSKAccess() []error {
	var errs []error
	iam := f.IAMMSKClusters()
	for _, a := range f.PodIdentity {
		if a.MSK == nil {
			continue
		}
		if len(iam) == 0 {
			errs = append(errs, fmt.Errorf("podIdentity %s: grants kafka-cluster actions but no msk cluster "+
				"has clientAuthentication.sasl.iam", a.Key()))
			continue
		}
		for _, s := range a.MSK.Statements {
			for _, err := range s.problems() {
				errs = append(errs, fmt.Errorf("podIdentity %s: %w", a.Key(), err))
			}
		}
	}
	return errs
}

// problems are what is wrong with a statement.
func (s MSKStatement) problems() []error {
	var errs []error
	if len(s.Actions) == 0 || len(s.Resources) == 0 {
		errs = append(errs, fmt.Errorf("an msk statement needs actions and resources"))
	}
	for _, act := range s.Actions {
		if mskActionsFor(act) == nil {
			errs = append(errs, fmt.Errorf("%q is not a kafka-cluster action", act))
		}
	}
	for _, r := range s.Resources {
		if _, err := parseMSKARN(r); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}
