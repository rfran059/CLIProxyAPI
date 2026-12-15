package main

import (
	"gopkg.in/yaml.v3"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestProxyPrecedence(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "per-key override wins over the group",
			yaml: "base-url: http://up\nproxy-url: socks5://127.0.0.1:7891\nkeys:\n  - api-key: a-key\n    proxy-url: direct\n",
			want: "direct",
		},
		{
			name: "group value applies when the key has none",
			yaml: "base-url: http://up\nproxy-url: socks5://127.0.0.1:7891\nkeys:\n  - api-key: a-key\n",
			want: "socks5://127.0.0.1:7891",
		},
		{
			name: "no proxy anywhere stays empty",
			yaml: "base-url: http://up\nkeys:\n  - api-key: a-key\n",
			want: "",
		},
	}
	for _, tc := range cases {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(tc.yaml), &node); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		prov := node.Content[0]
		if got := provProxy(prov); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
func TestCredsPairProxy(t *testing.T) {
	parseProv := func(t *testing.T, src string) *yaml.Node {
		t.Helper()
		var node yaml.Node
		mustNoErr(t, yaml.Unmarshal([]byte(src), &node))
		return docRoot(&node)
	}
	assertPairs := func(t *testing.T, got []provCred, want []provCred) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("pair %d: got %+v, want %+v (all: %v)", i, got[i], want[i], got)
			}
		}
	}
	prov := parseProv(t, "proxy-url: socks5://group:7891\nkeys:\n  - api-key: k1\n    proxy-url: direct\n  - api-key: k2\n    proxy-url: socks5://127.0.0.1:1080\n  - api-key: k3\n  - plain-key\n")
	assertPairs(t, provCreds(prov), []provCred{
		{"k1", "direct"},
		{"k2", "socks5://127.0.0.1:1080"},
		{"k3", "socks5://group:7891"},
		{"plain-key", "socks5://group:7891"},
	})
	prov = parseProv(t, "proxy-url: socks5://group:7891\napi-key-entries:\n  - api-key: e1\n    proxy-url: direct\n  - api-key: e2\n")
	assertPairs(t, provCreds(prov), []provCred{
		{"e1", "direct"},
		{"e2", "socks5://group:7891"},
	})
	prov = parseProv(t, "proxy-url: socks5://group:7891\n")
	if got := provCreds(prov); len(got) != 0 {
		t.Fatalf("want no got %v", got)
	}
	if got := provProxy(prov); got != "socks5://group:7891" {
		t.Fatalf("keyless got %q", got)
	}
}
func TestFetchPerKeyProxy(t *testing.T) {
	var calls atomic.Int32
	upstream := nsrvT(t, func(w hw, r *http.Request) {
		calls.Add(1)
		if hg(r, "Authorization") != "Bearer goodkey" {
			w.WriteHeader(mstat)
			return
		}
		wb(w, `{"object":"list","data":[{"id":"m","display_name":"M"}]}`)
	})
	creds := []provCred{
		{"badkey", "direct"},
		{"goodkey", "http://127.0.0.1:1"},
	}
	_, err := fu(upstream.URL, creds, "/v1/models")
	if err == nil {
		t.Fatal("fetch with a dead proxy credential must fail")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("upstream saw %d", n)
	}
	models, err := fu(upstream.URL, []provCred{{"goodkey", "direct"}}, "/v1/models")
	if err != nil {
		t.Fatalf("control %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("control: 1 %+v", models)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("control: 2 %d", n)
	}
}
