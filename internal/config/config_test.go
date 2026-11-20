package config

import (
	"reflect"
	"testing"
	"time"
)

func envMap(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func TestLoadGatewayDefaults(t *testing.T) {
	cfg, err := LoadGateway(nil, envMap(map[string]string{}))
	if err != nil {
		t.Fatalf("load gateway: %v", err)
	}
	if cfg.Addr != ":8080" {
		t.Fatalf("addr = %q", cfg.Addr)
	}
	if !reflect.DeepEqual(cfg.AllowedOrigins, []string{"*"}) {
		t.Fatalf("allowed origins = %v", cfg.AllowedOrigins)
	}
	if cfg.Provisioner.Name != ProvisionerNone {
		t.Fatalf("provisioner = %q", cfg.Provisioner.Name)
	}
	if cfg.SkipIdleReaping {
		t.Fatal("idle reaping is disabled by default")
	}
	if cfg.MaxActiveSessions != 10 || cfg.MaxSessionsPerIP != 2 {
		t.Fatalf("session caps = %d/%d, want 10/2", cfg.MaxActiveSessions, cfg.MaxSessionsPerIP)
	}
	if cfg.SessionCreateInterval != 10*time.Minute || cfg.SessionCreateBurst != 2 {
		t.Fatalf("creation rate = %s/%d, want 10m/2", cfg.SessionCreateInterval, cfg.SessionCreateBurst)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("trusted proxies = %v, want none", cfg.TrustedProxies)
	}
	if cfg.WarmPoolSize != 1 || cfg.WarmMaxAge != 7*24*time.Hour {
		t.Fatalf("warm pool = %d/%s, want 1/168h", cfg.WarmPoolSize, cfg.WarmMaxAge)
	}
}

func TestLoadGatewayEnvAndFlagPrecedence(t *testing.T) {
	env := envMap(map[string]string{
		"VST_GATEWAY_ADDR":         ":9000",
		"VST_WORKER_TOKEN":         "secret",
		"VST_ALLOWED_ORIGINS":      "https://a.example, https://b.example",
		"VST_PROVISIONER":          "aws",
		"VST_AWS_REGION":           "us-west-2",
		"VST_AWS_CONFIG_PARAMETER": "/vst/gateway-aws",
		"VST_MAX_ACTIVE_SESSIONS":  "8",
		"VST_MAX_SESSIONS_PER_IP":  "4",
		"VST_TRUSTED_PROXIES":      "10.0.0.0/8, 192.168.0.0/16",
		"VST_WARM_POOL_SIZE":       "2",
		"VST_WARM_MAX_AGE":         "48h",
	})

	cfg, err := LoadGateway([]string{
		"--addr=:9999",
		"--allowed-origins=https://c.example",
		"--skip-idle-reaping=true",
		"--aws-config-parameter=/flag/gateway-aws",
		"--max-active-sessions=6",
		"--max-sessions-per-ip=3",
		"--session-create-interval=5m",
		"--session-create-burst=4",
		"--trusted-proxies=172.16.0.0/12",
		"--warm-pool-size=1",
		"--warm-max-age=72h",
	}, env)
	if err != nil {
		t.Fatalf("load gateway: %v", err)
	}
	if cfg.Addr != ":9999" {
		t.Fatalf("addr = %q", cfg.Addr)
	}
	if !reflect.DeepEqual(cfg.AllowedOrigins, []string{"https://c.example"}) {
		t.Fatalf("allowed origins = %v", cfg.AllowedOrigins)
	}
	if cfg.WorkerToken != "secret" {
		t.Fatalf("worker token = %q", cfg.WorkerToken)
	}
	if !cfg.SkipIdleReaping {
		t.Fatal("skip-idle-reaping flag was not applied")
	}
	if cfg.Provisioner.Name != ProvisionerAWS {
		t.Fatalf("provisioner = %q", cfg.Provisioner.Name)
	}
	if cfg.Provisioner.AWS.Region != "us-west-2" {
		t.Fatalf("aws region = %q", cfg.Provisioner.AWS.Region)
	}
	if cfg.Provisioner.AWS.ConfigParameter != "/flag/gateway-aws" {
		t.Fatalf("aws config parameter = %q", cfg.Provisioner.AWS.ConfigParameter)
	}
	if cfg.MaxActiveSessions != 6 || cfg.MaxSessionsPerIP != 3 {
		t.Fatalf("session caps = %d/%d, want 6/3", cfg.MaxActiveSessions, cfg.MaxSessionsPerIP)
	}
	if cfg.SessionCreateInterval != 5*time.Minute || cfg.SessionCreateBurst != 4 {
		t.Fatalf("creation rate = %s/%d, want 5m/4", cfg.SessionCreateInterval, cfg.SessionCreateBurst)
	}
	if !reflect.DeepEqual(cfg.TrustedProxies, []string{"172.16.0.0/12"}) {
		t.Fatalf("trusted proxies = %v", cfg.TrustedProxies)
	}
	if cfg.WarmPoolSize != 1 || cfg.WarmMaxAge != 72*time.Hour {
		t.Fatalf("warm pool = %d/%s, want 1/72h", cfg.WarmPoolSize, cfg.WarmMaxAge)
	}
}

func TestLoadGatewayValidation(t *testing.T) {
	if _, err := LoadGateway(nil, envMap(map[string]string{"VST_PROVISIONER": "aws"})); err == nil {
		t.Fatal("AWS without config parameter was accepted")
	}
	if _, err := LoadGateway([]string{"--max-active-sessions=-1"}, envMap(map[string]string{})); err == nil {
		t.Fatal("negative global session cap was accepted")
	}
	if _, err := LoadGateway([]string{"--trusted-proxies=not-a-cidr"}, envMap(map[string]string{})); err == nil {
		t.Fatal("invalid trusted proxy CIDR was accepted")
	}
}

func TestLoadWorkerEnvAndFlagPrecedence(t *testing.T) {
	env := envMap(map[string]string{
		"VST_WORKER_GATEWAY":  "ws://example.test/api/workers/tunnel",
		"VST_WORKER_ENGINE":   "/opt/vst/engine",
		"VST_WORKER_ID":       "worker-env",
		"VST_WORKER_VERSION":  "v1",
		"VST_WORKER_INSTANCE": "i-1",
		"VST_WORKER_ZONE":     "zone-1",
		"VST_WORKER_CATALOG":  "catalog-1",
		"VST_WORKER_TOKEN":    "secret",
	})

	cfg, err := LoadWorker([]string{"--id=worker-flag"}, env)
	if err != nil {
		t.Fatalf("load worker: %v", err)
	}
	if cfg.ID != "worker-flag" {
		t.Fatalf("id = %q", cfg.ID)
	}
	if cfg.GatewayURL != "ws://example.test/api/workers/tunnel" ||
		cfg.EnginePath != "/opt/vst/engine" ||
		cfg.Version != "v1" ||
		cfg.Instance != "i-1" ||
		cfg.Zone != "zone-1" ||
		cfg.Catalog != "catalog-1" ||
		cfg.Token != "secret" {
		t.Fatalf("worker config = %+v", cfg)
	}
}

func TestLoadWorkerDefaultsAndValidation(t *testing.T) {
	cfg, err := LoadWorker(nil, envMap(map[string]string{}))
	if err != nil {
		t.Fatalf("load worker: %v", err)
	}
	if cfg.ID == "" {
		t.Fatal("worker id was not defaulted")
	}
	if _, err := LoadWorker([]string{"--engine="}, envMap(map[string]string{})); err == nil {
		t.Fatal("empty engine path was accepted")
	}
}

func TestLoadEngine(t *testing.T) {
	env := envMap(map[string]string{
		"VST_DEMO_HOST_IMAGE": "localhost/test-host:dev",
		"VST_CATALOG_FILE":    "/tmp/catalog.json",
	})
	cfg, err := LoadEngine([]string{"--id=session-1", "--sock=/tmp/engine.sock"}, env)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	if cfg.ID != "session-1" || cfg.Socket != "/tmp/engine.sock" {
		t.Fatalf("engine config = %+v", cfg)
	}
	if cfg.HostImage != "localhost/test-host:dev" || cfg.CatalogFile != "/tmp/catalog.json" {
		t.Fatalf("engine runtime config = %+v", cfg)
	}
	if _, err := LoadEngine(nil, envMap(map[string]string{})); err == nil {
		t.Fatal("engine without id and socket was accepted")
	}
}
