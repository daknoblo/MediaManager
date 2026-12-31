// Package auth decides who is making a request and what that account may do.
package auth

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"os"
	"strings"
)

// Modes selectable with MM_AUTH_MODE.
const (
	ModeAccess = "access" // Cloudflare Access, the default
	ModeDev    = "dev"    // fixed test account, loopback only
)

const accessSuffix = ".cloudflareaccess.com"

// Config is the sign-in configuration from the environment.
type Config struct {
	Mode         string
	ListenAddr   string
	ProgramAddr  string // for the HTTP interface and MCP, never published
	Issuer       string // https://<team>.cloudflareaccess.com
	Audience     string
	AdminEmail   string
	AllowedHosts []string
	DevEmail     string
	DevRole      string // admin, user, or "none" for a waiting account
	DevModules   string // of a user, such as "sort,wish"

	// Problems names the variables that are missing or unusable. Without a
	// complete configuration only the setup page is shown.
	Problems []string
}

// Ready reports whether requests can be authenticated.
func (c Config) Ready() bool {
	return c.Mode == ModeDev || (c.Issuer != "" && c.Audience != "")
}

// ConfigFromEnv reads the sign-in settings. It fails for settings that must not
// be silently replaced, such as a development mode reachable from outside.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	get := func(key string) string { return strings.TrimSpace(getenv(key)) }
	c := Config{
		Mode:        strings.ToLower(get("MM_AUTH_MODE")),
		ListenAddr:  get("MM_ADDR"),
		ProgramAddr: get("MM_API_ADDR"),
		Audience:    get("MM_ACCESS_AUD"),
		DevEmail:    get("MM_DEV_USER"),
		DevRole:     get("MM_DEV_ROLE"),
		DevModules:  get("MM_DEV_MODULES"),
	}
	for _, host := range strings.Split(get("MM_ALLOWED_HOSTS"), ",") {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			c.AllowedHosts = append(c.AllowedHosts, host)
		}
	}
	if email := get("MM_ADMIN_EMAIL"); email != "" {
		normalized, err := NormalizeEmail(email)
		if err != nil {
			c.Problems = append(c.Problems, "MM_ADMIN_EMAIL")
		}
		c.AdminEmail = normalized
	}

	switch c.Mode {
	case "", ModeAccess:
		c.Mode = ModeAccess
		if c.ListenAddr == "" {
			c.ListenAddr = ":8080"
		}
		if c.ProgramAddr == "" {
			c.ProgramAddr = ":8081"
		}
		issuer, err := teamURL(get("MM_ACCESS_TEAM_DOMAIN"))
		if err != nil {
			c.Problems = append(c.Problems, "MM_ACCESS_TEAM_DOMAIN")
		}
		c.Issuer = issuer
		if c.Audience == "" || strings.ContainsAny(c.Audience, " \t<>…") {
			c.Audience = ""
			c.Problems = append(c.Problems, "MM_ACCESS_AUD")
		}
	case ModeDev:
		if c.ListenAddr == "" {
			c.ListenAddr = "127.0.0.1:8080"
		}
		if c.ProgramAddr == "" {
			c.ProgramAddr = "127.0.0.1:8081"
		}
		for name, address := range map[string]string{"MM_ADDR": c.ListenAddr, "MM_API_ADDR": c.ProgramAddr} {
			host, _, err := net.SplitHostPort(address)
			if err != nil || !isLoopback(host) {
				return c, fmt.Errorf("auth: MM_AUTH_MODE=dev only listens on 127.0.0.1, not on %s=%q", name, address)
			}
		}
		if c.DevEmail == "" {
			c.DevEmail = "admin@example.com"
		}
		if c.DevRole == "" {
			c.DevRole = "admin"
			if c.DevModules != "" {
				c.DevRole = "user"
			}
		}
		if c.DevModules != "" && !strings.EqualFold(c.DevRole, "user") {
			return c, errors.New("auth: MM_DEV_MODULES needs MM_DEV_ROLE=user")
		}
		email, err := NormalizeEmail(c.DevEmail)
		if err != nil {
			return c, fmt.Errorf("auth: MM_DEV_USER: %w", err)
		}
		c.DevEmail = email
	default:
		return c, fmt.Errorf("auth: MM_AUTH_MODE must be %q or %q", ModeAccess, ModeDev)
	}
	// Pages for people and the entrance for programs must never share a port.
	_, people, err := net.SplitHostPort(c.ListenAddr)
	if err != nil {
		return c, fmt.Errorf("auth: MM_ADDR=%q is no listen address", c.ListenAddr)
	}
	_, programs, err := net.SplitHostPort(c.ProgramAddr)
	if err != nil || programs == people {
		return c, fmt.Errorf("auth: MM_API_ADDR=%q needs a port of its own", c.ProgramAddr)
	}
	return c, nil
}

// teamURL accepts "team", "team.cloudflareaccess.com" or the full URL.
func teamURL(value string) (string, error) {
	value = strings.ToLower(value)
	if value == "" {
		return "", fmt.Errorf("missing team domain")
	}
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return "", fmt.Errorf("invalid team domain")
	}
	host := u.Hostname()
	if !strings.Contains(host, ".") {
		host += accessSuffix
	}
	name, found := strings.CutSuffix(host, accessSuffix)
	if !found || name == "" || strings.ContainsAny(name, "._<> ") {
		return "", fmt.Errorf("team domain must end in %s", accessSuffix)
	}
	return "https://" + host, nil
}

// NormalizeEmail validates a bare address and lower-cases it. Only ASCII letters
// are folded: Unicode folding maps look-alikes such as the Kelvin sign to plain
// letters and would let two different addresses share one account.
func NormalizeEmail(value string) (string, error) {
	value = strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, strings.TrimSpace(value))
	addr, err := mail.ParseAddress(value)
	if err != nil || addr.Address != value || len(value) > 254 {
		return "", fmt.Errorf("invalid email address")
	}
	return value, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Hosts rejects requests addressed to unexpected names, which is how DNS
// rebinding reaches a server on a private network. IP addresses cannot be
// rebound and are therefore accepted.
type Hosts struct {
	names        map[string]bool
	loopbackOnly bool
}

// NewHosts builds the allow list: localhost, the container names and extra.
func NewHosts(extra []string, loopbackOnly bool) Hosts {
	h := Hosts{names: map[string]bool{"localhost": true, "mediamanager": true}, loopbackOnly: loopbackOnly}
	if name, err := os.Hostname(); err == nil && name != "" {
		h.names[strings.ToLower(name)] = true
	}
	for _, name := range extra {
		h.names[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return h
}

// Allowed reports whether a request Host header is acceptable.
func (h Hosts) Allowed(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if h.loopbackOnly {
		return isLoopback(host)
	}
	return net.ParseIP(host) != nil || h.names[host] || h.names[hostport]
}
