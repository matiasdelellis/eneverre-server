package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clearEnv blanks every ENEVERRE_* variable the loader reads, restoring the
// process environment when the test ends. t.Setenv cannot be used in parallel
// tests; none of these are.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"ENEVERRE_DATA_DIR", "ENEVERRE_CONFIG_PATH", "ENEVERRE_CAMERAS_DIR", "ENEVERRE_DB_PATH",
		"ENEVERRE_UPDATES_DIR", "ENEVERRE_UPDATES_PUBLIC_BASE_URL", "ENEVERRE_UPDATES_PUBLISH_TOKEN",
		"ENEVERRE_UPDATES_MAX_BUILD_SIZE", "ENEVERRE_READ_TIMEOUT", "ENEVERRE_TOKEN_CLEANUP_INTERVAL",
		"ENEVERRE_TOKEN_CLEANUP_GRACE_HOURS", "ENEVERRE_SECURITY_LOG",
	} {
		t.Setenv(k, "")
	}
}

// withSearchPaths replaces the package-level default candidates with paths
// under dir, restoring them (and the process cwd-independent behavior) later.
func withSearchPaths(t *testing.T, dir string) {
	t.Helper()
	oldCfg, oldCams, oldDB := configPaths, camerasDirs, dbPaths
	configPaths = []string{
		filepath.Join(dir, "etc", "eneverre.ini"),
		filepath.Join(dir, "data", "eneverre.ini"),
	}
	camerasDirs = []string{
		filepath.Join(dir, "etc", "cameras.d"),
		filepath.Join(dir, "data", "cameras.d"),
	}
	dbPaths = []string{
		filepath.Join(dir, "run", "eneverre.db"),
		filepath.Join(dir, "data", "eneverre.db"),
	}
	t.Cleanup(func() { configPaths, camerasDirs, dbPaths = oldCfg, oldCams, oldDB })
}

func TestSectionGetters(t *testing.T) {
	var nilSection Section
	if got := nilSection.Get("anything", "fallback"); got != "fallback" {
		t.Errorf("nil Get = %q, want fallback", got)
	}
	if got := nilSection.GetInt("n", 7); got != 7 {
		t.Errorf("nil GetInt = %d, want 7", got)
	}
	if got := nilSection.GetBool("b", true); !got {
		t.Error("nil GetBool = false, want true")
	}

	s := Section{"home_y": " 42 ", "on": "YES", "off": "off", "empty": ""}
	if got := s.Get("HOME_Y", "x"); got != " 42 " {
		t.Errorf("case-insensitive Get = %q", got)
	}
	if got := s.Get("empty", "fallback"); got != "fallback" {
		t.Errorf("empty Get = %q, want fallback", got)
	}
	if got := s.GetInt("HOME_Y", 0); got != 42 {
		t.Errorf("GetInt trimmed = %d, want 42", got)
	}
	if got := s.GetInt("missing", 9); got != 9 {
		t.Errorf("missing GetInt = %d, want 9", got)
	}
	for _, v := range []string{"1", "yes", "TRUE", "On"} {
		if !(Section{"k": v}).GetBool("k", false) {
			t.Errorf("GetBool(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"0", "no", "FALSE", "off"} {
		if (Section{"k": v}).GetBool("k", true) {
			t.Errorf("GetBool(%q) = true, want false", v)
		}
	}
	if !(Section{"k": "maybe"}).GetBool("k", true) {
		t.Error("invalid bool did not fall back to the default")
	}
}

func TestLoadExplicitPathsAndSections(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "custom.ini")
	body := "[server]\nPort = 9000\nHome_Y = 12.5\n" +
		"[media]\nrecord = false\n" +
		"[auth]\ncleanup_grace_hours = 0\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	camDir := filepath.Join(dir, "cams")
	dbPath := filepath.Join(dir, "state.db")
	cfg, err := Load(LoadOptions{ConfigFile: cfgPath, CamerasDir: camDir, DBPath: dbPath, DataDir: dir})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.FileLoaded || cfg.ConfigFile != cfgPath || cfg.CamerasDir != camDir || cfg.DBFile != dbPath || cfg.DataDir != dir {
		t.Fatalf("resolved paths = %+v", cfg)
	}
	if cfg.Media == nil || cfg.Media.Get("record", "true") != "false" {
		t.Fatalf("media section = %+v", cfg.Media)
	}
	if cfg.Events != nil {
		t.Fatalf("absent [events] should be nil, got %+v", cfg.Events)
	}
	if cfg.Server.Get("port", "") != "9000" || cfg.Server.Get("home_y", "") != "12.5" {
		t.Fatalf("server keys were not lowercased: %+v", cfg.Server)
	}
	if got := cfg.AuthCleanupGraceHours(); got != 0 {
		t.Fatalf("cleanup_grace_hours = 0 -> %d, want 0", got)
	}
}

func TestLoadMissingDefaultIsOptional(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	withSearchPaths(t, dir)

	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("missing default config: %v", err)
	}
	if cfg.FileLoaded {
		t.Error("FileLoaded = true for a missing file")
	}
	if cfg.ConfigFile != configPaths[len(configPaths)-1] {
		t.Errorf("ConfigFile = %q, want the last candidate", cfg.ConfigFile)
	}
	if cfg.CamerasDir != camerasDirs[len(camerasDirs)-1] || cfg.DBFile != dbPaths[len(dbPaths)-1] {
		t.Errorf("defaults = %+v", cfg)
	}
	if cfg.DataDir != filepath.Dir(configPaths[len(configPaths)-1]) {
		t.Errorf("DataDir = %q", cfg.DataDir)
	}
}

