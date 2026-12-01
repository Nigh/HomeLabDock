package discovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestDockerAPIVersionNegotiation(t *testing.T) {
	for _, test := range []struct {
		name, serverMax, serverMin, want string
		wantErr                          bool
	}{
		{name: "Docker 29 minimum", serverMax: "1.52", serverMin: "1.44", want: "v1.44"},
		{name: "older daemon", serverMax: "1.41", serverMin: "1.24", want: "v1.41"},
		{name: "minimum supported daemon", serverMax: "1.40", serverMin: "1.24", want: "v1.40"},
		{name: "unsupported daemon", serverMax: "1.39", serverMin: "1.12", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": test.serverMax, "MinAPIVersion": test.serverMin})
			}))
			defer server.Close()
			target, _ := url.Parse(server.URL)
			client := &http.Client{Transport: dockerTestTransport{target: target, base: server.Client().Transport}}
			got, err := negotiateDockerAPIVersion(context.Background(), client)
			if (err != nil) != test.wantErr || (!test.wantErr && got != test.want) {
				t.Fatalf("negotiated version = %q, %v; want %q (error=%v)", got, err, test.want, test.wantErr)
			}
		})
	}
}

type dockerTestTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (t dockerTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	urlCopy := *req.URL
	urlCopy.Scheme, urlCopy.Host = t.target.Scheme, t.target.Host
	clone.URL = &urlCopy
	return t.base.RoundTrip(clone)
}
