// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"strings"
)

// Racks are the brokers' broker.rack values, as MSK sets them: the ID of the
// Availability Zone each broker is in, b-1 in the first zone, b-2 in the
// second and so on round the zones. kind-aws has no account to ask for the
// subnets' zone IDs, so they are the region's first ones, az1 upward, in
// AWS's form (use1-az1 for us-east-1).
func (m MSK) Racks() []string {
	racks := make([]string, m.Zones())
	for i := range racks {
		racks[i] = fmt.Sprintf("%s-az%d", azIDPrefix(m.region), i+1)
	}
	return racks
}

// azIDPrefix is a region's Availability Zone ID prefix: the country, the
// direction's initials and the number (us-east-1 is use1, ap-southeast-1 is
// apse1, us-gov-west-1 is usgw1).
func azIDPrefix(region string) string {
	parts := strings.Split(region, "-")
	if len(parts) < 3 {
		return region
	}
	short := map[string]string{"northeast": "ne", "northwest": "nw", "southeast": "se", "southwest": "sw"}
	p := parts[0]
	for _, w := range parts[1 : len(parts)-1] {
		if s, ok := short[w]; ok {
			p += s
		} else if w != "" {
			p += w[:1]
		}
	}
	return p + parts[len(parts)-1]
}

// Grow fits the cluster to one already installed with the given number of
// brokers, KRaft voters and Availability Zones, as MSK's UpdateBrokerCount
// does: brokers can only be added, in whole zones, and the new ones join as
// brokers only, because the quorum was fixed when the first ones formatted
// their storage.
func (m *MSK) Grow(brokers, voters, zones int) error {
	n := len(m.Brokers)
	switch {
	case n < brokers:
		return fmt.Errorf("msk %s: the installed cluster has %d brokers and kind-aws.yml names %d; MSK cannot "+
			"remove brokers, and neither can the stand-in", m.ClusterName, brokers, n)
	case m.BrokerNodeGroupInfo != nil && len(m.BrokerNodeGroupInfo.ClientSubnets) > 0 &&
		len(m.BrokerNodeGroupInfo.ClientSubnets) != zones:
		return fmt.Errorf("msk %s: the installed cluster is in %d Availability Zones and kind-aws.yml names %d "+
			"client subnets; MSK cannot change a cluster's zones", m.ClusterName, zones,
			len(m.BrokerNodeGroupInfo.ClientSubnets))
	case n%zones != 0:
		return fmt.Errorf("msk %s: %d brokers cannot be spread over the installed cluster's %d Availability Zones; "+
			"MSK adds brokers in multiples of %d", m.ClusterName, n, zones, zones)
	}
	m.voters, m.zones = voters, zones
	return nil
}
