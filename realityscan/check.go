package realityscan

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strconv"
	"time"
)

// Check 真连一次握手目标:TCP + TLS 1.3 握手,只给 X25519,要协商出 h2,证书要对得上域名。
// dialAddr 为空 = 连 server:port;偷自己时连的是本机回环上的站点(dialAddr = 127.0.0.1:端口),SNI 仍是 server。
// 返回握手耗时和没过的原因代码:connect(连不上 / 超时)、tls13、h2、cert;过了为空。
func Check(ctx context.Context, server string, port int, dialAddr string, roots *x509.CertPool) (ms int, code string) {
	return checkWith(ctx, (&net.Dialer{}).DialContext, server, port, dialAddr, roots)
}

func checkWith(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error), server string, port int, dialAddr string, roots *x509.CertPool) (ms int, code string) {
	if dialAddr == "" {
		dialAddr = net.JoinHostPort(server, strconv.Itoa(port))
	}
	start := time.Now()
	raw, err := dial(ctx, "tcp", dialAddr)
	if err != nil {
		return 0, "connect"
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{
		ServerName: server, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2", "http/1.1"},
		CurvePreferences: []tls.CurveID{tls.X25519}, RootCAs: roots,
	})
	if err := conn.HandshakeContext(ctx); err != nil {
		var verr *tls.CertificateVerificationError
		switch {
		case ctx.Err() != nil: // 超时不是对方不支持
			return 0, "connect"
		case errors.As(err, &verr):
			return 0, "cert"
		default:
			return 0, "tls13"
		}
	}
	ms = int(time.Since(start).Milliseconds())
	if conn.ConnectionState().NegotiatedProtocol != "h2" {
		return ms, "h2"
	}
	return ms, ""
}
