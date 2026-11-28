package runner

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/Maoyangui/m-ui/camo"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/realityscan"
	"github.com/Maoyangui/m-ui/render"
	"github.com/Maoyangui/m-ui/safe"
)

// ---- 这台服务器自己的 Reality 握手目标(model.Node.RealityMode / RealitySite,用户 2026-11-29)----
//
// 以前 Reality 线路的握手目标只有线路里填的那一个(默认大厂域名),部署到哪台都一样:SNI 写着 www.microsoft.com,
// 地址却在一家不相干的机房。现在每台服务器可以有自己的:
//   邻居站点(site):扫这台所在的网段,挑一个 443 上有正经证书的站点 —— SNI 指向的地址和这台在同一段;
//   偷自己(self):这台有正式的域名证书时,SNI 就用自己的域名,握手转到本机只听回环的一个 HTTPS 站(页面伪装那套站点)。
//     直接拿浏览器打开线路的端口,看到的就是一个证书正确的普通网站。
// 主机在服务器页设、随快照下发;这台渲染入站时按它(见 render.inboundBase),主机出订阅时按它给 SNI(见 sub.realitySNI)。

const realitySelfPortKey = "realitySelfPort" // 偷自己那个回环站点的端口(第一次用时挑一个空的记下,之后固定)

// nodeRealityOf 本机这一行里设的握手目标 → 渲染入站用的样子。偷自己而端口还没定(没起过)时返回空,入站先跟线路。
func nodeRealityOf(db *gorm.DB, get func(string) string) render.NodeReality {
	var n model.Node
	if err := db.Where("is_local = ?", true).Limit(1).Find(&n).Error; err != nil {
		return render.NodeReality{}
	}
	sni := n.RealitySNI()
	if sni == "" {
		return render.NodeReality{}
	}
	if n.RealityMode == "self" {
		port, _ := strconv.Atoi(strings.TrimSpace(get(realitySelfPortKey)))
		if port <= 0 || port > 65535 {
			return render.NodeReality{}
		}
		return render.NodeReality{SNI: sni, Server: "127.0.0.1", Port: port}
	}
	return render.NodeReality{SNI: sni, Server: sni, Port: 443}
}

// selfSteal 偷自己用的回环 HTTPS 站。
type selfSteal struct {
	mu      sync.Mutex
	srv     *http.Server
	ln      net.Listener
	certs   camoCerts
	site    http.Handler // 没开页面伪装时给的站点(同一套生成器、同一个种子,一周一换内容)
	siteKey string
}

// selfStealSync 本机设成了偷自己:把回环上的 HTTPS 站开起来(没定过端口就挑一个空的记下);不是就关掉。
// 每次渲染配置之前调(见 nodeCert):入站里写着的端口一定已经有人在听。
func (r *Runner) selfStealSync() {
	var n model.Node
	r.db.Where("is_local = ?", true).Limit(1).Find(&n)
	want := n.RealityMode == "self" && n.RealitySNI() != ""
	s := &r.selfSteal
	s.mu.Lock()
	defer s.mu.Unlock()
	if !want {
		if s.srv != nil {
			_ = s.ln.Close()
			_ = s.srv.Close()
			s.srv, s.ln = nil, nil
		}
		return
	}
	s.certs.update(r.camoCertFiles()) // 证书清单变了(续期换了文件名、加了证书)跟着换;续期后的同名文件它自己会重读
	if s.srv != nil {
		return
	}
	port, _ := strconv.Atoi(strings.TrimSpace(r.setting(realitySelfPortKey)))
	var ln net.Listener
	var err error
	if port > 0 && port <= 65535 {
		ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	}
	if ln == nil { // 没定过,或者记下的那个被别的程序占了:换一个
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			logger.Warning("Reality 偷自己:本机的站点起不来,这台的 Reality 线路先跟线路里填的握手目标: ", err)
			return
		}
	}
	got := ln.Addr().(*net.TCPAddr).Port
	if got != port {
		if err := r.setSetting(realitySelfPortKey, strconv.Itoa(got)); err != nil {
			logger.Warning("Reality 偷自己:记不下站点的端口: ", err)
			_ = ln.Close()
			return
		}
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(r.selfStealServe),
		TLSConfig:         &tls.Config{GetCertificate: s.certs.get, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}},
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16 << 10,
		ErrorLog: log.New(io.Discard, "", 0), // 握手被探测打断之类的不进日志
	}
	s.srv, s.ln = srv, ln
	safe.Go("runner.selfSteal", func() { _ = srv.ServeTLS(ln, "", "") })
	logger.Info("Reality 偷自己:握手转到本机的站点 127.0.0.1:", got)
}