func TestLoadDefaultSearchPicksExistingCandidate(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	withSearchPaths(t, dir)

	// Only the second candidate exists: it must win over the absent first one.
	p := configPaths[1]
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("[server]\nport = 8081\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.FileLoaded || cfg.ConfigFile != p || cfg.Server.Get("port", "") != "8081" {
		t.Fatalf("search picked %+v", cfg)
	}
}

func TestLoadExplicitMissingAndMalformedAreFatal(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	if _, err := Load(LoadOptions{ConfigFile: filepath.Join(dir, "nope.ini")}); err == nil ||
		!strings.Contains(err.Error(), "config file not found") {
		t.Fatalf("missing explicit config error = %v", err)
	}

	bad := filepath.Join(dir, "bad.ini")
	if err := os.WriteFile(bad, []byte("[server\nport = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(LoadOptions{ConfigFile: bad}); err == nil ||
		!strings.Contains(err.Error(), "parse") {
		t.Fatalf("malformed config error = %v", err)
	}
}

func TestLoadDataDirDerivedDefaults(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	cfg, err := Load(LoadOptions{DataDir: dir})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ConfigFile != filepath.Join(dir, "eneverre.ini") ||
		cfg.CamerasDir != filepath.Join(dir, "cameras.d") ||
		cfg.DBFile != filepath.Join(dir, "eneverre.db") ||
		cfg.DataDir != dir {
		t.Fatalf("data-dir bundle = %+v", cfg)
	}
}

func TestLoadEnvIsUsedAndExplicitBeatsIt(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("ENEVERRE_DATA_DIR", dir)
	t.Setenv("ENEVERRE_CONFIG_PATH", filepath.Join(dir, "env.ini"))
	t.Setenv("ENEVERRE_CAMERAS_DIR", filepath.Join(dir, "env-cams"))
	t.Setenv("ENEVERRE_DB_PATH", filepath.Join(dir, "env.db"))
	if err := os.WriteFile(filepath.Join(dir, "env.ini"), []byte("[server]\nport = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load env: %v", err)
	}
	if cfg.ConfigFile != filepath.Join(dir, "env.ini") || cfg.CamerasDir != filepath.Join(dir, "env-cams") || cfg.DBFile != filepath.Join(dir, "env.db") {
		t.Fatalf("env paths = %+v", cfg)
	}

	explicitCfg := filepath.Join(dir, "explicit.ini")
	if err := os.WriteFile(explicitCfg, []byte("[server]\nport = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(LoadOptions{
		ConfigFile: explicitCfg,
		CamerasDir: filepath.Join(dir, "explicit-cams"),
		DBPath:     filepath.Join(dir, "explicit.db"),
	})
	if err != nil {
		t.Fatalf("Load explicit: %v", err)
	}
	if cfg.ConfigFile != explicitCfg || cfg.CamerasDir != filepath.Join(dir, "explicit-cams") || cfg.DBFile != filepath.Join(dir, "explicit.db") {
		t.Fatalf("explicit paths did not beat env: %+v", cfg)
	}
}

func TestUpdatesResolvers(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "eneverre.ini")
	body := "[updates]\nstorage_dir = /srv/updates\npublic_base_url = https://nvr.example/\n" +
		"publish_token = ini-token\nmax_build_size = 2M\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(LoadOptions{ConfigFile: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.UpdatesStorageDir(); got != "/srv/updates" {
		t.Errorf("storage_dir = %q", got)
	}
	if got := cfg.UpdatesPublicBaseURL(); got != "https://nvr.example/" {
		t.Errorf("public_base_url = %q", got)
	}
	if got := cfg.UpdatesPublishToken(); got != "ini-token" {
		t.Errorf("publish_token = %q", got)
	}
	if got := cfg.UpdatesMaxBuildSize(); got != 2*1024*1024 {
		t.Errorf("max_build_size = %d, want 2 MiB", got)
	}

	// Env values are used when the INI key is absent, and the INI wins when
	// both are set.
	t.Setenv("ENEVERRE_UPDATES_DIR", "/env/updates")
	t.Setenv("ENEVERRE_UPDATES_PUBLIC_BASE_URL", "https://env.example/")
	t.Setenv("ENEVERRE_UPDATES_PUBLISH_TOKEN", "env-token")
	t.Setenv("ENEVERRE_UPDATES_MAX_BUILD_SIZE", "3K")
	empty := &Config{} // no [updates] section: every resolver falls through to env/default
	if got := empty.UpdatesStorageDir(); got != "/env/updates" {
		t.Errorf("env storage_dir = %q", got)
	}
	if got := empty.UpdatesPublicBaseURL(); got != "https://env.example/" {
		t.Errorf("env public_base_url = %q", got)
	}
	if got := empty.UpdatesPublishToken(); got != "env-token" {
		t.Errorf("env publish_token = %q", got)
	}
	if got := empty.UpdatesMaxBuildSize(); got != 3*1024 {
		t.Errorf("env max_build_size = %d, want 3K", got)
	}
	if got := empty.UpdatesSection().Get("storage_dir", "default"); got != "default" {
		t.Errorf("nil updates section Get = %q", got)
	}
	if got := (&Config{}).UpdatesStorageDir(); got != "/env/updates" {
		t.Errorf("nil Config UpdatesStorageDir = %q", got)
	}

	// Invalid max_build_size falls through to the default.
	t.Setenv("ENEVERRE_UPDATES_MAX_BUILD_SIZE", "")
	if got := empty.UpdatesMaxBuildSize(); got != 100*1024*1024 {
		t.Errorf("default max_build_size = %d", got)
	}
}

