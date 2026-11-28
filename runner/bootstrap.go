package runner

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/Maoyangui/m-ui/acme"
	"github.com/Maoyangui/m-ui/certutil"
	"github.com/Maoyangui/m-ui/database"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/safe"
)

// 首次安装时一次设好管理员账号和 HTTPS(m-ui init,安装脚本在第一次起服务之前调):
//
//   - 管理员:用户名 / 密码都不给 = admin / admin(面板照旧提醒改);自己设了密码就不再提醒。
//   - HTTPS:默认给面板、代理面板、线路(数据面的默认证书)一张自签证书 —— 没有域名的机器从第一次打开就是 https。
//     给了域名的,先照样自签(面板一起来就是 https),第一次启动后在后台签正式证书,签下来四处(线路 / 面板 / 代理面板 / 订阅)
//     都换成它;签不下来就留着自签,原因记在 bootAcmeResult 里,安装脚本和证书页都看得到。
//   - 自签证书不用在订阅上:客户端拉订阅时要校验证书,自签的一律更新失败(和证书页「用于订阅 HTTPS」对自签默认不勾同一个理由)。
//
// 只用在全新的库上:已有库的面板、订阅地址都发出去了,不替人改。

const (
	BootTLSSelfSign = "selfsign"
	BootTLSACME     = "acme"
	BootTLSNone     = "none"

	// bootAcmeDomainKey 还没签的首装域名(签过一次就清掉,成不成都只试这一轮);bootAcmeResultKey 那一轮的结果:ok / 失败原因
	bootAcmeDomainKey = "bootAcmeDomain"
	bootAcmeResultKey = "bootAcmeResult"
)

// InitOptions m-ui init 的参数。
type InitOptions struct {
	AdminUser, AdminPass string   // 空 = admin / admin
	TLS                  string   // selfsign(默认)/ acme / none
	Domain, Email        string   // TLS = acme 时的域名和邮箱(邮箱可空)
	Hosts                []string // 自签证书里写的地址;空 = 探测到的公网 IP
}

// InitResult 设好之后的样子,安装脚本照着打印。
type InitResult struct {
	AdminUser   string
	DefaultPass bool     // 还是默认密码 admin
	TLS         string   // 实际用上的:selfsign / acme(先自签、启动后签)/ none
	Hosts       []string // 自签证书里的地址
	Fingerprint string   // 自签证书的 SHA-256 指纹(冒号分隔的大写十六进制),核对浏览器里看到的是不是这一张
	Domain      string
}

// ValidAdminName 管理员用户名:1~32 个字符,不能有空白和控制字符。
func ValidAdminName(s string) error {
	if s == "" || len([]rune(s)) > 32 {
		return errors.New("用户名要 1~32 个字符")
	}
	for _, c := range s {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return errors.New("用户名里不能有空格和控制字符")
		}
	}
	return nil
}

// Init 在一个还不存在的库上建库并按 o 设好。库已经在了就拒绝(升级、重装都不走这里)。
func Init(dbPath string, o InitOptions) (InitResult, error) {
	var res InitResult
	if _, err := os.Stat(dbPath); err == nil {
		return res, fmt.Errorf("数据库已经存在:%s(init 只用于首次安装;改密码用 m-ui passwd,证书在面板「证书」页)", dbPath)
	}
	o.AdminUser, o.Domain, o.Email = strings.TrimSpace(o.AdminUser), strings.ToLower(strings.TrimSpace(o.Domain)), strings.TrimSpace(o.Email)
	if o.AdminUser != "" {
		if err := ValidAdminName(o.AdminUser); err != nil {
			return res, err
		}
	}
	if o.AdminPass != "" && len(o.AdminPass) < 6 {
		return res, errors.New("密码至少 6 位")
	}
	switch o.TLS {
	case "":
		o.TLS = BootTLSSelfSign
	case BootTLSSelfSign, BootTLSNone:
	case BootTLSACME:
		if o.Domain == "" {
			return res, errors.New("签正式证书要给域名")
		}
		if acme.IsWildcard(o.Domain) || strings.ContainsAny(o.Domain, " /:") || !strings.Contains(o.Domain, ".") {
			return res, errors.New("域名格式不对:要一个具体的域名,如 hk.example.com(泛域名要在面板「证书」页用 DNS 验证签)")
		}
	default:
		return res, fmt.Errorf("不认识的 HTTPS 方式 %q(selfsign / acme / none)", o.TLS)
	}

	r, err := New(dbPath) // 建库、建表、建 admin / admin
	if err != nil {
		return res, err
	}
	defer database.Close(r.db)

	res.AdminUser, res.DefaultPass = "admin", true
	if o.AdminUser != "" || o.AdminPass != "" {
		var admin model.Admin
		if err := r.db.Order("id asc").First(&admin).Error; err != nil {
			return res, fmt.Errorf("读管理员失败: %w", err)
		}
		upd := map[string]interface{}{}
		if o.AdminUser != "" {
			upd["username"] = o.AdminUser
			res.AdminUser = o.AdminUser
		}
		if o.AdminPass != "" && o.AdminPass != "admin" {
			hash, err := hashPassword(o.AdminPass)
			if err != nil {
				return res, err
			}
			upd["password"] = hash
			res.DefaultPass = false
		}
		if len(upd) > 0 {
			if err := r.db.Model(&model.Admin{}).Where("id = ?", admin.Id).Updates(upd).Error; err != nil {
				return res, fmt.Errorf("保存管理员失败: %w", err)
			}
		}
		if !res.DefaultPass {
			if err := r.setSetting("adminDefault", "false"); err != nil {
				return res, err
			}
		}
	}

	res.TLS = o.TLS
	if o.TLS == BootTLSNone {
		return res, nil
	}
	hosts, fp, err := r.bootSelfSign(o.Hosts)
	if err != nil {
		// 自签不成(磁盘写不了……)不让安装失败:面板照旧用 http 起来,原因打出来
		res.TLS = BootTLSNone
		return res, fmt.Errorf("自签证书没生成(面板先用 http):%w", err)
	}
	res.Hosts, res.Fingerprint = hosts, fp
	if o.TLS == BootTLSACME {
		res.Domain = o.Domain
		if err := saveSettings(r.db, map[string]string{
			bootAcmeDomainKey: o.Domain, "acmeDomain": o.Domain, "acmeEmail": o.Email,
			"acmeMethod": acme.MethodHTTP, "acmeAutoRenew": "true",
		}); err != nil {
			return res, err
		}
	}
	return res, nil
}

