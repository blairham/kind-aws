// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awsapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/blairham/kind-aws/addons/config"
)

// kafkaService is MSK's API (REST-JSON, signing name kafka) over the MSK
// stand-ins: provisioned clusters on v1 and v2, Serverless on v2 only, as
// MSK answers them.
type kafkaService struct{}

// mskInstanceType is what every broker reports: the stand-in has no size.
const mskInstanceType = "kafka.m5.large"

func (kafkaService) serve(w http.ResponseWriter, r *http.Request, f *config.File, region string) {
	clusters := mskClusters(f, region)
	// A cluster ARN is one path segment, its slashes escaped; the mux
	// matches it whole and PathValue unescapes it.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/clusters", func(w http.ResponseWriter, r *http.Request) {
		listClusters(w, r, clusters)
	})
	mux.HandleFunc("GET /api/v2/clusters", func(w http.ResponseWriter, r *http.Request) {
		listClustersV2(w, r, clusters)
	})
	mux.HandleFunc("GET /v1/clusters/{arn}", func(w http.ResponseWriter, r *http.Request) {
		describeCluster(w, clusters, r.PathValue("arn"))
	})
	mux.HandleFunc("GET /api/v2/clusters/{arn}", func(w http.ResponseWriter, r *http.Request) {
		if c, ok := findCluster(w, clusters, r.PathValue("arn")); ok {
			writeJSON(w, http.StatusOK, map[string]any{"clusterInfo": c.v2()})
		}
	})
	mux.HandleFunc("GET /v1/clusters/{arn}/bootstrap-brokers", func(w http.ResponseWriter, r *http.Request) {
		if c, ok := findCluster(w, clusters, r.PathValue("arn")); ok {
			writeJSON(w, http.StatusOK, c.bootstrapBrokers())
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotImplemented, "NotImplemented",
			"kind-aws's kafka API does not implement "+r.Method+" "+r.URL.Path+" yet")
	})
	mux.ServeHTTP(w, r)
}

// listClusters is ListClusters: provisioned clusters only, as v1 knows no
// other.
func listClusters(w http.ResponseWriter, r *http.Request, clusters []mskCluster) {
	out := []clusterInfo{}
	for _, c := range clusters {
		if !c.serverless && matchesName(c, r) {
			out = append(out, c.v1())
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"clusterInfoList": out})
}

// listClustersV2 is ListClustersV2: every cluster, of the type asked for.
func listClustersV2(w http.ResponseWriter, r *http.Request, clusters []mskCluster) {
	typ := r.URL.Query().Get("clusterTypeFilter")
	out := []clusterV2{}
	for _, c := range clusters {
		if matchesName(c, r) && (typ == "" || typ == c.clusterType()) {
			out = append(out, c.v2())
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"clusterInfoList": out})
}

