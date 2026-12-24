// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"crypto/sha1" //nolint:gosec // the keychain names a certificate by its SHA-1, not for security
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/internal/addons"
	"github.com/blairham/kind-aws/internal/kube"
)

// TrustOptions are trust's options.
type TrustOptions struct {
	Print  bool `long:"print"`
	Remove bool `long:"remove"`
}

// TrustCommand adds the cluster's CA to this machine's trust store.
type TrustCommand struct {
	Meta
	opts TrustOptions
}

// Name is the command's name.
func (c *TrustCommand) Name() string { return cmdTrust }

// Synopsis implements cli.Command.
func (c *TrustCommand) Synopsis() string {
	return "Trust the cluster's CA on this machine (the ACM stand-in's certificates)"
}

// Help implements cli.Command.
func (c *TrustCommand) Help() string {
	return helpText(`
Usage: kind-aws trust [options]

  The ACM stand-in issues the certificates of the ALB stand-in's HTTPS
  listeners, and of ElastiCache's and MSK's TLS, from a CA of the cluster's
  own. Until this machine trusts that CA, clients reject them:
  curl -k, or curl --cacert <(kind-aws trust -print).

  trust adds the CA to this machine's trust store. On macOS that is the login
  keychain, and macOS asks for your password; elsewhere trust prints the
  commands to run, since they need root. create and install never do this:
  it changes what this machine trusts. The CA lives as long as the cluster.

Options:

  -print
    Print the CA certificate (PEM) and change nothing.

  -remove
    Remove the CA from this machine's trust store.

{{general}}
`)
}

// Run implements cli.Command.
func (c *TrustCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, &c.opts, args); !ok {
		return ExitUsage
	}
	f, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	if rerr := c.requireCluster(cl); rerr != nil {
		return c.result(rerr)
	}
	c.keepContext(ctx(), cl)
	cfg, err := kube.Config(cl.Kubeconfig())
	if err != nil {
		return c.result(err)
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return c.result(err)
	}
	caPEM, sum, err := clusterCA(kc)
	if err != nil {
		return c.result(err)
	}
	if c.opts.Print {
		_, err = c.Out.Write(caPEM)
		return c.result(err)
	}
	file := filepath.Join(filepath.Dir(cl.Kubeconfig()), "ca.pem")
	if err = os.WriteFile(file, caPEM, 0o600); err != nil {
		return c.result(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return c.result(err)
	}
	cmds := trustCommands(runtime.GOOS, c.opts.Remove, file, sum, home, f.ClusterName())
	if runtime.GOOS != "darwin" {
		c.UI.Output("Run, as root:")
		for _, cmd := range cmds {
			c.UI.Output("  " + strings.Join(cmd, " "))
		}
		return 0
	}
	for _, cmd := range cmds {
		if err = runTrust(ctx(), cmd); err != nil {
			return c.result(err)
		}
	}
	if c.opts.Remove {
		c.UI.Output(fmt.Sprintf("removed %s from the login keychain", addons.CAName(f)))
	} else {
		c.UI.Output(fmt.Sprintf("trusted %s (%s) in the login keychain", addons.CAName(f), file))
	}
	return 0
}

// clusterCA is the cluster's CA certificate (PEM) and its SHA-1 fingerprint.
func clusterCA(kc *kube.Client) (caPEM []byte, sum string, err error) {
	sec, err := kc.CS.CoreV1().Secrets(addons.CertManagerNamespace).Get(ctx(), addons.CASecret, metav1.GetOptions{})
	if err != nil {
		return nil, "", fmt.Errorf(
			"the cluster's CA (%s/%s; is loadBalancer.alb, an elasticache transitEncryptionEnabled "+
				"or an msk TLS listener set?): %w",
			addons.CertManagerNamespace,
			addons.CASecret,
			err,
		)
	}
	caPEM = sec.Data["tls.crt"]
	if sum, err = certSHA1(caPEM); err != nil {
		return nil, "", fmt.Errorf("the cluster's CA: %w", err)
	}
	return caPEM, sum, nil
}

// runTrust runs one trust-store command; a variable so tests never reach the
// real trust store.
var runTrust = func(ctx context.Context, cmd []string) error {
	x := exec.CommandContext(ctx, cmd[0], cmd[1:]...) //nolint:gosec // fixed programs, our own arguments
	x.Stdin, x.Stdout, x.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := x.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(cmd, " "), err)
	}
	return nil
}

// securityTool is macOS's keychain command.
const securityTool = "security"

// trustCommands are the commands that add (or remove) the CA in file to this
// OS's trust store.
func trustCommands(goos string, remove bool, file, sha1Hex, home, cluster string) [][]string {
	switch goos {
	case "darwin":
		keychain := filepath.Join(home, "Library", "Keychains", "login.keychain-db")
		if remove {
			return [][]string{
				{securityTool, "remove-trusted-cert", file},
				{securityTool, "delete-certificate", "-Z", sha1Hex, keychain},
			}
		}
		return [][]string{{securityTool, "add-trusted-cert", "-r", "trustRoot", "-k", keychain, file}}
	default:
		dest := "/usr/local/share/ca-certificates/kind-aws-" + cluster + ".crt"
		if remove {
			return [][]string{{"rm", "-f", dest}, {"update-ca-certificates", "--fresh"}}
		}
		return [][]string{{"cp", file, dest}, {"update-ca-certificates"}}
	}
}

// certSHA1 is a PEM certificate's SHA-1 fingerprint, as the keychain names it.
func certSHA1(b []byte) (string, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return "", errors.New("no PEM certificate")
	}
	if _, err := x509.ParseCertificate(blk.Bytes); err != nil {
		return "", err
	}
	sum := sha1.Sum(blk.Bytes) //nolint:gosec // a fingerprint, not a signature
	return strings.ToUpper(hex.EncodeToString(sum[:])), nil
}
