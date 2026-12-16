// 职责: 测试出站守卫：元数据与链路本地地址始终拦截，内网按开关放行；直连、代理、重定向和 WithProxy 后都生效。
// 关联文件:
//
//	llm/httpclient/ssrf.go
//	llm/httpclient/client.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package httpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBlockedDestination(t *testing.T) {
	tests := []struct {
		addr          string
		blockedOpen   bool // allowPrivateNetworks=true, the default
		blockedStrict bool
	}{
		{"169.254.169.254", true, true},
		{"169.254.170.2", true, true},
		{"fe80::1", true, true},
		{"fe80::1%en0", true, true},
		{"::ffff:169.254.169.254", true, true},
		{"100.100.100.200", true, true},
		{"168.63.129.16", true, true},
		{"192.0.0.192", true, true},
		{"fd00:ec2::254", true, true},
		{"0.0.0.0", true, true},
		{"::", true, true},
		{"224.0.0.1", true, true},
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"10.1.2.3", false, true},
		{"192.168.1.10", false, true},
		{"100.64.0.1", false, true},
		{"fd12::1", false, true},
		{"8.8.8.8", false, false},
		{"2606:4700::1111", false, false},
	}
	for _, tt := range tests {
		addr := netip.MustParseAddr(tt.addr)
		require.Equal(t, tt.blockedOpen, blockedDestination(addr, true), tt.addr)
		require.Equal(t, tt.blockedStrict, blockedDestination(addr, false), tt.addr)
	}
}

func TestOutboundGuardDirectRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	open := NewHttpClient(WithOutboundGuard(true)).GetNativeClient()
	resp, err := open.Get(srv.URL)
	require.NoError(t, err, "intranet and loopback channels such as Ollama stay reachable by default")
	_ = resp.Body.Close()

	_, err = open.Get("http://169.254.169.254/latest/meta-data/")
	require.ErrorIs(t, err, ErrBlockedDestination)
	_, err = open.Get(srv.URL + "/redirect")
	require.ErrorIs(t, err, ErrBlockedDestination, "redirect hops are checked too")

	strict := NewHttpClient(WithOutboundGuard(false))
	_, err = strict.GetNativeClient().Get(srv.URL)
	require.ErrorIs(t, err, ErrBlockedDestination)

	// The dialer checks resolved addresses, so a hostname cannot smuggle a blocked IP past the literal check.
	transport, ok := strict.GetNativeClient().Transport.(*http.Transport)
	require.True(t, ok)
	_, err = transport.DialContext(context.Background(), "tcp", "localhost:1")
	require.ErrorIs(t, err, ErrBlockedDestination)
}

func TestOutboundGuardProxiedRequests(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()
	cfg := &ProxyConfig{Type: ProxyTypeURL, URL: proxy.URL}

	for name, hc := range map[string]*HttpClient{
		"constructed with proxy": NewHttpClientWithProxy(cfg, WithOutboundGuard(true)),
		"WithProxy keeps guard":  NewHttpClient(WithOutboundGuard(true)).WithProxy(cfg),
	} {
		client := hc.GetNativeClient()
		for _, target := range []string{
			"http://169.254.169.254/latest/meta-data/",
			"http://metadata.google.internal/computeMetadata/v1/",
			"http://[fd00:ec2::254]/latest/meta-data/",
		} {
			_, err := client.Get(target)
			require.ErrorIsf(t, err, ErrBlockedDestination, "%s: %s", name, target)
		}
		require.Zerof(t, hits.Load(), "%s: blocked targets must never reach the proxy", name)

		resp, err := client.Get("http://models.example.test/v1/models")
		require.NoErrorf(t, err, "%s", name)
		_ = resp.Body.Close()
		require.EqualValuesf(t, 1, hits.Swap(0), "%s: other targets go through the proxy", name)
	}
}