// describeCluster is DescribeCluster, which MSK refuses for a Serverless
// cluster.
func describeCluster(w http.ResponseWriter, clusters []mskCluster, arn string) {
	c, ok := findCluster(w, clusters, arn)
	if !ok {
		return
	}
	if c.serverless {
		writeJSONError(w, http.StatusBadRequest, "BadRequestException",
			"This operation cannot be performed on serverless clusters.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"clusterInfo": c.v1()})
}

func matchesName(c mskCluster, r *http.Request) bool {
	return strings.HasPrefix(c.ClusterName, r.URL.Query().Get("clusterNameFilter"))
}

// findCluster is the cluster an ARN names, else it answers NotFound.
func findCluster(w http.ResponseWriter, clusters []mskCluster, arn string) (mskCluster, bool) {
	for _, c := range clusters {
		if c.arn == arn {
			return c, true
		}
	}
	writeJSONError(w, http.StatusNotFound, "NotFoundException", "Cluster "+arn+" does not exist.")
	return mskCluster{}, false
}

// mskCluster is an MSK stand-in as the API reports it.
type mskCluster struct {
	config.MSK
	arn        string
	subnets    []string
	groups     []string
	serverless bool
}

func mskClusters(f *config.File, region string) []mskCluster {
	out := make([]mskCluster, 0, len(f.MSK)+len(f.MSKServerless))
	for _, m := range f.MSK {
		c := mskCluster{MSK: m, arn: mskARN(f, region, m.ClusterName)}
		if m.BrokerNodeGroupInfo != nil {
			c.subnets = m.BrokerNodeGroupInfo.ClientSubnets
		}
		out = append(out, c)
	}
	for _, s := range f.MSKServerless {
		c := mskCluster{MSK: s.AsMSK(region), arn: mskARN(f, region, s.ClusterName), serverless: true}
		for _, v := range s.VPCConfigs {
			c.subnets = append(c.subnets, v.SubnetIDs...)
			c.groups = append(c.groups, v.SecurityGroupIDs...)
		}
		out = append(out, c)
	}
	return out
}

// mskARN is a cluster's ARN. AWS ends it with a UUID it picks; the stand-in's
// is the name's hash, so it is the same on every install.
func mskARN(f *config.File, region, name string) string {
	sum := sha256.Sum256([]byte(name))
	h := hex.EncodeToString(sum[:16])
	id := h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32] + "-1"
	return fmt.Sprintf("arn:%s:kafka:%s:%s:cluster/%s/%s", config.Partition(region), region, f.AccountID(), name, id)
}

func (c mskCluster) clusterType() string {
	if c.serverless {
		return "SERVERLESS"
	}
	return "PROVISIONED"
}

// The API's shapes, as MSK's JSON names them.
type (
	clusterInfo struct {
		ClientAuthentication      clientAuth          `json:"clientAuthentication"`
		BrokerNodeGroupInfo       brokerNodeGroupInfo `json:"brokerNodeGroupInfo"`
		CurrentBrokerSoftwareInfo softwareInfo        `json:"currentBrokerSoftwareInfo"`
		ClusterArn                string              `json:"clusterArn"`
		ClusterName               string              `json:"clusterName"`
		State                     string              `json:"state"`
		CurrentVersion            string              `json:"currentVersion"`
		EncryptionInfo            encryptionInfo      `json:"encryptionInfo"`
		NumberOfBrokerNodes       int                 `json:"numberOfBrokerNodes"`
	}
	clusterV2 struct {
		Provisioned    *provisioned `json:"provisioned,omitempty"`
		Serverless     *serverless  `json:"serverless,omitempty"`
		ClusterArn     string       `json:"clusterArn"`
		ClusterName    string       `json:"clusterName"`
		ClusterType    string       `json:"clusterType"`
		State          string       `json:"state"`
		CurrentVersion string       `json:"currentVersion"`
	}
	provisioned struct {
		BrokerNodeGroupInfo       brokerNodeGroupInfo `json:"brokerNodeGroupInfo"`
		ClientAuthentication      clientAuth          `json:"clientAuthentication"`
		CurrentBrokerSoftwareInfo softwareInfo        `json:"currentBrokerSoftwareInfo"`
		EncryptionInfo            encryptionInfo      `json:"encryptionInfo"`
		NumberOfBrokerNodes       int                 `json:"numberOfBrokerNodes"`
	}
	serverless struct {
		ClientAuthentication clientAuth  `json:"clientAuthentication"`
		VPCConfigs           []vpcConfig `json:"vpcConfigs"`
	}
	vpcConfig struct {
		SubnetIDs        []string `json:"subnetIds"`
		SecurityGroupIDs []string `json:"securityGroupIds,omitempty"`
	}
	brokerNodeGroupInfo struct {
		InstanceType  string   `json:"instanceType"`
		ClientSubnets []string `json:"clientSubnets"`
	}
	softwareInfo struct {
		KafkaVersion string `json:"kafkaVersion"`
	}
	encryptionInfo struct {
		EncryptionInTransit struct {
			ClientBroker string `json:"clientBroker"`
			InCluster    bool   `json:"inCluster"`
		} `json:"encryptionInTransit"`
	}
	enabled struct {
		Enabled bool `json:"enabled"`
	}
	clientAuth struct {
		Sasl *struct {
			Scram *enabled `json:"scram,omitempty"`
			IAM   *enabled `json:"iam,omitempty"`
		} `json:"sasl,omitempty"`
		TLS *struct {
			CertificateAuthorityArnList []string `json:"certificateAuthorityArnList,omitempty"`
			Enabled                     bool     `json:"enabled"`
		} `json:"tls,omitempty"`
		Unauthenticated *enabled `json:"unauthenticated,omitempty"`
	}
)

// currentVersion is what MSK calls the cluster's configuration revision;
// the stand-in's never changes.
const currentVersion = "K1"

func (c mskCluster) v1() clusterInfo {
	p := c.provisioned()
	return clusterInfo{
		BrokerNodeGroupInfo: p.BrokerNodeGroupInfo, ClientAuthentication: p.ClientAuthentication,
		CurrentBrokerSoftwareInfo: p.CurrentBrokerSoftwareInfo, EncryptionInfo: p.EncryptionInfo,
		ClusterArn: c.arn, ClusterName: c.ClusterName, State: "ACTIVE", CurrentVersion: currentVersion,
		NumberOfBrokerNodes: p.NumberOfBrokerNodes,
	}
}

func (c mskCluster) v2() clusterV2 {
	out := clusterV2{
		ClusterArn: c.arn, ClusterName: c.ClusterName, ClusterType: c.clusterType(),
		State: "ACTIVE", CurrentVersion: currentVersion,
	}
	if c.serverless {
		s := &serverless{ClientAuthentication: c.auth(), VPCConfigs: []vpcConfig{{SubnetIDs: c.subnets}}}
		if len(c.groups) > 0 {
			s.VPCConfigs[0].SecurityGroupIDs = c.groups
		}
		out.Serverless = s
		return out
	}
	p := c.provisioned()
	out.Provisioned = &p
	return out
}

func (c mskCluster) provisioned() provisioned {
	p := provisioned{
		BrokerNodeGroupInfo:       brokerNodeGroupInfo{ClientSubnets: c.subnets, InstanceType: mskInstanceType},
		ClientAuthentication:      c.auth(),
		CurrentBrokerSoftwareInfo: softwareInfo{KafkaVersion: c.KafkaVersion},
		NumberOfBrokerNodes:       len(c.Brokers),
	}
	if p.BrokerNodeGroupInfo.ClientSubnets == nil {
		p.BrokerNodeGroupInfo.ClientSubnets = []string{}
	}
	cb := c.ClientBroker()
	if cb == "" {
		cb = config.ClientBrokerTLS
	}
	p.EncryptionInfo.EncryptionInTransit.ClientBroker = cb
	in := c.EncryptionInfo.EncryptionInTransit.InCluster
	p.EncryptionInfo.EncryptionInTransit.InCluster = in == nil || *in
	return p
}

func (c mskCluster) auth() clientAuth {
	var a clientAuth
	a.Sasl = &struct {
		Scram *enabled `json:"scram,omitempty"`
		IAM   *enabled `json:"iam,omitempty"`
	}{IAM: &enabled{c.IAMListener()}}
	if c.serverless {
		return a
	}
	a.Sasl.Scram = &enabled{c.Scram()}
	a.Unauthenticated = &enabled{c.Unauthenticated()}
	var cas []string
	if t := c.ClientAuthentication; t != nil && t.TLS != nil {
		cas = t.TLS.CertificateAuthorityArns
	}
	a.TLS = &struct {
		CertificateAuthorityArnList []string `json:"certificateAuthorityArnList,omitempty"`
		Enabled                     bool     `json:"enabled"`
	}{cas, len(cas) > 0}
	return a
}

// bootstrapBrokers is GetBootstrapBrokers: a broker string for each
// listener the cluster opens.
func (c mskCluster) bootstrapBrokers() map[string]string {
	out := map[string]string{}
	if c.serverless {
		out["bootstrapBrokerStringSaslIam"] = c.Bootstrap()
		return out
	}
	on := func(key string, open bool, port int) {
		if !open {
			return
		}
		hosts := make([]string, len(c.Brokers))
		for i, b := range c.Brokers {
			hosts[i] = fmt.Sprintf("%s:%d", b, port)
		}
		out[key] = strings.Join(hosts, ",")
	}
	on("bootstrapBrokerString", c.PlaintextListener(), config.MSKPortPlaintext)
	on("bootstrapBrokerStringTls", c.TLSListener(), config.MSKPortTLS)
	on("bootstrapBrokerStringSaslScram", c.ScramListener(), config.MSKPortSCRAM)
	on("bootstrapBrokerStringSaslIam", c.IAMListener(), config.MSKPortIAM)
	return out
}
