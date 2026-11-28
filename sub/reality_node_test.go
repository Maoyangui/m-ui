package sub

import (
	"net/url"
	"strings"
	"testing"

	"github.com/Maoyangui/m-ui/database/model"
)

// 服务器有自己的 Reality 握手目标时,订阅里那台的节点带它的 SNI(链接、Clash 都一样);没设的那台仍是线路里填的。
// 中转入口跟出口那台;自定义地址绑了服务器的跟那台;线路里有没绑定服务器的自定义地址时整条线路都用线路里填的
// (和每台渲染入站是同一个判断,见 render.RealityPerNode)。
func TestRealitySNIFollowsNode(t *testing.T) {
	user := fullUser()
	entries := []Entry{
		{Name: "东京", Host: "198.51.100.1", NodeId: 1, Suffix: "-东京"},
		{Name: "大阪", Host: "198.51.100.2", NodeId: 2, Suffix: "-大阪", RealitySNI: "shop.example.jp"},
		{Name: "首尔", Host: "198.51.100.3", NodeId: 3, Suffix: "-首尔", RealitySNI: "n3.example.com"},
	}
	line := model.Line{Id: 5, Name: "vr", Protocol: "vless", Port: 443, Enabled: true, Tls: realityTLS}
	sniOf := func(l string) string {
		u, err := url.Parse(l)
		if err != nil {
			t.Fatal(err)
		}
		return u.Fragment + "=" + u.Query().Get("sni")
	}
	links := GenerateLinks(user, []model.Line{line}, entries)
	if len(links) != 3 {
		t.Fatalf("三台各一个节点: %v", links)
	}
	got := []string{sniOf(links[0]), sniOf(links[1]), sniOf(links[2])}
	want := []string{"vr-东京=www.microsoft.com", "vr-大阪=shop.example.jp", "vr-首尔=n3.example.com"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 个: got %s want %s", i+1, got[i], want[i])
		}
	}
	// Clash:servername 跟着
	y, err := BuildClash(user, []model.Line{line}, entries, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"servername: www.microsoft.com", "servername: shop.example.jp", "servername: n3.example.com"} {
		if strings.Count(y, s) != 1 {
			t.Fatalf("Clash 里应当正好有一个 %q:\n%s", s, y)
		}
	}

	// 中转入口:SNI 跟出口那台(连的是中转,TLS 在出口上终止)
	fw := line
	fw.Forwards = []byte(`[{"id":1,"via":1,"port":30001,"to":2},{"id":2,"host":"relay.example.net","port":30002,"to":1,"name":"外部"}]`)
	links = GenerateLinks(user, []model.Line{fw}, entries)
	bySNI := map[string]string{}
	for _, l := range links {
		u, _ := url.Parse(l)
		bySNI[u.Fragment] = u.Query().Get("sni")
	}
	if bySNI["vr-大阪-东京"] != "shop.example.jp" || bySNI["vr-东京-外部"] != "www.microsoft.com" {
		t.Fatalf("中转入口的 SNI 跟出口: %v", bySNI)
	}

	// 自定义地址都绑了服务器:各跟各的
	bound := line
	bound.Addrs = []byte(`[{"server":"a.example.net","remark":"-A","node_id":2},{"server":"b.example.net","remark":"-B","node_id":1}]`)
	links = GenerateLinks(user, []model.Line{bound}, entries)
	if len(links) != 2 || sniOf(links[0]) != "vr-A=shop.example.jp" || sniOf(links[1]) != "vr-B=www.microsoft.com" {
		t.Fatalf("绑了服务器的自定义地址: %v", links)
	}
	// 有一个没绑的:整条线路都用线路里填的(那个地址落到哪台上不知道)
	loose := line
	loose.Addrs = []byte(`[{"server":"a.example.net","remark":"-A","node_id":2},{"server":"lb.example.net","remark":"-LB"}]`)
	links = GenerateLinks(user, []model.Line{loose}, entries)
	if len(links) != 2 || sniOf(links[0]) != "vr-A=www.microsoft.com" || sniOf(links[1]) != "vr-LB=www.microsoft.com" {
		t.Fatalf("有没绑定服务器的自定义地址: %v", links)
	}
	// 证书模式的线路不受影响
	cert := model.Line{Id: 6, Name: "tr", Protocol: "trojan", Port: 8443, Enabled: true, Tls: []byte(`{"mode":"cert"}`)}
	for _, l := range GenerateLinks(user, []model.Line{cert}, []Entry{{Name: "大阪", Host: "198.51.100.2", SNI: "osaka.example.com", NodeId: 2, RealitySNI: "shop.example.jp"}}) {
		if u, _ := url.Parse(l); u.Query().Get("sni") != "osaka.example.com" {
			t.Fatalf("证书模式的线路 SNI 不该动: %s", l)
		}
	}
}
