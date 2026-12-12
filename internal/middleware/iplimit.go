package middleware

import (
	"net"
	"net/http"
	"strings"
)

func parseCIDRs(cidrs []string) []*net.IPNet {
	var nets []*net.IPNet
	for _, cidr := range cidrs {
		cidr = strings.TrimSpace(cidr)
		if cidr == "" {
			continue
		}
		if !strings.Contains(cidr, "/") {
			if ip := net.ParseIP(cidr); ip != nil && ip.To4() != nil {
				cidr += "/32"
			} else {
				cidr += "/128"
			}
		}
		if _, ipNet, err := net.ParseCIDR(cidr); err == nil {
			nets = append(nets, ipNet)
		}
	}
	return nets
}

// IPWhitelist IP
func IPWhitelist(allowedCIDRs, trustedProxyCIDRs []string) func(http.Handler) http.Handler {
	allowedNets := parseCIDRs(allowedCIDRs)
	trustedProxies := parseCIDRs(trustedProxyCIDRs)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(allowedNets) > 0 {
				clientIP := getClientIP(r, trustedProxies)

				if !isTrusted(clientIP, allowedNets) {
					http.Error(w, "Forbidden: IP not allowed", http.StatusForbidden)
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

func getClientIP(r *http.Request, trustedProxies []*net.IPNet) net.IP {
	remoteIPStr, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteIPStr = r.RemoteAddr
	}
	remoteIP := net.ParseIP(remoteIPStr)

	if !isTrusted(remoteIP, trustedProxies) {
		return remoteIP
	}

	xff := r.Header.Get("X-Forwarded-For")
	if xff != "" {
		ips := strings.Split(xff, ",")
		for i := len(ips) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.TrimSpace(ips[i]))
			if ip != nil && !isTrusted(ip, trustedProxies) {
				return ip
			}
		}
	}

	return remoteIP
}

func isTrusted(ip net.IP, trustedNets []*net.IPNet) bool {
	if len(trustedNets) == 0 {
		return true
	}
	if ip == nil {
		return false
	}
	for _, ipNet := range trustedNets {
		if ipNet.Contains(ip) {
			return true
		}
	}
	return false
}
