// tlscert 自签名证书测试：签发（SAN 含指定 hosts + 本机 IP）、复用、x509 解析验证。
package tlscert_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"scanfix/internal/tlscert"
)

// parseCert 读 PEM 证书文件并解析。
func parseCert(t *testing.T, certPath string) *x509.Certificate {
	t.Helper()
	b, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "CERTIFICATE" {
		t.Fatalf("证书 PEM 格式错误: %s", certPath)
	}
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		t.Fatalf("x509 解析失败: %v", err)
	}
	return cert
}

func hasDNS(cert *x509.Certificate, name string) bool {
	for _, d := range cert.DNSNames {
		if d == name {
			return true
		}
	}
	return false
}

func hasIP(cert *x509.Certificate, ip string) bool {
	want := net.ParseIP(ip)
	for _, v := range cert.IPAddresses {
		if v.Equal(want) {
			return true
		}
	}
	return false
}

// TestEnsureSelfSignedGenerate 首次签发：generated=true，SAN 含 localhost/回环/指定 IP/指定域名/本机网卡 IP，
// 证书能被 x509 解析（有效期约 10 年、CA、ServerAuth），私钥文件权限 0600。
func TestEnsureSelfSignedGenerate(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "sub", "server.crt") // 子目录不存在：writePEM 应自动建目录
	keyPath := filepath.Join(dir, "sub", "server.key")

	generated, hosts, err := tlscert.EnsureSelfSigned(certPath, keyPath, []string{"203.0.113.10", "scanfix.internal", ""})
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if !generated {
		t.Error("首次签发 generated 应为 true")
	}
	// 返回的主机清单应含 localhost 与指定 hosts（空串被忽略）
	for _, want := range []string{"localhost", "203.0.113.10", "scanfix.internal"} {
		found := false
		for _, h := range hosts {
			if h == want {
				found = true
			}
		}
		if !found {
			t.Errorf("hosts 应含 %q: %v", want, hosts)
		}
	}

	cert := parseCert(t, certPath)
	if !hasDNS(cert, "localhost") {
		t.Errorf("SAN 应含 localhost: %v", cert.DNSNames)
	}
	if !hasDNS(cert, "scanfix.internal") {
		t.Errorf("SAN 应含 scanfix.internal: %v", cert.DNSNames)
	}
	if !hasIP(cert, "127.0.0.1") || !hasIP(cert, "::1") {
		t.Errorf("SAN 应含回环地址: %v", cert.IPAddresses)
	}
	if !hasIP(cert, "203.0.113.10") {
		t.Errorf("SAN 应含指定公网 IP: %v", cert.IPAddresses)
	}
	// 本机所有非回环网卡 IPv4 都应写入 SAN
	if ifs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range ifs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip != nil && !ip.IsLoopback() && ip.To4() != nil {
				if !hasIP(cert, ip.String()) {
					t.Errorf("SAN 缺少本机网卡 IP %s: %v", ip, cert.IPAddresses)
				}
			}
		}
	}
	if !cert.IsCA {
		t.Error("自签名根证书 IsCA 应为 true")
	}
	if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("ExtKeyUsage 应为 ServerAuth: %v", cert.ExtKeyUsage)
	}
	if d := time.Until(cert.NotAfter); d < 9*365*24*time.Hour {
		t.Errorf("有效期应约 10 年，剩余 %v", d)
	}
	if cert.Subject.CommonName != "scanfix self-signed" {
		t.Errorf("CN 不符: %q", cert.Subject.CommonName)
	}
	// 私钥权限 0600（凭证卫生）
	ki, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := ki.Mode().Perm(); perm != 0o600 {
		t.Errorf("私钥权限应为 0600，实际 %o", perm)
	}
	// 证书与私钥配对可用（tls 加载）
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		t.Errorf("证书/私钥配对加载失败: %v", err)
	}
}

// TestEnsureSelfSignedReuse 证书/私钥都已存在时原样复用：generated=false，文件内容不变。
func TestEnsureSelfSignedReuse(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")

	if _, _, err := tlscert.EnsureSelfSigned(certPath, keyPath, nil); err != nil {
		t.Fatal(err)
	}
	certBefore, _ := os.ReadFile(certPath)
	keyBefore, _ := os.ReadFile(keyPath)

	generated, hosts, err := tlscert.EnsureSelfSigned(certPath, keyPath, []string{"1.2.3.4"})
	if err != nil {
		t.Fatal(err)
	}
	if generated {
		t.Error("已存在时应复用，generated 应为 false")
	}
	if hosts != nil {
		t.Errorf("复用时 hosts 应为 nil，实际 %v", hosts)
	}
	certAfter, _ := os.ReadFile(certPath)
	keyAfter, _ := os.ReadFile(keyPath)
	if string(certBefore) != string(certAfter) || string(keyBefore) != string(keyAfter) {
		t.Error("复用不应改写证书/私钥文件")
	}
}

// TestEnsureSelfSignedHalfMissing 只有证书没有私钥时应重新签发（不复用半个对）。
func TestEnsureSelfSignedHalfMissing(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")
	if _, _, err := tlscert.EnsureSelfSigned(certPath, keyPath, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	generated, _, err := tlscert.EnsureSelfSigned(certPath, keyPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !generated {
		t.Error("私钥缺失时应重新签发")
	}
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		t.Errorf("重签后证书/私钥应配对: %v", err)
	}
}
