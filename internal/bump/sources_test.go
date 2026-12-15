package bump

import (
	"context"
	"reflect"
	"testing"
)

func TestReleasesLeaveOutDraftsAndPreReleases(t *testing.T) {
	w, _ := newWeb(map[string]answer{
		"GET https://api.github.com/repos/moby/buildkit/releases?per_page=100":       {body: recorded(t, "github-moby-buildkit.json")},
		"GET https://code.forgejo.org/api/v1/repos/forgejo/runner/releases?limit=50": {body: recorded(t, "forgejo-forgejo-runner.json")},
		"GET https://api.github.com/repos/siderolabs/talos/releases?per_page=100":    {body: recorded(t, "github-siderolabs-talos.json")},
		"GET https://nodejs.org/dist/index.json":                                     {body: recorded(t, "nodejs-index.json")},
	})
	ctx := context.Background()
	for _, c := range []struct {
		src  source
		want []string
	}{
		{githubReleases("moby/buildkit"), []string{"v0.35.1", "v0.35.0", "dockerfile/1.29.0-labs", "dockerfile/1.29.0", "v0.34.2", "v0.34.1", "v0.34.0", "dockerfile/1.28.0-labs"}},
		{forgejoReleases("code.forgejo.org", "forgejo/runner"), []string{"v13.2.2", "v13.2.1", "v13.2.0", "v13.1.0", "v13.0.0", "v12.13.2", "v12.13.1", "v12.13.0"}},
		{imageSource("factory.talos.dev/installer/d9ff"), []string{"v1.14.7", "v1.14.6", "v1.14.5", "v1.13.12", "v1.14.4", "v1.14.3", "v1.13.11"}},
		{nodeReleases{}, []string{"v26.13.1", "v26.13.0", "v25.9.0", "v24.22.3", "v24.22.2", "v24.22.1", "v24.22.0", "v24.21.0"}},
	} {
		if got, err := c.src.tags(ctx, w); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: tags %v, %v; want %v", c.src, got, err, c.want)
		}
	}
}
