package httpclient

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"orchids-api/internal/config"
)

func ProxyFunc(httpProxy, httpsProxy, user, pass string, bypass []string) func(*http.Request) (*url.URL, error) {
	httpProxy = strings.TrimSpace(httpProxy)
	httpsProxy = strings.TrimSpace(httpsProxy)
	user = strings.TrimSpace(user)
	pass = strings.TrimSpace(pass)

	parseProxy := func(raw string) (*url.URL, error) {
		u, err := config.ParseProxyURL(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy: %w", err)
		}
		return attachProxyCredentials(u, user, pass), nil
	}

	httpURL, httpErr := parseProxy(httpProxy)
	httpsURL, httpsErr := parseProxy(httpsProxy)
	if httpErr != nil {
		return func(*http.Request) (*url.URL, error) { return nil, httpErr }
	}
	if httpsErr != nil {
		return func(*http.Request) (*url.URL, error) { return nil, httpsErr }
	}
	useEnv := httpURL == nil && httpsURL == nil

	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		if shouldBypass(req.URL.Host, bypass) {
			return nil, nil
		}

		scheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
		isSecure := scheme == "https" || scheme == "wss"
		if isSecure {
			if httpsURL != nil {
				return httpsURL, nil
			}
			if httpURL != nil {
				return httpURL, nil
			}
		} else {
			if httpURL != nil {
				return httpURL, nil
			}
			if httpsURL != nil {
				return httpsURL, nil
			}
		}

		if useEnv {
			return http.ProxyFromEnvironment(req)
		}
		return nil, nil
	}
}

func DirectProxyFunc() func(*http.Request) (*url.URL, error) {
	return func(*http.Request) (*url.URL, error) { return nil, nil }
}

func ProxyFuncFromURL(proxyURL *url.URL, bypass []string) func(*http.Request) (*url.URL, error) {
	if proxyURL == nil {
		return DirectProxyFunc()
	}
	if _, err := config.ParseProxyURL(proxyURL.String()); err != nil {
		return func(*http.Request) (*url.URL, error) { return nil, err }
	}
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		if shouldBypass(req.URL.Host, bypass) {
			return nil, nil
		}
		return proxyURL, nil
	}
}

func attachProxyCredentials(u *url.URL, user, pass string) *url.URL {
	if u == nil {
		return nil
	}
	user = strings.TrimSpace(user)
	pass = strings.TrimSpace(pass)
	if user != "" && u.User == nil {
		u.User = url.UserPassword(user, pass)
	}
	return u
}

func ProxyURLFromConfig(cfg *config.Config) *url.URL {
	if cfg == nil || config.ValidateProxyConfig(cfg) != nil {
		return nil
	}
	if u, err := config.ParseProxyURL(cfg.ProxyURL); err == nil && u != nil {
		return attachProxyCredentials(u, cfg.ProxyUser, cfg.ProxyPass)
	}
	target := strings.TrimSpace(cfg.ProxyHTTP)
	if target == "" {
		target = strings.TrimSpace(cfg.ProxyHTTPS)
	}
	u, err := config.ParseProxyURL(target)
	if err != nil || u == nil {
		return nil
	}
	return attachProxyCredentials(u, cfg.ProxyUser, cfg.ProxyPass)
}

func ProxyFuncFromConfig(cfg *config.Config) func(*http.Request) (*url.URL, error) {
	if cfg == nil {
		return http.ProxyFromEnvironment
	}
	if err := config.ValidateProxyConfig(cfg); err != nil {
		return func(*http.Request) (*url.URL, error) { return nil, err }
	}
	if strings.TrimSpace(cfg.ProxyURL) != "" {
		proxyURL, err := config.ParseProxyURL(cfg.ProxyURL)
		if err != nil {
			return func(*http.Request) (*url.URL, error) { return nil, err }
		}
		return ProxyFuncFromURL(attachProxyCredentials(proxyURL, cfg.ProxyUser, cfg.ProxyPass), cfg.ProxyBypass)
	}
	if strings.TrimSpace(cfg.ProxyHTTP) != "" || strings.TrimSpace(cfg.ProxyHTTPS) != "" {
		return ProxyFunc(cfg.ProxyHTTP, cfg.ProxyHTTPS, cfg.ProxyUser, cfg.ProxyPass, cfg.ProxyBypass)
	}
	return DirectProxyFunc()
}

func shouldBypass(host string, bypass []string) bool {
	host = normalizeHost(host)
	if host == "" {
		return false
	}
	hostIP := net.ParseIP(host)

	for _, raw := range bypass {
		entry := normalizeHost(raw)
		if entry == "" {
			continue
		}
		if entry == "*" {
			return true
		}
		entry = strings.TrimPrefix(entry, "*.")
		if strings.Contains(entry, "/") {
			if hostIP == nil {
				continue
			}
			if _, cidr, err := net.ParseCIDR(entry); err == nil && cidr.Contains(hostIP) {
				return true
			}
			continue
		}
		if hostIP != nil {
			if ip := net.ParseIP(entry); ip != nil && ip.Equal(hostIP) {
				return true
			}
		}
		if host == entry || strings.HasSuffix(host, "."+entry) {
			return true
		}
	}
	return false
}

func normalizeHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			raw = u.Host
		}
	}
	if strings.Contains(raw, ":") {
		if host, _, err := net.SplitHostPort(raw); err == nil {
			raw = host
		} else {
			raw = strings.Trim(raw, "[]")
		}
	}
	raw = strings.TrimLeft(raw, ".")
	return strings.ToLower(strings.TrimSpace(raw))
}
