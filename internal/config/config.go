package config

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	ProvisionerNone = "none"
	ProvisionerAWS  = "aws"
)

type Gateway struct {
	Addr                  string
	WorkerToken           string
	AllowedOrigins        []string
	Provisioner           Provisioner
	SkipIdleReaping       bool
	SkipSessionExpiration bool
	MaxActiveSessions     int
	MaxSessionsPerIP      int
	SessionCreateInterval time.Duration
	SessionCreateBurst    int
	TrustedProxies        []string
	WarmPoolSize          int
	WarmMaxAge            time.Duration
}

type Provisioner struct {
	Name string
	AWS  AWS
}

type AWS struct {
	Region          string
	ConfigParameter string
}

type Worker struct {
	GatewayURL string
	EnginePath string
	ID         string
	Version    string
	Instance   string
	Zone       string
	Catalog    string
	Token      string
}

type Engine struct {
	ID          string
	Socket      string
	HostImage   string
	CatalogFile string
}

func LoadGateway(args []string, getenv func(string) string) (Gateway, error) {

	cfg := Gateway{
		Addr:        envDefault(getenv, "VST_GATEWAY_ADDR", ":8080"),
		WorkerToken: envValue(getenv, "VST_WORKER_TOKEN"),
		Provisioner: Provisioner{
			Name: envDefault(getenv, "VST_PROVISIONER", ProvisionerNone),
			AWS: AWS{
				Region:          envFirst(getenv, "VST_AWS_REGION", "AWS_REGION"),
				ConfigParameter: envValue(getenv, "VST_AWS_CONFIG_PARAMETER"),
			},
		},
		SkipIdleReaping:       false,
		SkipSessionExpiration: false,
		MaxActiveSessions:     envInt(getenv, "VST_MAX_ACTIVE_SESSIONS", 10),
		MaxSessionsPerIP:      envInt(getenv, "VST_MAX_SESSIONS_PER_IP", 2),
		SessionCreateInterval: envDuration(getenv, "VST_SESSION_CREATE_INTERVAL", 10*time.Minute),
		SessionCreateBurst:    envInt(getenv, "VST_SESSION_CREATE_BURST", 2),
		WarmPoolSize:          envInt(getenv, "VST_WARM_POOL_SIZE", 1),
		WarmMaxAge:            envDuration(getenv, "VST_WARM_MAX_AGE", 7*24*time.Hour),
	}
	cfg.AllowedOrigins = splitList(envDefault(getenv, "VST_ALLOWED_ORIGINS", "*"))
	cfg.TrustedProxies = splitList(envValue(getenv, "VST_TRUSTED_PROXIES"))

	allowedOrigins := strings.Join(cfg.AllowedOrigins, ",")
	trustedProxies := strings.Join(cfg.TrustedProxies, ",")

	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "listen address")
	fs.StringVar(&cfg.WorkerToken, "worker-token", cfg.WorkerToken, "worker tunnel authentication token")
	fs.StringVar(&allowedOrigins, "allowed-origins", allowedOrigins, "comma-separated browser WebSocket origins, or *")
	fs.StringVar(&cfg.Provisioner.Name, "provisioner", cfg.Provisioner.Name, "instance provisioner: none or aws")
	fs.StringVar(&cfg.Provisioner.AWS.Region, "aws-region", cfg.Provisioner.AWS.Region, "AWS region for the EC2 provisioner")
	fs.StringVar(&cfg.Provisioner.AWS.ConfigParameter, "aws-config-parameter", cfg.Provisioner.AWS.ConfigParameter, "SSM parameter containing launch template, subnets, and instance owner")
	fs.BoolVar(&cfg.SkipIdleReaping, "skip-idle-reaping", cfg.SkipIdleReaping, "do not start the idle-worker reaper")
	fs.BoolVar(&cfg.SkipSessionExpiration, "skip-session-expiration", cfg.SkipSessionExpiration, "do not expire sessions")
	fs.IntVar(&cfg.MaxActiveSessions, "max-active-sessions", cfg.MaxActiveSessions, "maximum admitted sessions; 0 disables the global cap")
	fs.IntVar(&cfg.MaxSessionsPerIP, "max-sessions-per-ip", cfg.MaxSessionsPerIP, "maximum active sessions per IP; 0 disables the per-IP cap")
	fs.DurationVar(&cfg.SessionCreateInterval, "session-create-interval", cfg.SessionCreateInterval, "per-IP session creation refill interval; 0 disables rate limiting")
	fs.IntVar(&cfg.SessionCreateBurst, "session-create-burst", cfg.SessionCreateBurst, "per-IP session creation burst; 0 disables rate limiting")
	fs.StringVar(&trustedProxies, "trusted-proxies", trustedProxies, "comma-separated CIDRs trusted for X-Forwarded-For")
	fs.IntVar(&cfg.WarmPoolSize, "warm-pool-size", cfg.WarmPoolSize, "number of hibernated warm instances to keep; 0 disables the warm pool")
	fs.DurationVar(&cfg.WarmMaxAge, "warm-max-age", cfg.WarmMaxAge, "maximum time a warm instance may remain hibernated")
	if err := fs.Parse(args); err != nil {
		return Gateway{}, err
	}

	cfg.AllowedOrigins = splitList(allowedOrigins)
	cfg.TrustedProxies = splitList(trustedProxies)
	cfg.Provisioner.Name = strings.ToLower(strings.TrimSpace(cfg.Provisioner.Name))
	if err := cfg.Validate(); err != nil {
		return Gateway{}, err
	}
	return cfg, nil
}