// bootSelfSign 生成自签证书,用于线路默认证书和面板(代理面板跟面板同一张;不动订阅)。数据面和各监听都还没起,只写文件和设置。
// 返回证书里的地址和指纹。
func (r *Runner) bootSelfSign(hosts []string) ([]string, string, error) {
	if len(hosts) == 0 {
		hosts = r.autoCertHosts()
	}
	if len(hosts) == 0 { // 全新的库里还没有探测过公网 IP:现在测一次,测不到(出不去网)就先写 localhost,证书照样能用
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		v4, v6 := acme.PublicIPs(ctx)
		cancel()
		for _, ip := range []string{v4, v6} {
			if ip != "" {
				hosts = append(hosts, ip)
			}
		}
	}
	if len(hosts) == 0 {
		hosts = []string{"localhost"}
	}
	certFile, keyFile := r.storedPaths(SelfSignedName)
	if err := certutil.GenerateSelfSigned(hosts, certFile, keyFile, 3650); err != nil {
		return nil, "", err
	}
	if err := r.saveCertRow(model.Cert{Name: SelfSignedName, Source: "selfsign", CertFile: certFile, KeyFile: keyFile}); err != nil {
		return nil, "", err
	}
	if err := saveSettings(r.db, map[string]string{
		"certFile": certFile, "keyFile": keyFile, "certSource": "selfsign",
		"webCertFile": certFile, "webKeyFile": keyFile, // 代理面板没单独设证书时跟面板用同一张(web 层),不用另写
	}); err != nil {
		return nil, "", fmt.Errorf("保存证书设置失败: %w", err)
	}
	return hosts, certFingerprint(certFile), nil
}

// certFingerprint 证书文件第一张证书的 SHA-256 指纹,写成浏览器里看到的样子(AB:CD:…);读不出来返回空。
func certFingerprint(certFile string) string {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return ""
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return ""
	}
	sum := sha256.Sum256(block.Bytes)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(h)/2)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// BootStatus 首装时那张域名证书签得怎么样了(m-ui init-status 打印):
// pending = 还在签(或还没开始);ok;failed + 原因;none = 首装时没要域名证书。
func BootStatus(dbPath string) (state, detail string, err error) {
	db, err := database.Open(dbPath)
	if err != nil {
		return "", "", err
	}
	defer database.Close(db)
	get := func(k string) string {
		var row model.Setting
		if db.Where("key = ?", k).First(&row).Error != nil {
			return ""
		}
		return row.Value
	}
	if get(bootAcmeDomainKey) != "" {
		return "pending", get(bootAcmeDomainKey), nil
	}
	switch v := get(bootAcmeResultKey); {
	case v == "":
		return "none", "", nil
	case v == "ok":
		return "ok", get("acmeDomain"), nil
	default:
		return "failed", v, nil
	}
}

// bootIssue 首装时要了域名证书的:面板起来以后在后台签这一次,四处都用上;成不成都只试这一轮(失败的原因留着,
// 之后在证书页重新签)。HTTP 验证要 80 端口从公网连得进来、域名已经解析到这台。
func (r *Runner) bootIssue() {
	domain := strings.TrimSpace(r.setting(bootAcmeDomainKey))
	if domain == "" {
		return
	}
	safe.Go("runner.bootIssue", func() {
		time.Sleep(3 * time.Second) // 让面板、订阅先起稳
		logger.Info("首次安装:给 ", domain, " 签正式证书(HTTP 验证)")
		err := r.runIssue(IssueRequest{Domain: domain, Method: acme.MethodHTTP, AutoRenew: true,
			Targets: CertTargets{Lines: true, Panel: true, Sub: true}})
		result := "ok"
		if err != nil {
			result = err.Error()
			logger.Warning("首次安装的域名证书没签下来(先用自签证书,之后可以在面板「证书」页重新签): ", err)
		} else {
			logger.Info("首次安装的域名证书已签发,线路 / 面板 / 代理面板 / 订阅都已用上")
		}
		if err := r.SetSettings(map[string]string{bootAcmeDomainKey: "", bootAcmeResultKey: result}); err != nil {
			logger.Warning("记录首装证书结果失败: ", err)
		}
	})
}
