// Package tlscert 负责「无域名、IP 直连 HTTPS」场景下的自签名证书：
// 若证书/私钥文件不存在则自动生成，SAN 写入 localhost、本机所有网卡 IPv4
// 以及配置里额外指定的 IP/域名（如公网 IP）——现代浏览器只认 SAN，
// 必须把访问用的 IP 写进去，否则会报 ERR_CERT_COMMON_NAME_INVALID。
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// EnsureSelfSigned 确保 certPath/keyPath 存在：两者都已存在则原样复用；
// 否则生成一张 10 年有效期的自签名证书，SAN 含 localhost + 本机 IPv4 + extraHosts。
// 返回是否新生成，以及证书里实际写入的主机清单（便于日志提示访问地址）。
func EnsureSelfSigned(certPath, keyPath string, extraHosts []string) (generated bool, hosts []string, err error) {
	if fileExists(certPath) && fileExists(keyPath) {
		return false, nil, nil
	}

	dnsNames := []string{"localhost"}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	for _, ip := range localIPv4() {
		ips = appendIPUnique(ips, ip)
	}
	for _, h := range extraHosts {
		if ip := net.ParseIP(h); ip != nil {
			ips = appendIPUnique(ips, ip)
		} else if h != "" {
			dnsNames = append(dnsNames, h)
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return false, nil, fmt.Errorf("生成私钥失败: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return false, nil, fmt.Errorf("生成证书序列号失败: %w", err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "scanfix self-signed", Organization: []string{"scanfix"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return false, nil, fmt.Errorf("签发证书失败: %w", err)
	}

	if err := writePEM(certPath, "CERTIFICATE", der, 0o644); err != nil {
		return false, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return false, nil, fmt.Errorf("序列化私钥失败: %w", err)
	}
	if err := writePEM(keyPath, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
		return false, nil, err
	}

	hosts = append(hosts, dnsNames...)
	for _, ip := range ips {
		hosts = append(hosts, ip.String())
	}
	return true, hosts, nil
}

func writePEM(path, blockType string, der []byte, perm os.FileMode) error {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建目录 %s 失败: %w", dir, err)
		}
	}
	buf := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, buf, perm); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", path, err)
	}
	return nil
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// localIPv4 枚举本机所有非回环、已启用网卡的 IPv4 地址。
func localIPv4() []net.IP {
	var out []net.IP
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			out = append(out, v4)
		}
	}
	return out
}

func appendIPUnique(list []net.IP, ip net.IP) []net.IP {
	for _, existing := range list {
		if existing.Equal(ip) {
			return list
		}
	}
	return append(list, ip)
}