func TestCORSOriginsAndTrustedProxies(t *testing.T) {
	clearEnv(t)
	cfg := loadINI(t, "[server]\ncors_origins = https://a.example, https://b.example\n"+
		"trusted_proxies = 10.0.0.0/8, 192.168.1.0/24\n")
	if got := cfg.CORSOrigins(); len(got) != 2 || got[0] != "https://a.example" || got[1] != "https://b.example" {
		t.Errorf("CORSOrigins = %#v", got)
	}
	if got := cfg.TrustedProxies(); len(got) != 2 || got[0] != "10.0.0.0/8" || got[1] != "192.168.1.0/24" {
		t.Errorf("TrustedProxies = %#v", got)
	}
	if got := loadINI(t, "[server]\ntrusted_proxies = NONE\n").TrustedProxies(); len(got) != 1 || got[0] != "none" {
		t.Errorf("trusted_proxies=none = %#v", got)
	}
	if got := loadINI(t, "[server]\n").CORSOrigins(); got != nil {
		t.Errorf("empty CORSOrigins = %#v, want nil", got)
	}
	if got := loadINI(t, "[server]\n").TrustedProxies(); got != nil {
		t.Errorf("empty TrustedProxies = %#v, want nil", got)
	}
}

func TestServerReadTimeout(t *testing.T) {
	clearEnv(t)
	if got := loadINI(t, "[server]\nread_timeout = 30s\n").ServerReadTimeout(); got != 30*time.Second {
		t.Errorf("read_timeout = %v", got)
	}
	if got := loadINI(t, "[server]\nread_timeout = nonsense\n").ServerReadTimeout(); got != 5*time.Minute {
		t.Errorf("invalid read_timeout = %v, want 5m", got)
	}
	t.Setenv("ENEVERRE_READ_TIMEOUT", "1m")
	if got := loadINI(t, "[server]\n").ServerReadTimeout(); got != time.Minute {
		t.Errorf("env read_timeout = %v", got)
	}
	if got := loadINI(t, "[server]\nread_timeout = 2m\n").ServerReadTimeout(); got != 2*time.Minute {
		t.Errorf("INI read_timeout did not beat env: %v", got)
	}
}