// selfStealServe 开着页面伪装就是那个站(管理员挑的模板 / 跳转);没开也给一个同样生成出来的站 —— 握手目标后面总得是个像样的网站。
func (r *Runner) selfStealServe(w http.ResponseWriter, req *http.Request) {
	if h := r.camoSource(); h != nil {
		h.ServeHTTP(w, req)
		return
	}
	now := time.Now()
	seed := r.camoSeed()
	key := strconv.FormatUint(seed, 16) + "|" + strconv.FormatInt(camo.WeekOf(now).Unix(), 10)
	s := &r.selfSteal
	s.mu.Lock()
	if s.site == nil || s.siteKey != key {
		s.site, s.siteKey = camo.Build("", seed, now, nil), key
	}
	h := s.site
	s.mu.Unlock()
	h.ServeHTTP(w, req)
}

func (r *Runner) selfStealClose() {
	s := &r.selfSteal
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		_ = s.ln.Close()
		_ = s.srv.Close()
		s.srv, s.ln = nil, nil
	}
}

// RealitySelf 这台能不能偷自己:线路默认证书是不是一张受信任、没过期、带域名的证书。
type RealitySelf struct {
	OK     bool   `json:"ok"`
	Domain string `json:"domain,omitempty"`
	Why    string `json:"why,omitempty"` // nocert(没有证书)/ selfsigned(自签)/ expired(过期)/ nodomain(证书上没有域名)
}

// RealitySelfState 看本机的线路默认证书。域名:证书盖得住面板域名(这台的域名)就用它,否则用证书上第一个具体的名字;
// 只有泛域名时用 www.<域>。
func (r *Runner) RealitySelfState() RealitySelf {
	var def *model.CertBrief
	briefs := r.CertBriefs()
	for i := range briefs {
		if briefs[i].Default {
			def = &briefs[i]
			break
		}
	}
	if def == nil {
		return RealitySelf{Why: "nocert"}
	}
	if def.SelfSigned {
		return RealitySelf{Why: "selfsigned"}
	}
	if def.NotAfter > 0 && def.NotAfter < time.Now().Unix() {
		return RealitySelf{Why: "expired"}
	}
	own := strings.ToLower(strings.TrimSpace(r.setting("webDomain")))
	var first, wild string
	for _, d := range def.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if strings.HasPrefix(d, "*.") {
			if own != "" && strings.HasSuffix(own, d[1:]) && !strings.Contains(strings.TrimSuffix(own, d[1:]), ".") {
				return RealitySelf{OK: true, Domain: own} // 泛域名盖得住这台自己的域名
			}
			if wild == "" {
				wild = "www." + d[2:]
			}
			continue
		}
		if d == own && own != "" {
			return RealitySelf{OK: true, Domain: own}
		}
		if first == "" && realityscan.UsableDomainLoose(d) {
			first = d
		}
	}
	if first == "" {
		first = wild
	}
	if first == "" {
		return RealitySelf{Why: "nodomain"}
	}
	return RealitySelf{OK: true, Domain: first}
}

// ---- 看护:握手目标还通不通 ----
// 握手目标一挂(邻居站点下线、换了证书;偷自己的那张证书过期、被换成对不上域名的),这台上跟着它的 Reality 线路就全连不上,
// 而数据面本身照常「运行中」。每台每 20 分钟自己连一次,连续两次不过才报(一次抖动不算),随报告带给主机,服务器页标出来。

const (
	realityWatchEvery = 20 * time.Minute
	realityWatchFails = 2
)

type realityWatch struct {
	mu    sync.Mutex
	key   string // 上次看的是哪个目标(模式|域名|端口):换了目标从头数
	fails int
	err   string // 报给主机的原因代码(connect / tls13 / h2 / cert);空 = 正常或还没数够
}

// realityCheckFn 测试里替换。
var realityCheckFn = realityscan.Check

