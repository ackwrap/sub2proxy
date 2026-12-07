package sub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestSecuritySameOriginAndNonPublicIPHelpers(t *testing.T) {
	ctx := context.Background()
	for _, host := range []string{"127.0.0.1", "::1", "localhost", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254", "printer.local"} {
		if !isPrivateOrLocalHost(ctx, host) {
			t.Errorf("expected %q to be classified as private/local", host)
		}
	}
	if isPrivateOrLocalHost(ctx, "1.1.1.1") {
		t.Errorf("expected 1.1.1.1 to be public")
	}

	u1, _ := url.Parse("https://sub.example.com/token123")
	u2, _ := url.Parse("https://cdn.other.com/file")
	if sameHTTPOrigin(u1, u2) {
		t.Errorf("expected cross-host URLs to not be same origin")
	}

	// Verify CheckRedirect strips Referer/Authorization on cross-origin redirect.
	var seenReferer, seenAuth string
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReferer = r.Header.Get("Referer")
		seenAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("ok"))
	}))
	defer dest.Close()

	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL, http.StatusFound)
	}))
	defer src.Close()

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			prev := via[len(via)-1]
			if !sameHTTPOrigin(prev.URL, req.URL) {
				req.Header.Del("Referer")
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
	req, _ := http.NewRequest(http.MethodGet, src.URL+"/secret-sub-token", nil)
	req.Header.Set("Referer", src.URL+"/secret-sub-token")
	req.Header.Set("Authorization", "Bearer top-secret")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("redirect test request: %v", err)
	}
	_ = resp.Body.Close()
	if seenReferer != "" || seenAuth != "" {
		t.Fatalf("cross-origin redirect leaked headers: referer=%q auth=%q", seenReferer, seenAuth)
	}
}