func (cfg Gateway) Validate() error {
	if cfg.MaxActiveSessions < 0 {
		return errors.New("max active sessions cannot be negative")
	}
	if cfg.MaxSessionsPerIP < 0 {
		return errors.New("max sessions per IP cannot be negative")
	}
	if cfg.SessionCreateInterval < 0 {
		return errors.New("session create interval cannot be negative")
	}
	if cfg.SessionCreateBurst < 0 {
		return errors.New("session create burst cannot be negative")
	}
	if cfg.WarmPoolSize < 0 {
		return errors.New("warm pool size cannot be negative")
	}
	if cfg.WarmMaxAge < 0 {
		return errors.New("warm max age cannot be negative")
	}
	for _, trusted := range cfg.TrustedProxies {
		if _, _, err := net.ParseCIDR(trusted); err != nil {
			return fmt.Errorf("invalid trusted proxy %q: %w", trusted, err)
		}
	}
	switch cfg.Provisioner.Name {
	case "", ProvisionerNone:
	case ProvisionerAWS:
		if cfg.Provisioner.AWS.ConfigParameter == "" {
			return errors.New("aws config parameter is required")
		}
	default:
		return fmt.Errorf("unknown provisioner %q", cfg.Provisioner.Name)
	}
	return nil
}

func LoadWorker(args []string, getenv func(string) string) (Worker, error) {
	cfg := Worker{
		GatewayURL: envDefault(getenv, "VST_WORKER_GATEWAY", "ws://localhost:8080/api/workers/tunnel"),
		EnginePath: envDefault(getenv, "VST_WORKER_ENGINE", "./bin/engine"),
		ID:         envValue(getenv, "VST_WORKER_ID"),
		Version:    envDefault(getenv, "VST_WORKER_VERSION", "dev"),
		Instance:   envValue(getenv, "VST_WORKER_INSTANCE"),
		Zone:       envValue(getenv, "VST_WORKER_ZONE"),
		Catalog:    envValue(getenv, "VST_WORKER_CATALOG"),
		Token:      envValue(getenv, "VST_WORKER_TOKEN"),
	}

	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	fs.StringVar(&cfg.GatewayURL, "gateway", cfg.GatewayURL, "gateway worker tunnel URL")
	fs.StringVar(&cfg.EnginePath, "engine", cfg.EnginePath, "engine binary")
	fs.StringVar(&cfg.ID, "id", cfg.ID, "worker ID")
	fs.StringVar(&cfg.Version, "version", cfg.Version, "worker agent version")
	fs.StringVar(&cfg.Instance, "instance", cfg.Instance, "instance identifier")
	fs.StringVar(&cfg.Zone, "zone", cfg.Zone, "availability zone")
	fs.StringVar(&cfg.Catalog, "catalog", cfg.Catalog, "catalog manifest version")
	fs.StringVar(&cfg.Token, "token", cfg.Token, "gateway worker authentication token")
	if err := fs.Parse(args); err != nil {
		return Worker{}, err
	}

	if cfg.ID == "" {
		hostname, _ := os.Hostname()
		if hostname == "" {
			hostname = "worker"
		}
		cfg.ID = fmt.Sprintf("%s-%d", hostname, os.Getpid())
	}
	if err := cfg.Validate(); err != nil {
		return Worker{}, err
	}
	return cfg, nil
}

func (cfg Worker) Validate() error {
	if cfg.GatewayURL == "" {
		return errors.New("worker gateway URL is required")
	}
	if cfg.EnginePath == "" {
		return errors.New("worker engine path is required")
	}
	if cfg.ID == "" {
		return errors.New("worker ID is required")
	}
	return nil
}

func LoadEngine(args []string, getenv func(string) string) (Engine, error) {
	cfg := Engine{
		ID:          envValue(getenv, "VST_ENGINE_ID"),
		Socket:      envValue(getenv, "VST_ENGINE_SOCK"),
		HostImage:   envDefault(getenv, "VST_DEMO_HOST_IMAGE", "localhost/vst-demo-host:dev"),
		CatalogFile: envValue(getenv, "VST_CATALOG_FILE"),
	}

	fs := flag.NewFlagSet("engine", flag.ContinueOnError)
	fs.StringVar(&cfg.ID, "id", cfg.ID, "session id")
	fs.StringVar(&cfg.Socket, "sock", cfg.Socket, "engine unix socket")
	fs.StringVar(&cfg.HostImage, "host-image", cfg.HostImage, "host image mounted into plugin containers")
	fs.StringVar(&cfg.CatalogFile, "catalog-file", cfg.CatalogFile, "catalog manifest path")
	if err := fs.Parse(args); err != nil {
		return Engine{}, err
	}

	if err := cfg.Validate(); err != nil {
		return Engine{}, err
	}
	return cfg, nil
}

func (cfg Engine) Validate() error {
	if cfg.ID == "" || cfg.Socket == "" {
		return errors.New("engine id and socket are required")
	}
	return nil
}

func envValue(getenv func(string) string, key string) string {
	if getenv == nil {
		return ""
	}
	return strings.TrimSpace(getenv(key))
}

func envDefault(getenv func(string) string, key, fallback string) string {
	if value := envValue(getenv, key); value != "" {
		return value
	}
	return fallback
}

func envFirst(getenv func(string) string, keys ...string) string {
	for _, key := range keys {
		if value := envValue(getenv, key); value != "" {
			return value
		}
	}
	return ""
}

func envInt(getenv func(string) string, key string, fallback int) int {
	value := envValue(getenv, key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envDuration(getenv func(string) string, key string, fallback time.Duration) time.Duration {
	value := envValue(getenv, key)
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envBool(getenv func(string) string, key string) (bool, error) {
	value := envValue(getenv, key)
	if value == "" {
		return false, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s: %w", key, err)
	}
	return parsed, nil
}

func splitList(value string) []string {
	var values []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			values = append(values, item)
		}
	}
	return values
}