// RealityError 这台自己的握手目标现在连不上的原因代码;空 = 正常(或没单独设)。
func (r *Runner) RealityError() string {
	w := &r.realityWatch
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

// realityWatchOnce 连一次本机设的握手目标,记下结果。
func (r *Runner) realityWatchOnce() {
	nr := nodeRealityOf(r.db, r.setting)
	w := &r.realityWatch
	if nr.SNI == "" {
		w.mu.Lock()
		w.key, w.fails, w.err = "", 0, ""
		w.mu.Unlock()
		return
	}
	key := nr.SNI + "|" + nr.Server + "|" + strconv.Itoa(nr.Port)
	dial := ""
	if nr.Server == "127.0.0.1" { // 偷自己:连本机回环上的站点,SNI 是自己的域名
		dial = net.JoinHostPort(nr.Server, strconv.Itoa(nr.Port))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_, code := realityCheckFn(ctx, nr.SNI, nr.Port, dial, nil)
	cancel()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.key != key {
		w.key, w.fails, w.err = key, 0, ""
	}
	if code == "" {
		if w.err != "" {
			logger.Info("Reality 握手目标 ", nr.SNI, " 恢复了")
		}
		w.fails, w.err = 0, ""
		return
	}
	w.fails++
	if w.fails >= realityWatchFails && w.err != code {
		logger.Warning("Reality 握手目标 ", nr.SNI, " 连续 ", w.fails, " 次没过检测(", code, "):这台上跟着它的 Reality 线路现在连不上,请在主机的服务器页给这台换一个")
		w.err = code
	}
}

func (r *Runner) realityWatchLoop(stop <-chan struct{}) {
	first := time.NewTimer(90 * time.Second) // 让数据面和偷自己的站点先起来
	defer first.Stop()
	select {
	case <-first.C:
	case <-stop:
		return
	}
	r.realityWatchOnce()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	last, lastKey := time.Now(), ""
	for {
		select {
		case <-t.C:
			// 每分钟看一眼目标换没换(换了马上测,不等 20 分钟);没换的到点才测。没过的时候每 2 分钟复测:尽快下结论,恢复了也尽快清掉
			nr := nodeRealityOf(r.db, r.setting)
			key := nr.SNI + "|" + nr.Server + "|" + strconv.Itoa(nr.Port)
			w := &r.realityWatch
			w.mu.Lock()
			failing := w.fails > 0
			w.mu.Unlock()
			if key != lastKey || time.Since(last) >= realityWatchEvery || (failing && time.Since(last) >= 2*time.Minute) {
				r.realityWatchOnce()
				last, lastKey = time.Now(), key
			}
		case <-stop:
			return
		}
	}
}

// ---- 扫邻居 ----

// RealityScanState 一次扫描的进度和结果(只在内存里:重启就没了,要用再扫)。
type RealityScanState struct {
	Running    bool                    `json:"running"`
	Wide       bool                    `json:"wide"` // 扫的是更大的一段(/22)
	At         int64                   `json:"at"`   // 结束的时间;0 = 还没扫过
	Total      int                     `json:"total"`
	Done       int                     `json:"done"`
	Open       int                     `json:"open"`
	Error      string                  `json:"error,omitempty"`
	Candidates []realityscan.Candidate `json:"candidates"`
}

type realityScan struct {
	mu     sync.Mutex
	st     RealityScanState
	cancel context.CancelFunc
}

// realityScanFn 测试里替换。
var realityScanFn = realityscan.Scan

// RealityScanStart 开始扫本机所在的网段(已经在扫就不重复开)。wide = 扫 /22(默认 /24:候选太少时再放大)。
func (r *Runner) RealityScanStart(wide bool) error {
	ip, err := netip.ParseAddr(strings.TrimSpace(r.setting("publicIp")))
	if err != nil || !ip.Unmap().Is4() {
		return realityscan.ErrNoIPv4
	}
	s := &r.realityScan
	s.mu.Lock()
	if s.st.Running {
		s.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	s.st = RealityScanState{Running: true, Wide: wide, Candidates: []realityscan.Candidate{}}
	s.cancel = cancel
	s.mu.Unlock()
	bits := 24
	if wide {
		bits = 22
	}
	safe.Go("runner.realityScan", func() {
		defer cancel()
		res, err := realityScanFn(ctx, ip, bits, realityscan.Options{OnProgress: func(p realityscan.Progress) {
			s.mu.Lock()
			s.st.Total, s.st.Done, s.st.Open = p.Total, p.Done, p.Open
			s.mu.Unlock()
		}})
		s.mu.Lock()
		s.st.Running, s.st.At = false, time.Now().Unix()
		if err != nil {
			s.st.Error = err.Error()
			if errors.Is(err, context.DeadlineExceeded) {
				s.st.Error = "扫描超时"
			}
		}
		if res != nil {
			s.st.Candidates = res
		}
		s.mu.Unlock()
		logger.Info("Reality 邻居站点扫描结束:", len(res), " 个候选")
	})
	return nil
}

// RealityScan 现在的扫描进度 / 上一次的结果。
func (r *Runner) RealityScan() RealityScanState {
	s := &r.realityScan
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	if st.Candidates == nil {
		st.Candidates = []realityscan.Candidate{}
	} else {
		st.Candidates = append([]realityscan.Candidate(nil), st.Candidates...)
	}
	return st
}
