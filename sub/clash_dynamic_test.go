package sub

import (
	"strings"
	"testing"

	"github.com/Maoyangui/m-ui/database/model"
	"gopkg.in/yaml.v3"
)

func TestClashDynamicPlaceholders(t *testing.T) {
	user := model.User{Name: "u", Credentials: []byte(`{"hysteria2":{"password":"p"}}`)}
	lines := []model.Line{{Name: "本站", Protocol: "hysteria2", Port: 443, Enabled: true}}
	entries := []Entry{{Host: "1.2.3.4"}}
	tmpl := `proxy-groups:
  - name: 总选
    type: select
    proxies:
      - "{{LINE_GROUPS}}"
      - "{{EXT_GROUPS}}"
      - DIRECT
  - name: 全节点
    type: url-test
    url: http://www.gstatic.com/generate_204
    interval: 300
    proxies:
      - "{{ALL_PROXIES}}"
  - name: 仅外部组
    type: select
    proxies:
      - "{{EXT_GROUPS}}"
rules:
  - MATCH,总选
`
	external := []ExtItem{
		{
			Name: "机场A",
			Clash: []map[string]interface{}{
				{"name": "A-1", "type": "ss", "server": "9.9.9.9", "port": 1, "cipher": "aes-128-gcm", "password": "x"},
			},
		},
		{
			Name:    "备用",
			NoGroup: true,
			Clash: []map[string]interface{}{
				{"name": "B-1", "type": "ss", "server": "8.8.8.8", "port": 1, "cipher": "aes-128-gcm", "password": "x"},
			},
		},
	}

	res, err := BuildClashSub(user, lines, Options{
		Entries:            entries,
		ClashTmpl:          tmpl,
		ClashDefaultGroups: false,
		External:           external,
	})
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]interface{}
	if err := yaml.Unmarshal([]byte(res.Body), &root); err != nil {
		t.Fatalf("YAML 解析失败: %v\n%s", err, res.Body)
	}
	byName := map[string]map[string]interface{}{}
	for _, g := range root["proxy-groups"].([]interface{}) {
		m, _ := g.(map[string]interface{})
		byName[m["name"].(string)] = m
	}

	if got := strings.Join(stringList(byName["总选"]["proxies"]), ","); got != "本站,机场A,DIRECT" {
		t.Fatalf("总选 展开结果不对, 期望 本站,机场A,DIRECT, 实际 %s", got)
	}
	if got := strings.Join(stringList(byName["全节点"]["proxies"]), ","); got != "本站,A-1,B-1" {
		t.Fatalf("全节点 展开结果不对, 期望 本站,A-1,B-1, 实际 %s", got)
	}
	if got := strings.Join(stringList(byName["仅外部组"]["proxies"]), ","); got != "机场A" {
		t.Fatalf("仅外部组 展开结果不对, 期望 机场A, 实际 %s", got)
	}

	// 用户没有任何外部订阅时,只写了 {{EXT_GROUPS}} 的组自动兜底 DIRECT,不产生空组
	resEmpty, err := BuildClashSub(user, lines, Options{
		Entries:            entries,
		ClashTmpl:          tmpl,
		ClashDefaultGroups: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	var rootEmpty map[string]interface{}
	if err := yaml.Unmarshal([]byte(resEmpty.Body), &rootEmpty); err != nil {
		t.Fatal(err)
	}
	for _, g := range rootEmpty["proxy-groups"].([]interface{}) {
		m, _ := g.(map[string]interface{})
		if m["name"] == "仅外部组" {
			if got := strings.Join(stringList(m["proxies"]), ","); got != "DIRECT" {
				t.Fatalf("无外部订阅时 仅外部组 应兜底 DIRECT, 实际 %s", got)
			}
		}
	}
}

func TestClashExtGroupTypes(t *testing.T) {
	user := model.User{Name: "u", Credentials: []byte(`{"hysteria2":{"password":"p"}}`)}
	lines := []model.Line{{Name: "本站", Protocol: "hysteria2", Port: 443, Enabled: true}}
	entries := []Entry{{Host: "1.2.3.4"}}
	external := []ExtItem{
		{
			Name: "机场A",
			Clash: []map[string]interface{}{
				{"name": "A-1", "type": "ss", "server": "9.9.9.9", "port": 1, "cipher": "aes-128-gcm", "password": "x"},
				{"name": "A-2", "type": "ss", "server": "8.8.8.8", "port": 1, "cipher": "aes-128-gcm", "password": "x"},
			},
		},
	}

	for _, tc := range []struct {
		opt      string
		wantType string
		wantTol  bool
	}{
		{"", "select", false},
		{"fallback", "fallback", false},
		{"url-test", "url-test", true},
	} {
		res, err := BuildClashSub(user, lines, Options{
			Entries:            entries,
			ClashDefaultGroups: true,
			ClashExtGroupType:  tc.opt,
			External:           external,
		})
		if err != nil {
			t.Fatalf("opt=%q: %v", tc.opt, err)
		}
		var root map[string]interface{}
		if err := yaml.Unmarshal([]byte(res.Body), &root); err != nil {
			t.Fatal(err)
		}
		var found map[string]interface{}
		for _, g := range root["proxy-groups"].([]interface{}) {
			m, _ := g.(map[string]interface{})
			if m["name"] == "机场A" {
				found = m
				break
			}
		}
		if found == nil {
			t.Fatalf("opt=%q: 未找到 机场A 组", tc.opt)
		}
		if found["type"] != tc.wantType {
			t.Fatalf("opt=%q: 期望 type=%s, 实际 %v", tc.opt, tc.wantType, found["type"])
		}
		if tc.wantType != "select" {
			if found["url"] == nil || found["interval"] == nil {
				t.Fatalf("opt=%q: 自动切换组缺少 url/interval: %+v", tc.opt, found)
			}
		}
		_, hasTol := found["tolerance"]
		if hasTol != tc.wantTol {
			t.Fatalf("opt=%q: tolerance 存在性=%v, 期望 %v", tc.opt, hasTol, tc.wantTol)
		}
	}
}
