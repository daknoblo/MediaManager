package auth

import (
	"slices"
	"testing"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestConfigNamesWhatIsMissing(t *testing.T) {
	complete := map[string]string{
		"MM_ACCESS_TEAM_DOMAIN": "team.cloudflareaccess.com", "MM_ACCESS_AUD": testAudience, "MM_ADMIN_EMAIL": "Admin@Example.com",
	}
	c, err := ConfigFromEnv(env(complete))
	if err != nil || !c.Ready() || len(c.Problems) != 0 {
		t.Fatalf("complete configuration: %+v, %v", c, err)
	}
	if c.Issuer != "https://team.cloudflareaccess.com" || c.AdminEmail != "admin@example.com" || c.ListenAddr != ":8080" {
		t.Fatalf("unexpected values: %+v", c)
	}
	for key, value := range map[string]string{
		"MM_ACCESS_TEAM_DOMAIN": "", "MM_ACCESS_AUD": "", "MM_ADMIN_EMAIL": "no address",
	} {
		values := map[string]string{}
		for k, v := range complete {
			values[k] = v
		}
		values[key] = value
		c, err := ConfigFromEnv(env(values))
		if err != nil || !slices.Equal(c.Problems, []string{key}) {
			t.Errorf("%s=%q: problems %v, %v", key, value, c.Problems, err)
		}
	}
}

func TestTeamDomainMustBelongToCloudflareAccess(t *testing.T) {
	for _, value := range []string{"team", "Team.cloudflareaccess.com", "https://team.cloudflareaccess.com/"} {
		if got, err := teamURL(value); err != nil || got != "https://team.cloudflareaccess.com" {
			t.Errorf("%q: %q, %v", value, got, err)
		}
	}
	for _, value := range []string{
		"http://team.cloudflareaccess.com", "https://keys.example.com", "team.cloudflareaccess.com.example.com",
		"https://user@team.cloudflareaccess.com", "https://team.cloudflareaccess.com:8443", "https://team.cloudflareaccess.com/path",
		".cloudflareaccess.com", "<team>", "a.b.cloudflareaccess.com",
	} {
		if got, err := teamURL(value); err == nil {
			t.Errorf("accepted %q as %q", value, got)
		}
	}
}

func TestDevelopmentModeOnlyListensLocally(t *testing.T) {
	for addr, ok := range map[string]bool{
		"": true, "127.0.0.1:9000": true, "[::1]:9000": true, "localhost:9000": true,
		":8080": false, "0.0.0.0:8080": false, "192.0.2.1:8080": false, "example.com:8080": false,
	} {
		_, err := ConfigFromEnv(env(map[string]string{"MM_AUTH_MODE": "dev", "MM_ADDR": addr}))
		if (err == nil) != ok {
			t.Errorf("MM_ADDR=%q: %v", addr, err)
		}
	}
	if _, err := ConfigFromEnv(env(map[string]string{"MM_AUTH_MODE": "off"})); err == nil {
		t.Error("accepted an unknown mode")
	}
}

func TestNormalizeEmailKeepsLookAlikesApart(t *testing.T) {
	if got, err := NormalizeEmail(" Kim@Example.com "); err != nil || got != "kim@example.com" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, _ := NormalizeEmail("\u212Aim@example.com"); got == "kim@example.com" {
		t.Fatal("the Kelvin sign was folded to a plain k")
	}
	for _, value := range []string{"", "Kim <kim@example.com>", "kim", "kim@example.com, other@example.com"} {
		if got, err := NormalizeEmail(value); err == nil {
			t.Errorf("accepted %q as %q", value, got)
		}
	}
}

func TestHostsStopDNSRebinding(t *testing.T) {
	hosts := NewHosts([]string{"Media.internal"}, false)
	for host, ok := range map[string]bool{
		"localhost:8080": true, "127.0.0.1:8103": true, "192.0.2.4": true, "[2001:db8::1]:8080": true,
		"mediamanager:8080": true, "media.internal": true, "MEDIA.internal.:8080": true,
		"rebind.example.com": false, "rebind.example.com:8080": false, "localhost.example.com": false,
		"127.0.0.1.example.com": false, "": false,
	} {
		if got := hosts.Allowed(host); got != ok {
			t.Errorf("host %q allowed=%v", host, got)
		}
	}
	local := NewHosts([]string{"media.internal"}, true)
	for host, ok := range map[string]bool{"127.0.0.1:8080": true, "localhost": true, "192.0.2.4": false, "media.internal": false} {
		if got := local.Allowed(host); got != ok {
			t.Errorf("development host %q allowed=%v", host, got)
		}
	}
}

func TestDevelopmentModulesNeverMakeAnAdministrator(t *testing.T) {
	for _, tc := range []struct{ role, modules, want string }{{"", "", "admin"}, {"", "wish", "user"}, {"User", "wish", "User"}, {"admin", "wish", ""}, {"none", "wish", ""}} {
		c, err := ConfigFromEnv(env(map[string]string{"MM_AUTH_MODE": ModeDev, "MM_DEV_ROLE": tc.role, "MM_DEV_MODULES": tc.modules}))
		if (err != nil) != (tc.want == "") || c.DevRole != tc.want && err == nil {
			t.Errorf("%+v: %q, %v", tc, c.DevRole, err)
		}
	}
}
