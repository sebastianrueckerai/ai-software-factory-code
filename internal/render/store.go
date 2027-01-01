package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrStore is a chart that could not be read for a reason outside the tree.
// Another try may read it.
var ErrStore = errors.New("the store did not answer")

const (
	maxChart    = 32 << 20
	storeTries  = 4
	chartLayer  = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
	ociManifest = "application/vnd.oci.image.manifest.v1+json"
)

// Store reads charts from the factory's store. Host is the name that the
// cluster's objects give it, and Base the address that this process reaches it
// at. The store lets everybody read its public organisations, so no login goes
// with a read.
type Store struct {
	Host, Base string
	charts     map[string][]byte
	token      string
}

func NewStore(host, base string) *Store {
	return &Store{Host: host, Base: strings.TrimSuffix(base, "/"), charts: map[string][]byte{}}
}

// storeClient does not go through http.DefaultTransport, which Confine closes.
// A redirect off the store is refused.
var storeClient = &http.Client{
	Timeout:   time.Minute,
	Transport: &http.Transport{},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host || len(via) > 5 {
			return fmt.Errorf("the store sends the read to %s", req.URL.Host)
		}
		return nil
	},
}

// path is the path of address below the store.
func (s *Store) path(address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", err
	}
	if u.Host != s.Host {
		return "", fmt.Errorf("the chart comes from %s, and every chart comes from the factory's store %s", u.Host, s.Host)
	}
	return strings.Trim(u.Path, "/"), nil
}

// helmChart is the archive of chart name at version of the Helm repository at
// address.
func (s *Store) helmChart(address, name, version string) ([]byte, error) {
	p, err := s.path(address)
	if err != nil {
		return nil, err
	}
	return s.cached("/"+p+"/"+url.PathEscape(name+"-"+version+".tgz"), "")
}

// ociChart is the chart in the OCI repository at address, by its digest or its
// tag.
func (s *Store) ociChart(address, ref string) ([]byte, error) {
	p, err := s.path(address)
	if err != nil {
		return nil, err
	}
	digest := ""
	if strings.HasPrefix(ref, "sha256:") {
		digest = ref
	}
	body, err := s.cached("/v2/"+p+"/manifests/"+url.PathEscape(ref), digest)
	if err != nil {
		return nil, err
	}
	var m struct {
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("the manifest of %s: %w", address, err)
	}
	for _, l := range m.Layers {
		if l.MediaType == chartLayer && strings.HasPrefix(l.Digest, "sha256:") {
			return s.cached("/v2/"+p+"/blobs/"+url.PathEscape(l.Digest), l.Digest)
		}
	}
	return nil, fmt.Errorf("%s holds no Helm chart", address)
}

// cached is the store's answer at p, checked against digest unless it is "".
func (s *Store) cached(p, digest string) ([]byte, error) {
	if b, ok := s.charts[p]; ok {
		return b, nil
	}
	var b []byte
	var err error
	for try := range storeTries {
		if try > 0 {
			time.Sleep(time.Duration(try) * time.Second)
		}
		if b, err = s.get(p); !errors.Is(err, ErrStore) {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(b); digest != "" && digest != "sha256:"+hex.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("%w: %s is not what its digest names", ErrStore, p)
	}
	s.charts[p] = b
	return b, nil
}

func (s *Store) get(p string) ([]byte, error) {
	if s.token == "" && strings.HasPrefix(p, "/v2/") {
		b, err := s.read("/v2/token?service=container_registry&scope=*", "")
		if err != nil {
			return nil, err
		}
		var t struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(b, &t) != nil || t.Token == "" {
			return nil, fmt.Errorf("%w: it gave no token", ErrStore)
		}
		s.token = t.Token
	}
	return s.read(p, s.token)
}

func (s *Store) read(p, token string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, s.Base+p, nil)
	if err != nil {
		return nil, err
	}
	if token != "" && strings.HasPrefix(p, "/v2/") {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", ociManifest)
	}
	res, err := storeClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxChart+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	case res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("%w: %s: status %d", ErrStore, p, res.StatusCode)
	case res.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the store has no %s: status %d", p, res.StatusCode)
	case len(b) > maxChart:
		return nil, fmt.Errorf("%s is longer than %d MiB", p, maxChart>>20)
	}
	return b, nil
}
