package normalize

import "strings"

// disposableEmailDomains 是内置的一次性/临时邮箱域名清单（2026-12-20 批量注册
// 事件后引入，euploading.com 即来自该批攻击）。命中即拒绝发码与注册。
//
// 取舍：内置清单只收「明确以一次性邮箱为业务」的域名，不收 gmail/qq 等正常域；
// 误伤风险低。追加用 DAUTH_EMAIL_BLOCKED_DOMAINS（与内置取并集）。清单不是治本
// （攻击者可换域名），治本靠发码 CAPTCHA + 全局熔断，黑名单是低成本的第一道摩擦。
var disposableEmailDomains = map[string]struct{}{
	"euploading.com":      {},
	"mailinator.com":      {},
	"guerrillamail.com":   {},
	"guerrillamail.info":  {},
	"sharklasers.com":     {},
	"grr.la":              {},
	"10minutemail.com":    {},
	"10minutemail.net":    {},
	"tempmail.com":        {},
	"temp-mail.org":       {},
	"temp-mail.io":        {},
	"dispostable.com":     {},
	"yopmail.com":         {},
	"yopmail.net":         {},
	"getnada.com":         {},
	"nada.email":          {},
	"throwawaymail.com":   {},
	"fakeinbox.com":       {},
	"maildrop.cc":         {},
	"trashmail.com":       {},
	"trashmail.de":        {},
	"mytemp.email":        {},
	"emailondeck.com":     {},
	"mohmal.com":          {},
	"tempinbox.com":       {},
	"mailnesia.com":       {},
	"spamgourmet.com":     {},
	"mintemail.com":       {},
	"burnermail.io":       {},
	"inboxbear.com":       {},
	"tmpmail.org":         {},
	"tmpmail.net":         {},
	"linshiyouxiang.net":  {},
	"bccto.me":            {},
	"chacuo.net":          {},
	"mail-temp.com":       {},
	"emailfake.com":       {},
	"generator.email":     {},
	"mailcatch.com":       {},
	"getairmail.com":      {},
	"airmail.cc":          {},
	"courriel.fr.nf":      {},
	"jetable.org":         {},
	"nomail.xl.cx":        {},
	"armyspy.com":         {},
	"cuvox.de":            {},
	"dayrep.com":          {},
	"einrot.com":          {},
	"fleckens.hu":         {},
	"gustr.com":           {},
	"jourrapide.com":      {},
	"rhyta.com":           {},
	"superrito.com":       {},
	"teleworm.us":         {},
}

// EmailDomainBlocked 判断邮箱域名是否命中一次性邮箱黑名单（内置 + 追加）。
// 匹配根域及其子域（mail.euploading.com 同样命中）。email 须已规范化（小写）。
func EmailDomainBlocked(email string, extra []string) bool {
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return false
	}
	domain := email[at+1:]
	if _, ok := disposableEmailDomains[domain]; ok {
		return true
	}
	for d := range disposableEmailDomains {
		if strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	for _, d := range extra {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" {
			continue
		}
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	return false
}
