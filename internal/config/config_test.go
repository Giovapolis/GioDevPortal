package config

import (
	"strings"
	"testing"
	"time"
)

// hardened returns a production config that passes every check, so each test can
// break exactly one thing.
func hardened() *Config {
	return &Config{
		Env:               "production",
		JWTSecret:         "wJ7pQ2mZ9xR4tY6bN1vC3sD5fG8hK0lA2eU4iO6",
		SeedAdminPassword: "UnaClaveSegura123!",
		AppBaseURL:        "https://portal.example.com",
		AccessTTL:         15 * time.Minute,
		RefreshTTL:        7 * 24 * time.Hour,
	}
}

func TestValidateAcceptsHardenedProductionConfig(t *testing.T) {
	if err := hardened().validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateAllowsDevDefaults(t *testing.T) {
	c := hardened()
	c.Env = "development"
	c.JWTSecret = defaultJWTSecret
	c.SeedAdminPassword = defaultAdminPass
	c.AppBaseURL = "http://localhost:8080"
	if err := c.validate(); err != nil {
		t.Fatalf("development defaults must be accepted, got: %v", err)
	}
}

func TestValidateRejectsShippedSecretInProduction(t *testing.T) {
	for name, secret := range map[string]string{
		"dev default": defaultJWTSecret,
		"env example": exampleJWTSecret,
		"low entropy": strings.Repeat("a", 40),
		"too short":   "s3cr3t-but-short",
	} {
		c := hardened()
		c.JWTSecret = secret
		if err := c.validate(); err == nil {
			t.Fatalf("%s secret must be rejected in production", name)
		}
	}
}

func TestValidateRejectsDefaultAdminPasswordInProduction(t *testing.T) {
	c := hardened()
	c.SeedAdminPassword = defaultAdminPass
	if err := c.validate(); err == nil {
		t.Fatal("default admin password must be rejected in production")
	}
}

func TestValidateRejectsShortAdminPasswordInProduction(t *testing.T) {
	c := hardened()
	c.SeedAdminPassword = "corta1!"
	if err := c.validate(); err == nil {
		t.Fatal("short admin password must be rejected in production")
	}
}

func TestValidateRejectsPlainHTTPBaseURLInProduction(t *testing.T) {
	c := hardened()
	c.AppBaseURL = "http://portal.example.com"
	if err := c.validate(); err == nil {
		t.Fatal("http APP_BASE_URL must be rejected in production")
	}
}

func TestValidateRejectsShortJWTSecretEverywhere(t *testing.T) {
	c := hardened()
	c.Env = "development"
	c.JWTSecret = "short"
	if err := c.validate(); err == nil {
		t.Fatal("JWT secret under the minimum length must be rejected")
	}
}

func TestValidateRejectsAccessTTLNotShorterThanRefresh(t *testing.T) {
	c := hardened()
	c.AccessTTL = c.RefreshTTL
	if err := c.validate(); err == nil {
		t.Fatal("access TTL must be shorter than refresh TTL")
	}
}
