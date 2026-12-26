// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awsapi

import (
	"fmt"
	"net/http"

	"github.com/blairham/kind-aws/addons/config"
)

// elastiCacheXMLNS is ElastiCache's API version's namespace (query protocol,
// 2015-02-02).
const elastiCacheXMLNS = "http://elasticache.amazonaws.com/doc/2015-02-02/"

// cacheNodeType is what every node reports: the stand-in has no size.
const cacheNodeType = "cache.t3.micro"

// ElastiCache's spelling of a setting's state.
const (
	cacheEnabled  = "enabled"
	cacheDisabled = "disabled"
)

// elastiCacheService is ElastiCache's API over the ElastiCache stand-ins.
type elastiCacheService struct{}

func (elastiCacheService) serve(w http.ResponseWriter, r *http.Request, f *config.File, region string) {
	p, err := queryParams(r)
	if err != nil {
		writeQueryError(w, elastiCacheXMLNS, http.StatusBadRequest, "MalformedQueryString", err.Error())
		return
	}
	switch action := p.Get("Action"); action {
	case "DescribeReplicationGroups":
		id := p.Get("ReplicationGroupId")
		out := []replicationGroup{}
		for _, e := range f.ElastiCache {
			if id == "" || id == e.ReplicationGroupID() {
				out = append(out, newReplicationGroup(f, region, e))
			}
		}
		if id != "" && len(out) == 0 {
			writeQueryError(w, elastiCacheXMLNS, http.StatusNotFound, "ReplicationGroupNotFoundFault",
				"ReplicationGroup "+id+" not found.")
			return
		}
		writeQueryResult(w, elastiCacheXMLNS, action, struct {
			ReplicationGroups []replicationGroup `xml:"ReplicationGroups>ReplicationGroup"`
		}{out})
	default:
		unknownAction(w, elastiCacheXMLNS, "elasticache", action)
	}
}

// replicationGroup is ElastiCache's ReplicationGroup, the fields the
// stand-in has.
type replicationGroup struct {
	ConfigurationEndpoint    *cacheEndpoint `xml:"ConfigurationEndpoint,omitempty"`
	ReplicationGroupID       string         `xml:"ReplicationGroupId"`
	Description              string
	Status                   string
	ARN                      string
	Engine                   string
	CacheNodeType            string
	ClusterMode              string
	AutomaticFailover        string
	MultiAZ                  string
	MemberClusters           []string    `xml:"MemberClusters>ClusterId"`
	NodeGroups               []nodeGroup `xml:"NodeGroups>NodeGroup"`
	ClusterEnabled           bool
	TransitEncryptionEnabled bool
	AuthTokenEnabled         bool
}

type nodeGroup struct {
	PrimaryEndpoint  *cacheEndpoint    `xml:"PrimaryEndpoint,omitempty"`
	ReaderEndpoint   *cacheEndpoint    `xml:"ReaderEndpoint,omitempty"`
	NodeGroupID      string            `xml:"NodeGroupId"`
	Status           string            `xml:"Status"`
	NodeGroupMembers []nodeGroupMember `xml:"NodeGroupMembers>NodeGroupMember"`
}

type nodeGroupMember struct {
	ReadEndpoint   *cacheEndpoint `xml:"ReadEndpoint,omitempty"`
	CacheClusterID string         `xml:"CacheClusterId"`
	CacheNodeID    string         `xml:"CacheNodeId"`
	CurrentRole    string         `xml:"CurrentRole,omitempty"`
}

type cacheEndpoint struct {
	Address string
	Port    int32
}

func newReplicationGroup(f *config.File, region string, e config.ElastiCache) replicationGroup {
	id := e.ReplicationGroupID()
	g := replicationGroup{
		ReplicationGroupID: id,
		Description:        id,
		Status:             statusAvailable,
		ARN: fmt.Sprintf("arn:%s:elasticache:%s:%s:replicationgroup:%s",
			config.Partition(region), region, f.AccountID(), id),
		Engine:                   e.Engine,
		CacheNodeType:            cacheNodeType,
		ClusterMode:              cacheDisabled,
		AutomaticFailover:        cacheDisabled,
		MultiAZ:                  cacheDisabled,
		ClusterEnabled:           e.ClusterModeEnabled(),
		TransitEncryptionEnabled: e.TransitEncryptionEnabled,
		AuthTokenEnabled:         e.AuthToken != "",
	}
	if e.ClusterModeEnabled() {
		g.ClusterMode, g.AutomaticFailover = cacheEnabled, cacheEnabled
		g.ConfigurationEndpoint = &cacheEndpoint{e.ConfigurationEndpoint, e.Port}
		for s := 1; s <= e.NumNodeGroups; s++ {
			ng := nodeGroup{NodeGroupID: fmt.Sprintf("%04d", s), Status: statusAvailable}
			for n := 1; n <= e.ReplicasPerNodeGroup+1; n++ {
				cluster := fmt.Sprintf("%s-%04d-%03d", id, s, n)
				g.MemberClusters = append(g.MemberClusters, cluster)
				ng.NodeGroupMembers = append(ng.NodeGroupMembers, nodeGroupMember{
					ReadEndpoint:   &cacheEndpoint{e.NodeEndpoint(s, n), e.Port},
					CacheClusterID: cluster, CacheNodeID: "0001",
				})
			}
			g.NodeGroups = append(g.NodeGroups, ng)
		}
		return g
	}
	if e.Replicas() > 0 {
		g.AutomaticFailover = cacheEnabled
	}
	ng := nodeGroup{
		NodeGroupID:     "0001",
		Status:          statusAvailable,
		PrimaryEndpoint: &cacheEndpoint{e.PrimaryEndpoint, e.Port},
	}
	if e.ReaderEndpoint != "" {
		ng.ReaderEndpoint = &cacheEndpoint{e.ReaderEndpoint, e.Port}
	}
	for n := 1; n <= e.NumCacheClusters; n++ {
		cluster := fmt.Sprintf("%s-%03d", id, n)
		role := "replica"
		if n == 1 {
			role = "primary"
		}
		g.MemberClusters = append(g.MemberClusters, cluster)
		ng.NodeGroupMembers = append(ng.NodeGroupMembers, nodeGroupMember{
			CacheClusterID: cluster, CacheNodeID: "0001", CurrentRole: role,
		})
	}
	g.NodeGroups = append(g.NodeGroups, ng)
	return g
}
