package render

import (
	"encoding/json"
	"testing"

	"github.com/Maoyangui/m-ui/database/model"
)

func realityInbound(t *testing.T, line model.Line, cert NodeCert) (sni, hsServer string, hsPort float64) {
	t.Helper()
	raw, err := InboundJSON(line, cert)
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		TLS struct {
			ServerName string `json:"server_name"`
			Reality    struct {
				Handshake struct {
					Server string  `json:"server"`
					Port   float64 `json:"server_port"`
				} `json:"handshake"`
			} `json:"reality"`
		} `json:"tls"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	return in.TLS.ServerName, in.TLS.Reality.Handshake.Server, in.TLS.Reality.Handshake.Port
}

// 这台服务器有自己的握手目标时,Reality 入站按它:邻居站点 = SNI 和握手都是那个域名;偷自己 = SNI 是自己的域名、握手转到回环上的站点。
// 线路有没绑定服务器的自定义地址(落到哪台上不知道)时不跟,仍用线路里填的;设得不全(偷自己的端口还没定)也不跟。
func TestRealityInboundFollowsNode(t *testing.T) {
	tlsRaw := []byte(`{"mode":"reality","reality":{"private_key":"aGVsbG8gd29ybGQgaGVsbG8gd29ybGQgaGVsbG8gd29ybGQ","public_key":"pk","short_ids":["ab"],"handshake_server":"www.microsoft.com","handshake_port":8443}}`)
	line := model.Line{Id: 1, Name: "vr", Protocol: "vless", Port: 443, Enabled: true, Tls: tlsRaw}
	site := NodeCert{Reality: NodeReality{SNI: "shop.example.jp", Server: "shop.example.jp", Port: 443}}
	self := NodeCert{Reality: NodeReality{SNI: "n1.example.com", Server: "127.0.0.1", Port: 34567}}

	if sni, hs, port := realityInbound(t, line, NodeCert{}); sni != "www.microsoft.com" || hs != "www.microsoft.com" || port != 8443 {
		t.Fatalf("没单独设:跟线路 %q %q %v", sni, hs, port)
	}
	if sni, hs, port := realityInbound(t, line, site); sni != "shop.example.jp" || hs != "shop.example.jp" || port != 443 {
		t.Fatalf("邻居站点: %q %q %v", sni, hs, port)
	}
	if sni, hs, port := realityInbound(t, line, self); sni != "n1.example.com" || hs != "127.0.0.1" || port != 34567 {
		t.Fatalf("偷自己: %q %q %v", sni, hs, port)
	}
	// 设得不全:不跟
	for _, half := range []NodeReality{{SNI: "x.example.jp"}, {SNI: "x.example.jp", Server: "127.0.0.1"}, {Server: "x.example.jp", Port: 443}} {
		if sni, hs, _ := realityInbound(t, line, NodeCert{Reality: half}); sni != "www.microsoft.com" || hs != "www.microsoft.com" {
			t.Fatalf("握手目标不全 %+v 时应当跟线路: %q %q", half, sni, hs)
		}
	}
	// 自定义地址都绑了服务器:照跟
	bound := line
	bound.Addrs = []byte(`[{"server":"a.example.net","node_id":2},{"server":"b.example.net","node_id":3}]`)
	if !RealityPerNode(bound) {
		t.Fatal("自定义地址都绑了服务器:跟服务器走")
	}
	if sni, _, _ := realityInbound(t, bound, site); sni != "shop.example.jp" {
		t.Fatalf("绑了服务器的自定义地址: %q", sni)
	}
	// 有一个没绑的:整条线路不跟
	loose := line
	loose.Addrs = []byte(`[{"server":"a.example.net","node_id":2},{"server":"lb.example.net"}]`)
	if RealityPerNode(loose) {
		t.Fatal("有没绑定服务器的自定义地址:不跟")
	}
	if sni, hs, port := realityInbound(t, loose, site); sni != "www.microsoft.com" || hs != "www.microsoft.com" || port != 8443 {
		t.Fatalf("没绑定服务器的自定义地址:仍用线路里填的 %q %q %v", sni, hs, port)
	}
	// 证书模式的线路和这件事无关
	certLine := model.Line{Id: 2, Name: "tr", Protocol: "trojan", Port: 8443, Enabled: true, Tls: []byte(`{"mode":"cert"}`)}
	if RealityPerNode(certLine) {
		t.Fatal("证书模式的线路不算")
	}
}
