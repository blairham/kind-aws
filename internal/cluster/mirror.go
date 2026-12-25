// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"

	"sigs.k8s.io/kind/pkg/cluster/nodes"

	"github.com/kindstack-io/kind-aws/internal/output"
)

// certsDir is where containerd reads each registry's hosts.toml.
const certsDir = "/etc/containerd/certs.d"

// containerdRegistryConfig points the nodes' containerd at certsDir, which
// kind's node image leaves unset (config_path = ”).
const containerdRegistryConfig = `[plugins."io.containerd.grpc.v1.cri".registry]
  config_path = "` + certsDir + `"
`

// mirrorMarker opens every hosts.toml kind-aws writes, so a re-install
// removes the ones it no longer wants and leaves anyone else's alone.
const mirrorMarker = "# kind-aws"

// HostsTOML is a registry's hosts.toml that sends every pull of host to
// server and to nothing else: server replaces the registry rather than
// fronting it, so an image server does not have fails to pull instead of
// falling through to the real registry.
func HostsTOML(host, server string) string {
	return fmt.Sprintf("%s: %s is served by the ECR stand-in; nothing falls through to it.\nserver = %q\n",
		mirrorMarker, host, server)
}

// MirrorRegistries makes every node pull the hosts from server, and removes
// mirrors an earlier install wrote for hosts no longer listed. With no hosts
// it only removes.
func (c *Cluster) MirrorRegistries(w io.Writer, server string, hosts []string) error {
	ns, err := c.Nodes()
	if err != nil {
		return err
	}
	for _, n := range ns {
		if len(hosts) > 0 {
			if err := checkConfigPath(n, c.f.ClusterName()); err != nil {
				return err
			}
		}
		if err := sh(n, nil, `for f in "$1"/*/hosts.toml; do
  [ -f "$f" ] && head -n1 "$f" | grep -q "^$2" && rm -rf "$(dirname "$f")"
done; true`, certsDir, mirrorMarker); err != nil {
			return fmt.Errorf("clearing registry mirrors on %s: %w", n, err)
		}
		for _, h := range hosts {
			dir := certsDir + "/" + h
			if err := sh(n, strings.NewReader(HostsTOML(h, server)),
				`mkdir -p "$1" && cat > "$1/hosts.toml"`, dir); err != nil {
				return fmt.Errorf("mirroring %s on %s: %w", h, n, err)
			}
		}
	}
	if len(hosts) > 0 {
		output.Progress(w, "  nodes pull %s from the ECR stand-in", strings.Join(hosts, ", "))
	}
	return nil
}

// configPath matches certsDir as a registry config_path in containerd's
// effective configuration, in either TOML quoting.
var configPath = regexp.MustCompile(`(?m)^\s*config_path = ['"]` + regexp.QuoteMeta(certsDir) + `['"]`)

// checkConfigPath refuses a node whose containerd does not read certsDir: a
// cluster created before kind-aws configured it.
func checkConfigPath(n nodes.Node, name string) error {
	var out bytes.Buffer
	cmd := n.Command("containerd", "config", "dump")
	cmd.SetStdout(&out)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("reading containerd's config on %s: %w", n, err)
	}
	if !configPath.Match(out.Bytes()) {
		return fmt.Errorf("kind cluster %s was created before kind-aws configured its registry mirrors, "+
			"so its nodes would ignore them: run kind-aws delete, then kind-aws create", name)
	}
	return nil
}

// sh runs a shell script on the node with args as $1, $2, ...
func sh(n nodes.Node, stdin io.Reader, script string, args ...string) error {
	var stderr bytes.Buffer
	cmd := n.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	if stdin != nil {
		cmd.SetStdin(stdin)
	}
	cmd.SetStderr(&stderr)
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}