func TestAuthResolvers(t *testing.T) {
	clearEnv(t)
	if got := loadINI(t, "[auth]\ncleanup_grace_hours = 48\nsecurity_log = /var/log/eneverre-auth.log\n").
		AuthCleanupGraceHours(); got != 48 {
		t.Errorf("cleanup_grace_hours = %d", got)
	}
	if got := loadINI(t, "[auth]\ncleanup_grace_hours = -1\n").AuthCleanupGraceHours(); got != 24 {
		t.Errorf("negative grace = %d, want 24", got)
	}
	if got := loadINI(t, "[auth]\nsecurity_log = /ini.log\n").AuthSecurityLog(); got != "/ini.log" {
		t.Errorf("security_log = %q", got)
	}
	t.Setenv("ENEVERRE_TOKEN_CLEANUP_GRACE_HOURS", "12")
	t.Setenv("ENEVERRE_SECURITY_LOG", "/env.log")
	cfg := loadINI(t, "[auth]\n")
	if got := cfg.AuthCleanupGraceHours(); got != 12 {
		t.Errorf("env grace = %d", got)
	}
	if got := cfg.AuthSecurityLog(); got != "/env.log" {
		t.Errorf("env security_log = %q", got)
	}
}

func TestParseSizeAndHumanSize(t *testing.T) {
	cases := map[string]int64{
		"1": 1, "1K": 1024, "2k": 2048, "3M": 3 * 1024 * 1024, "4g": 4 * 1024 * 1024 * 1024,
		" 5M ": 5 * 1024 * 1024,
	}
	for in, want := range cases {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "K", "bogus", "1T"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) accepted invalid input", in)
		}
	}

	sizes := map[int64]string{
		0: "0", 1024: "1K", 2 * 1024 * 1024: "2M", 3 * 1024 * 1024 * 1024: "3G",
		1536: "1536", 1024*1024 + 1: "1048577",
	}
	for in, want := range sizes {
		if got := HumanSize(in); got != want {
			t.Errorf("HumanSize(%d) = %q, want %q", in, got, want)
		}
	}
}
