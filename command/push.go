// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"

	"github.com/kindstack-io/kind-aws/internal/registry"
)

// PushCommand pushes docker images into the ECR stand-in.
type PushCommand struct{ Meta }

// Name is the command's name.
func (c *PushCommand) Name() string { return cmdPush }

// Synopsis implements cli.Command.
func (c *PushCommand) Synopsis() string {
	return "Push docker images into the ECR stand-in, by their ECR names"
}

// Help implements cli.Command.
func (c *PushCommand) Help() string {
	return helpText(`
Usage: kind-aws push [options] <image>...

  Copy images from docker into the ECR stand-in under the same repository
  and tag, so pods that name the ECR reference pull them, as on EKS:

    kind-aws push 123456789012.dkr.ecr.us-east-1.amazonaws.com/app:v1

  Each image must name one of the ecr: section's registries and a tag (not
  a digest). docker's image is not retagged. The nodes pull those
  registries from the stand-in and from nothing else, so an image that was
  never pushed fails to pull, as one missing from ECR does.

  docker push <address>:<port>/<repo>:<tag> reaches the same registry; pods
  may name an image that way too.

{{general}}
`)
}

// Run implements cli.Command.
func (c *PushCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), true, nil, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) == 0 {
		return c.usage(c.Name(), "name at least one image")
	}
	f, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	if err := c.requireCluster(cl); err != nil {
		return c.result(err)
	}
	c.keepContext(ctx(), cl)
	if f.ECR == nil {
		return c.result(errors.New(f.Path + " has no ecr: section, so there is no ECR stand-in to push to"))
	}
	for _, image := range rest {
		target, err := registry.Target(image, f.ECR.Registries, f.RegistryHost())
		if err != nil {
			return c.result(err)
		}
		if err := registry.Push(ctx(), c.Out, image, target); err != nil {
			return c.result(err)
		}
	}
	return 0
}
