package config

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type LDAPConfig struct {
	AllowPlaintext bool   `yaml:"allow_plaintext,omitempty" json:"allow_plaintext"`
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	URL            string `yaml:"url" json:"url"`
	BaseDN         string `yaml:"base_dn" json:"base_dn"`
	BindDN         string `yaml:"bind_dn" json:"bind_dn"`
	BindPassword   string `yaml:"bind_password" json:"-"`
	UserAttribute  string `yaml:"user_attribute" json:"user_attribute"`
}

var ldapAttributePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`)

func (c LDAPConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "ldap" && u.Scheme != "ldaps") ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("LDAP 地址须为 ldap:// 或 ldaps://，且只包含主机和可选端口")
	}
	if c.AllowPlaintext && u.Scheme != "ldap" {
		return errors.New("允许明文 LDAP 时，地址须使用 ldap://")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return errors.New("LDAP 端口无效")
		}
	}
	if strings.TrimSpace(c.BaseDN) == "" || strings.TrimSpace(c.BindDN) == "" || c.BindPassword == "" {
		return errors.New("启用 LDAP 需要搜索 Base DN、绑定账号 DN 和绑定密码")
	}
	if !ldapAttributePattern.MatchString(c.UserAttribute) {
		return errors.New("LDAP 登录属性格式无效")
	}
	return nil
}
