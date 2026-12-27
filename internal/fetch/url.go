package fetch

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

// ValidateURL 校验插件返回的下载地址：只允许 http/https，且（默认）不指向
// 环回、私网、链路本地或未指定地址，避免插件把宿主当作 SSRF 跳板。
func ValidateURL(ctx context.Context, raw string, allowPrivate bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("下载地址无效: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("不支持的下载协议 %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("下载地址缺少主机名")
	}
	if allowPrivate {
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if isPrivateAddr(ip.Unmap()) {
			return fmt.Errorf("%w %s", errPrivateAddress, host)
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("解析下载地址失败: %w", err)
	}
	for _, ip := range ips {
		if isPrivateAddr(ip.Unmap()) {
			return fmt.Errorf("%w %s (%s)", errPrivateAddress, host, ip)
		}
	}
	return nil
}

// cgnat 是运营商级 NAT 共享地址段（RFC 6598），部分云厂商的元数据服务在其中。
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func isPrivateAddr(ip netip.Addr) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() || cgnat.Contains(ip)
}

// NetworkDialer 在实际连接时复查IP，避免DNS解析结果在校验后变化。
func NetworkDialer(allowPrivate bool) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			addr, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if isPrivateAddr(addr.Addr().Unmap()) {
				return fmt.Errorf("%w %s", errPrivateAddress, addr.Addr())
			}
			return nil
		}
	}
	return dialer.DialContext
}
