package config

import (
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResolvePaths(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	home := func() (string, error) { return "/home/u", nil }

	p, err := ResolvePaths(env(nil), home)
	if err != nil || p.Root != "/home/u/.squad" {
		t.Fatalf("default: %v %v", p.Root, err)
	}
	p, err = ResolvePaths(env(map[string]string{"SQUAD_HOME": "/srv/squad/"}), home)
	if err != nil || p.Root != "/srv/squad" {
		t.Fatalf("override: %v %v", p.Root, err)
	}
	if _, err = ResolvePaths(env(map[string]string{"SQUAD_HOME": "relative/dir"}), home); err == nil {
		t.Fatal("relative SQUAD_HOME must be refused")
	}
}

func TestLayoutKeepsCredentialsApartAndProtected(t *testing.T) {
	p := PathsAt("/r")
	if err := p.CheckSeparation(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p.RunnerTokenFile, p.HubRunnerSecretFile, p.HubDB, p.TLSKey, p.ConfigFile} {
		if !strings.HasPrefix(f, p.Root+"/") {
			t.Fatalf("%s is outside the protected root", f)
		}
	}
	if got := p.ProtectedPaths(); len(got) != 1 || got[0] != "/r" {
		t.Fatalf("protected = %v", got)
	}
	bad := p
	bad.HubRunnerSecretFile = bad.RunnerTokenFile
	if bad.CheckSeparation() == nil {
		t.Fatal("identical files must fail")
	}
}

func TestBindValidation(t *testing.T) {
	okRunner := []string{"127.0.0.1:8444", "[::1]:9000", "127.0.0.2:1"}
	badRunner := []string{"0.0.0.0:8444", "192.168.1.5:8444", "localhost:8444", ":8444", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:70000", "[::]:8444"}
	for _, a := range okRunner {
		if err := ValidateRunnerListen(a); err != nil {
			t.Errorf("runner %s: %v", a, err)
		}
	}
	for _, a := range badRunner {
		if ValidateRunnerListen(a) == nil {
			t.Errorf("runner %s must be refused", a)
		}
	}
	okUI := []string{"192.168.1.20:8443", "10.1.2.3:8443", "172.16.0.9:443", "127.0.0.1:8443", "169.254.1.1:8443", "[fd00::1]:8443"}
	badUI := []string{"0.0.0.0:8443", "[::]:8443", ":8443", "8.8.8.8:8443", "example.com:8443", "203.0.113.5:8443"}
	for _, a := range okUI {
		if err := ValidateUIListen(a); err != nil {
			t.Errorf("ui %s: %v", a, err)
		}
	}
	for _, a := range badUI {
		if ValidateUIListen(a) == nil {
			t.Errorf("ui %s must be refused", a)
		}
	}
}

func TestResolveUIListenAuto(t *testing.T) {
	mk := func(s string) net.Addr { ip, n, _ := net.ParseCIDR(s); n.IP = ip; return n }
	got, err := ResolveUIListen(AutoUIListen, []net.Addr{mk("127.0.0.1/8"), mk("8.8.4.4/24"), mk("192.168.4.7/24")})
	if err != nil || got != "192.168.4.7:8443" {
		t.Fatalf("got %q %v", got, err)
	}
	got, _ = ResolveUIListen(AutoUIListen, []net.Addr{mk("127.0.0.1/8"), mk("8.8.4.4/24")})
	if got != "127.0.0.1:8443" {
		t.Fatalf("fallback = %q", got)
	}
	if _, err := ResolveUIListen("0.0.0.0:8443", nil); err == nil {
		t.Fatal("explicit wildcard must be refused")
	}
}

func TestDefaultsAndValidate(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Schedule.IntervalMinutes != 30 {
		t.Fatal("default interval must be 30 (decision 28)")
	}
	if c.RunTimeoutMinutes != DefaultRunTimeoutMinutes || c.RunTimeout().Minutes() != float64(DefaultRunTimeoutMinutes) {
		t.Fatalf("default run timeout: %d %s", c.RunTimeoutMinutes, c.RunTimeout())
	}
	c.RunTimeoutMinutes = 0
	if c.Validate() == nil {
		t.Fatal("a run timeout of 0 must fail")
	}
	c.RunTimeoutMinutes = DefaultRunTimeoutMinutes
	c.Schedule.IntervalMinutes = 1
	if c.Validate() == nil {
		t.Fatal("interval below the floor of 2 must fail")
	}
	c = Default()
	c.Hub.UIListen = c.Hub.RunnerListen
	if c.Validate() == nil {
		t.Fatal("same address for both listeners must fail")
	}
}

func TestLoadSave(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	cfg, exists, err := Load(p)
	if err != nil || exists || !reflect.DeepEqual(cfg, Default()) {
		t.Fatalf("missing file: %v %v %v", cfg, exists, err)
	}
	cfg.Schedule.IntervalMinutes = 10
	if err := Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(p))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode().Perm())
	}
	got, exists, err := Load(p)
	if err != nil || !exists || got.Schedule.IntervalMinutes != 10 {
		t.Fatalf("reload: %v %v %v", got, exists, err)
	}
}

