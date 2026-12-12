package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/client"

	"github.com/obleey/omegacd/internal/domain"
)

// imagesClient has the images named, and no other.
type imagesClient struct {
	client.APIClient
	have []string
}

func (c imagesClient) ImageInspect(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	for _, h := range c.have {
		if h == ref {
			return client.ImageInspectResult{}, nil
		}
	}
	return client.ImageInspectResult{}, errors.New("No such image: " + ref)
}

// Q370: a pull a registry refused is said in OmegaCD's words, naming the image, the registry and what to do, the
// engine's text after it; other errors, or one whose images are all here, as they are.
func TestPullRefused(t *testing.T) {
	ctx := t.Context()
	p := &types.Project{Services: types.Services{
		"app":   {Name: "app", ContainerSpec: types.ContainerSpec{Image: "ghcr.io/obleey/omegacd-rw-probe:1"}},
		"cache": {Name: "cache", ContainerSpec: types.ContainerSpec{Image: "redis:8"}},
	}}
	c := imagesClient{have: []string{"redis:8"}}
	docker := errors.New("Error response from daemon: error from registry: unauthorized unauthorized")
	podman := errors.New("unable to copy from source docker://ghcr.io/obleey/omegacd-rw-probe:1: initializing source docker://ghcr.io/obleey/omegacd-rw-probe:1: unable to retrieve auth token: invalid username/password: unauthorized")

	err := pullRefused(ctx, c, p, nil, docker)
	want := "pulling ghcr.io/obleey/omegacd-rw-probe:1: ghcr.io refused it (unauthorized): add a credential for ghcr.io in " +
		"Settings → Registry credentials: " + docker.Error()
	if err == nil || err.Error() != want || !errors.Is(err, docker) {
		t.Errorf("no credential (Docker):\n got %v\nwant %s", err, want)
	}
	pw := rand.Text() // generated per run, never a literal
	creds := []domain.RegistryCredential{{Registry: "ghcr.io", Username: "u", Password: pw}}
	err = pullRefused(ctx, c, p, creds, podman)
	if err == nil || !strings.HasPrefix(err.Error(), "pulling ghcr.io/obleey/omegacd-rw-probe:1: ghcr.io refused the credential for it: "+
		"check it in Settings → Registry credentials: unable to copy from source") || strings.Contains(err.Error(), pw) {
		t.Errorf("a credential sent (Podman): %v", err)
	}
	hub := &types.Project{Services: types.Services{"web": {Name: "web", ContainerSpec: types.ContainerSpec{Image: "acme/private:1"}}}}
	err = pullRefused(ctx, c, hub, []domain.RegistryCredential{{Registry: "https://index.docker.io/v1/"}},
		errors.New("pull access denied for acme/private, repository does not exist or may require 'docker login'"))
	if err == nil || !strings.HasPrefix(err.Error(), "pulling acme/private:1: docker.io refused the credential for it") {
		t.Errorf("Docker Hub, its credential under another name: %v", err)
	}
	err = pullRefused(ctx, c, p, nil, errors.New(`Error response from daemon: Head "http://127.0.0.1:15000/v2/x/manifests/1": no basic auth credentials`))
	if err == nil || !strings.Contains(err.Error(), "ghcr.io refused it (unauthorized)") {
		t.Errorf("Docker, a registry over http: %v", err)
	}
	other := errors.New("Error response from daemon: no space left on device")
	if err := pullRefused(ctx, c, p, nil, other); err != other {
		t.Errorf("another error: %v", err)
	}
	if err := pullRefused(ctx, imagesClient{have: []string{"redis:8", "ghcr.io/obleey/omegacd-rw-probe:1"}}, p, nil, docker); err != docker {
		t.Errorf("every image here: %v", err)
	}
}
