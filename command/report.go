// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import "github.com/kindstack-io/kind-aws/addons/stack"

// The shapes -json prints. Fields are only ever added: a script that reads
// one keeps working with a later kind-aws.

// jsonUsage is the -json option's help, shared by the commands that take it.
const jsonUsage = `
  -json
    Print the result as JSON on stdout. A failure is printed there too, as
    {"error": {"kind", "message", "exitCode"}}; the exit code is the same.`

// statusJSON is status -json.
type statusJSON struct {
	Cluster string     `json:"cluster"`
	Ports   []portJSON `json:"ports"`
	Ready   bool       `json:"ready"`
}

// portJSON is one published port as seen from this machine.
type portJSON struct {
	Address string `json:"address"`
	Service string `json:"service"`
	Proxy   string `json:"proxy"`
	Problem string `json:"problem,omitempty"`
	OK      bool   `json:"ok"`
}

func statusReport(cluster string, ports []portState) statusJSON {
	r := statusJSON{Cluster: cluster, Ports: make([]portJSON, 0, len(ports)), Ready: true}
	for _, p := range ports {
		r.Ports = append(r.Ports, portJSON{
			Address: p.addr, Service: p.service, Proxy: p.proxy, Problem: p.problem, OK: p.problem == "",
		})
		if p.problem != "" {
			r.Ready = false
		}
	}
	return r
}

// servicesStatusJSON is services status -json.
type servicesStatusJSON struct {
	S3        *servicesS3JSON `json:"s3,omitempty"`
	Namespace string          `json:"namespace"`
	Context   string          `json:"context"`
	Warning   string          `json:"warning,omitempty"`
	StandIns  []standInJSON   `json:"standIns"`
	Rewrites  []string        `json:"rewrites"`
	Missing   []string        `json:"missingRewrites"`
	Forwards  []string        `json:"forwards"`
	Ready     bool            `json:"ready"`
}

// standInJSON is one stand-in's workload and its readiness.
type standInJSON struct {
	Component string `json:"component"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	ReadyPods int32  `json:"readyPods"`
	Want      int32  `json:"wantPods"`
	Ready     bool   `json:"ready"`
}

// servicesS3JSON is the instance's S3 stand-in.
type servicesS3JSON struct {
	Endpoint string   `json:"endpoint"`
	Buckets  []string `json:"buckets"`
}

// servicesReport is the instance as services status reports it. It is not
// ready when a stand-in is not, or when a name the instance installed is
// missing from its CoreDNS section.
func servicesReport(kubeContext, ns string, s *stack.Status) servicesStatusJSON {
	r := servicesStatusJSON{
		Namespace: ns, Context: kubeContext, Warning: s.EKSWarning, Ready: true,
		StandIns: []standInJSON{}, Rewrites: append([]string{}, s.Section...), Missing: []string{},
		Forwards: append([]string{}, s.Forwards...),
	}
	for _, wl := range s.Workloads {
		ready := wl.Ready >= wl.Want
		r.StandIns = append(r.StandIns, standInJSON{
			Component: wl.Component, Kind: wl.Kind, Name: wl.Name, ReadyPods: wl.Ready, Want: wl.Want, Ready: ready,
		})
		if !ready {
			r.Ready = false
		}
	}
	have := map[string]bool{}
	for _, n := range s.Section {
		have[n] = true
	}
	for _, n := range s.Recorded {
		if !have[n] {
			r.Missing = append(r.Missing, n)
			r.Ready = false
		}
	}
	if s.S3Endpoint != "" {
		r.S3 = &servicesS3JSON{Endpoint: s.S3Endpoint, Buckets: append([]string{}, s.S3Buckets...)}
	}
	return r
}

// versionJSON is version -json.
type versionJSON struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}