func TestLoadRejectsUnknownFieldsAndBadValues(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"typo":         `{"schedul":{"interval_minutes":5}}`,
		"public ui":    `{"hub":{"ui_listen":"8.8.8.8:8443","runner_listen":"127.0.0.1:8444"}}`,
		"lan runner":   `{"hub":{"ui_listen":"auto","runner_listen":"192.168.1.2:8444"}}`,
		"bad json":     `{`,
		"too frequent": `{"schedule":{"interval_minutes":1}}`,
		"zero timeout": `{"run_timeout_minutes":0}`,
		"long timeout": `{"run_timeout_minutes":1441}`,
	}
	for name, body := range cases {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".json")
		_ = os.WriteFile(p, []byte(body), 0o600)
		if _, _, err := Load(p); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	// A partial file keeps the other defaults.
	p := filepath.Join(dir, "partial.json")
	_ = os.WriteFile(p, []byte(`{"schedule":{"interval_minutes":5}}`), 0o600)
	cfg, _, err := Load(p)
	if err != nil || cfg.Hub.RunnerListen != "127.0.0.1:8444" || cfg.Schedule.IntervalMinutes != 5 || cfg.RunTimeoutMinutes != DefaultRunTimeoutMinutes {
		t.Fatalf("partial: %v %v", cfg, err)
	}
}

func TestParseRunTimeout(t *testing.T) {
	ok := map[string]int{
		"360": 360, "6h": 360, "90m": 90, "1h30m": 90, "1.5h": 90,
		"24h": 24 * 60, "1m": 1, "45": 45, " 6h ": 360, "1h30m0s": 90,
	}
	for in, want := range ok {
		got, err := ParseRunTimeout(in)
		if err != nil || got != want {
			t.Errorf("%q: got %d, %v", in, got, err)
		}
	}
	if FormatRunTimeout(360) != "6h" || FormatRunTimeout(90) != "1h30m" || FormatRunTimeout(45) != "45m" || FormatRunTimeout(60) != "1h" {
		t.Fatalf("%s %s %s %s", FormatRunTimeout(360), FormatRunTimeout(90), FormatRunTimeout(45), FormatRunTimeout(60))
	}
	for _, bad := range []string{"", "0", "30s", "25h", "nope", "-1h", "1h30", "1441", "0m"} {
		if _, err := ParseRunTimeout(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestPlatformsAndRiskValidation(t *testing.T) {
	c := Default()
	c.Platforms = map[string]PlatformConfig{"claude": {Enabled: true}, "grok": {Enabled: true, Path: "/opt/grok/agent"}}
	c.Risk.AcknowledgedUnprotected = []string{"acme/api"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if !c.IsAcknowledged("ACME/api") || c.IsAcknowledged("acme/other") {
		t.Fatal("IsAcknowledged must match case-insensitively and only the listed repos")
	}
	for name, mut := range map[string]func(*Config){
		"unknown platform": func(c *Config) { c.Platforms["gemini"] = PlatformConfig{} },
		"relative path":    func(c *Config) { c.Platforms["claude"] = PlatformConfig{Path: "bin/claude"} },
		"bad repo":         func(c *Config) { c.Risk.AcknowledgedUnprotected = []string{"nope"} },
	} {
		cc := Default()
		cc.Platforms = map[string]PlatformConfig{}
		mut(&cc)
		if cc.Validate() == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
