package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Secrets shipped in the repository or in .env.example. They are fine for local
// development, but must never be accepted in production.
const (
	defaultJWTSecret = "dev-only-secret-change-me-please-32chars"
	exampleJWTSecret = "change-me-please-use-at-least-32-characters"
	defaultAdminPass = "Admin123!"

	minJWTSecretLen = 16
	minProdSecret   = 32
	minProdAdminPwd = 12
)

type Config struct {
	Env        string
	ServerAddr string
	DBPath     string
	DataDir    string

	JWTSecret  string
	AccessTTL  time.Duration
	RefreshTTL time.Duration

	GeminiAPIKey string
	GeminiModel  string

	WhatsAppPhoneID          string
	WhatsAppToken            string
	WhatsAppTicketTemplate   string
	WhatsAppResourceTemplate string
	WhatsAppPaymentTemplate  string
	WhatsAppSRSTemplate      string
	AdminWhatsAppNumber      string
	WhatsAppGraphVersion     string

	R2AccountID string
	R2AccessKey string
	R2SecretKey string
	R2Bucket    string

	ResendAPIKey string
	EmailFrom    string
	AppBaseURL   string

	SeedAdminEmail    string
	SeedAdminPassword string
	SeedAdminName     string
	SeedDemo          bool

	// TrustProxy enables reading the client IP from X-Forwarded-For / X-Real-IP.
	// It must stay false unless the app runs behind a proxy that overwrites those
	// headers; otherwise any client can spoof its IP and bypass rate limiting.
	TrustProxy bool
}

func Load() (*Config, error) {
	_ = godotenv.Load()

	c := &Config{
		Env:                      env("ENV", "development"),
		ServerAddr:               env("SERVER_ADDR", ":8080"),
		DBPath:                   env("DB_PATH", "./data/app.db"),
		DataDir:                  env("DATA_DIR", "./data"),
		JWTSecret:                env("JWT_SECRET", defaultJWTSecret),
		AccessTTL:                envDuration("JWT_ACCESS_TTL", 15*time.Minute),
		RefreshTTL:               envDuration("JWT_REFRESH_TTL", 7*24*time.Hour),
		GeminiAPIKey:             env("GEMINI_API_KEY", ""),
		GeminiModel:              env("GEMINI_MODEL", "gemini-2.0-flash"),
		WhatsAppPhoneID:          env("WHATSAPP_PHONE_NUMBER_ID", ""),
		WhatsAppToken:            env("WHATSAPP_ACCESS_TOKEN", ""),
		WhatsAppTicketTemplate:   env("WHATSAPP_TEMPLATE_TICKET_ALERT", "ticket_alert"),
		WhatsAppResourceTemplate: env("WHATSAPP_TEMPLATE_RESOURCE_ALERT", "resource_alert"),
		WhatsAppPaymentTemplate:  env("WHATSAPP_TEMPLATE_PAYMENT_ALERT", "payment_alert"),
		WhatsAppSRSTemplate:      env("WHATSAPP_TEMPLATE_SRS_ALERT", "srs_request_alert"),
		AdminWhatsAppNumber:      env("ADMIN_WHATSAPP_NUMBER", ""),
		WhatsAppGraphVersion:     env("WHATSAPP_GRAPH_VERSION", "v23.0"),
		R2AccountID:              env("R2_ACCOUNT_ID", ""),
		R2AccessKey:              env("R2_ACCESS_KEY_ID", ""),
		R2SecretKey:              env("R2_SECRET_ACCESS_KEY", ""),
		R2Bucket:                 env("R2_BUCKET", "giodevportal-files"),
		ResendAPIKey:             env("RESEND_API_KEY", ""),
		EmailFrom:                env("EMAIL_FROM", "GioDevPortal <noreply@localhost>"),
		AppBaseURL:               env("APP_BASE_URL", "http://localhost:8080"),
		SeedAdminEmail:           env("SEED_ADMIN_EMAIL", "admin@giodevportal.local"),
		SeedAdminPassword:        env("SEED_ADMIN_PASSWORD", defaultAdminPass),
		SeedAdminName:            env("SEED_ADMIN_NAME", "Administrador"),
		SeedDemo:                 envBool("SEED_DEMO", true),
		TrustProxy:               envBool("TRUST_PROXY", false),
	}

	if _, ok := os.LookupEnv("SEED_DEMO"); !ok {
		c.SeedDemo = !c.IsProduction()
	}
	// Demo data is never allowed in production, even when SEED_DEMO=true
	// (which is what .env.example ships).
	if c.IsProduction() {
		c.SeedDemo = false
	}

	if err := c.validate(); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	return c, nil
}

// IsProduction reports whether the app runs with production hardening.
func (c *Config) IsProduction() bool {
	return c.Env == "production"
}

func (c *Config) validate() error {
	if len(c.JWTSecret) < minJWTSecretLen {
		return fmt.Errorf("JWT_SECRET must be at least %d characters", minJWTSecretLen)
	}
	if c.AccessTTL >= c.RefreshTTL {
		return fmt.Errorf("JWT_ACCESS_TTL (%s) must be shorter than JWT_REFRESH_TTL (%s)", c.AccessTTL, c.RefreshTTL)
	}
	if !c.IsProduction() {
		return nil
	}

	// Production must never run on a secret that ships with the repo.
	if isWeakSecret(c.JWTSecret, defaultJWTSecret, exampleJWTSecret) || len(c.JWTSecret) < minProdSecret {
		return fmt.Errorf("insecure JWT_SECRET for production: use a random value of at least %d characters (e.g. openssl rand -base64 48)", minProdSecret)
	}
	if c.SeedAdminPassword == defaultAdminPass || len(c.SeedAdminPassword) < minProdAdminPwd {
		return fmt.Errorf("insecure SEED_ADMIN_PASSWORD for production: use at least %d characters and not the default value", minProdAdminPwd)
	}
	if !strings.HasPrefix(c.AppBaseURL, "https://") {
		return fmt.Errorf("APP_BASE_URL must be an https URL in production, got %q", c.AppBaseURL)
	}
	return nil
}

// isWeakSecret reports whether s is empty, one of the known shipped values, or
// has so little distinct entropy that it is trivially guessable.
func isWeakSecret(s string, known ...string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	for _, k := range known {
		if s == k {
			return true
		}
	}
	distinct := map[rune]struct{}{}
	for _, r := range s {
		distinct[r] = struct{}{}
	}
	return len(distinct) < 8
}

func (c *Config) R2Enabled() bool {
	return c.R2AccountID != "" && c.R2AccessKey != "" && c.R2SecretKey != "" && c.R2Bucket != ""
}

func (c *Config) WhatsAppEnabled() bool {
	return c.WhatsAppPhoneID != "" && c.WhatsAppToken != "" && c.AdminWhatsAppNumber != ""
}

func (c *Config) GeminiEnabled() bool {
	return strings.TrimSpace(c.GeminiAPIKey) != ""
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return fallback
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(secs) * time.Second
	}
	return fallback
}
