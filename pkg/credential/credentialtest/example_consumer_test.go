package credentialtest_test

import (
	"context"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

func bearerLease(token string) credential.Lease {
	return credential.Lease{Type: credential.TypeBearer, Expiry: credential.Static(),
		Material: credential.Bearer([]byte(token))}
}

// A managed HTTP client reaches a TLS server through credentialhttp. The scripted host holds two
// revisions of one slot; the target rejects the first, so the transport reports the rejection
// and sends the replacement.
func ExampleMount_consumer() {
	t := newExampleT() // An Example has no *testing.T; in a test, pass your own.
	defer t.Close()
	ctx := t.Context()

	h := credentialtest.Mount(t, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "registry", Accepts: []string{credential.TypeBearer}}}})
	target := httptest.NewTLSServer(h.Target(http.StatusUnauthorized, http.StatusOK))
	defer target.Close()
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())

	if err := h.Bind(ctx, map[string][]credential.Lease{
		"registry": {bearerLease("first-token"), bearerLease("second-token")},
	}); err != nil {
		panic(err)
	}
	var client *http.Client
	err := h.Start(ctx, func(create context.Context) (func(), error) { // A real managed client generation.
		source, err := credential.SourceFor(create, "registry")
		if err != nil {
			return nil, err
		}
		transport, err := credentialhttp.NewBearerTransport(source, target.URL, credentialhttp.WithRootCAs(roots))
		if err != nil {
			return nil, err
		}
		client = &http.Client{Transport: transport}
		return client.CloseIdleConnections, nil
	})
	if err != nil {
		panic(err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
	if err != nil {
		panic(err)
	}
	response, err := client.Do(request)
	if err != nil {
		panic("managed HTTP call failed") // Never print err: http.Client's wrapper contains the URL.
	}
	defer response.Body.Close()

	fmt.Println(response.StatusCode, h.Count(credentialtest.Call{
		Method: credentialtest.MethodInvalidate, Slot: "registry", Revision: 1}))
	// Output:
	// 200 1
}
