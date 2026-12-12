package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/distribution/reference"
	"github.com/docker/cli/cli/config/credentials"
	"github.com/moby/moby/client"

	"github.com/obleey/omegacd/internal/domain"
)

// refusedWords are how Docker and Podman say a registry refused a pull for want of (valid) credentials.
var refusedWords = []string{"unauthorized", "authentication required", "access to the resource is denied", "pull access denied",
	"invalid username/password", "no basic auth credentials"}

// pullRefused is err in OmegaCD's words when a registry refused to let an image of p be pulled (Q370): which image,
// which registry, and what to do, with the engine's own text after it; err as it is otherwise. The images named are
// those still missing after the failure; regs are the credentials sent (their names only are looked at).
func pullRefused(ctx context.Context, c client.APIClient, p *types.Project, regs []domain.RegistryCredential, err error) error {
	low := strings.ToLower(err.Error())
	if !slices.ContainsFunc(refusedWords, func(w string) bool { return strings.Contains(low, w) }) {
		return err
	}
	var missing []string
	for _, svc := range p.Services {
		if _, ierr := c.ImageInspect(ctx, svc.Image); ierr != nil && !slices.Contains(missing, svc.Image) {
			missing = append(missing, svc.Image)
		}
	}
	slices.Sort(missing)
	return refusal(missing, regs, err)
}

// refusal says, for each image, which registry refused it and whether a credential for it was sent.
func refusal(images []string, regs []domain.RegistryCredential, err error) error {
	sent := map[string]bool{}
	for _, r := range regs {
		sent[registryHost(r.Registry)] = true
	}
	var says []string
	for _, img := range images {
		host := "docker.io"
		if ref, perr := reference.ParseNormalizedNamed(img); perr == nil {
			host = reference.Domain(ref)
		}
		if sent[registryHost(host)] {
			says = append(says, fmt.Sprintf("pulling %s: %s refused the credential for it: check it in Settings → Registry credentials", img, host))
		} else {
			says = append(says, fmt.Sprintf("pulling %s: %s refused it (unauthorized): add a credential for %s in Settings → Registry credentials", img, host, host))
		}
	}
	if len(says) == 0 { // every image is here: no pull was refused, whatever the words
		return err
	}
	return fmt.Errorf("%s: %w", strings.Join(says, "; "), err)
}

// registryHost is a registry's name as registryConfig keys it, Docker Hub's names as one.
func registryHost(r string) string {
	h := credentials.ConvertToHostname(r)
	if h == "index.docker.io" || h == "registry-1.docker.io" {
		return "docker.io"
	}
	return h
}
