package httpx

import (
	"net/url"
	"strings"
)

// originMatcher 判断请求 origin 是否命中白名单，支持精确匹配与子域通配。
// CORS 与登录回跳（return_to）共用同一套匹配逻辑，避免两处行为分叉。
//
// 支持的白名单写法：
//   - 精确 origin：https://note.x-rv.com
//   - 子域通配：  https://*.x-rv.com      （匹配 note.x-rv.com、a.b.x-rv.com）
//   - 带端口通配：http://*.localhost:5200 （匹配 app.localhost:5200）
//
// 匹配规则（失败一律 fail-closed）：
//   - scheme 必须一致：https://*.x-rv.com 不命中 http://note.x-rv.com；
//   - 通配只匹配「子域」：*.x-rv.com 不命中裸域 https://x-rv.com；
//   - 按域名标签边界比较：*.x-rv.com 不命中 https://evilx-rv.com，
//     也不命中 https://x-rv.com.evil.example（后缀必须顶到 host 末尾）；
//   - 端口必须一致（默认端口已归一化）：不命中 https://a.x-rv.com:8443；
//   - 非法条目（多星号、*.com 这类过宽写法、带 path/query/userinfo）直接忽略，
//     绝不在解析失败时退化成「全放行」。
type originMatcher struct {
	exact     map[string]struct{}
	wildcards []wildcardOrigin
	invalid   []string // 含 * 但解析失败的条目，供启动日志告警
}

type wildcardOrigin struct {
	scheme string
	suffix string // 形如 ".x-rv.com"，含前导点
	port   string // 已归一化，空表示默认端口
}

// newOriginMatcher 编译白名单。条目里的 path/query 会被忽略（与登录回跳白名单
// 的历史行为一致），只取 origin 部分。
func newOriginMatcher(entries []string) *originMatcher {
	m := &originMatcher{exact: make(map[string]struct{}, len(entries))}
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "*") {
			if w, ok := parseWildcardOrigin(entry); ok {
				m.wildcards = append(m.wildcards, w)
			} else {
				m.invalid = append(m.invalid, entry)
			}
			continue
		}
		if o := originOf(entry); o != "" {
			m.exact[o] = struct{}{}
		}
	}
	return m
}

// Match 判断一个请求 Origin 是否被允许。origin 需是完整 origin
// （scheme://host[:port]），匹配前统一归一化。
func (m *originMatcher) Match(origin string) bool {
	if m == nil {
		return false
	}
	normalized := originOf(origin)
	if normalized == "" {
		return false
	}
	if _, ok := m.exact[normalized]; ok {
		return true
	}
	if len(m.wildcards) == 0 {
		return false
	}

	u, err := url.Parse(normalized)
	if err != nil {
		return false
	}
	scheme := u.Scheme
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	for _, w := range m.wildcards {
		if w.scheme != scheme || w.port != port {
			continue
		}
		// suffix 带前导点，按标签边界比较：
		// "note.x-rv.com" 命中 ".x-rv.com"；"evilx-rv.com" 不命中。
		if strings.HasSuffix(host, w.suffix) && len(host) > len(w.suffix) {
			return true
		}
	}
	return false
}

// HasWildcard 报告是否配置了子域通配条目，供启动日志提示信任范围。
func (m *originMatcher) HasWildcard() bool {
	return m != nil && len(m.wildcards) > 0
}

// Invalid 返回含 * 但解析失败、已被忽略的条目，供启动日志告警。
// 这些条目一律不放行（fail-closed）。
func (m *originMatcher) Invalid() []string {
	if m == nil {
		return nil
	}
	return m.invalid
}

// parseWildcardOrigin 解析形如 https://*.x-rv.com[:port] 的条目。
// 只允许「*.域名」这一种通配位置：星号必须是 host 的最左一个完整标签。
func parseWildcardOrigin(entry string) (wildcardOrigin, bool) {
	if strings.Count(entry, "*") != 1 {
		return wildcardOrigin{}, false
	}
	u, err := url.Parse(entry)
	if err != nil || u.User != nil {
		return wildcardOrigin{}, false
	}
	// 只接受纯 origin：带 path/query/fragment 的条目一律判非法。
	if u.Path != "" && u.Path != "/" {
		return wildcardOrigin{}, false
	}
	if u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return wildcardOrigin{}, false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return wildcardOrigin{}, false
	}

	host := strings.ToLower(u.Host)
	port := u.Port()
	if port != "" {
		host = strings.TrimSuffix(host, ":"+port)
	}
	if !strings.HasPrefix(host, "*.") {
		return wildcardOrigin{}, false
	}
	suffix := strings.TrimSuffix(host[1:], ".")
	labels := strings.Split(strings.TrimPrefix(suffix, "."), ".")
	// 拒绝 *.com、*、*.x 这类过宽或无效写法：至少两级域名。
	if !strings.HasPrefix(suffix, ".") || len(labels) < 2 {
		return wildcardOrigin{}, false
	}
	for _, label := range labels {
		if label == "" {
			return wildcardOrigin{}, false
		}
	}
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	return wildcardOrigin{scheme: u.Scheme, suffix: suffix, port: port}, true
}
