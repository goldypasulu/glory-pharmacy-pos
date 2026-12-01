package config

import (
	"log/slog"
	"strings"
	"testing"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"GLORYPOS_DATABASE_URL": "postgres://x",
		"GLORYPOS_JWT_SECRET":   "rahasia",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.HTTPAddr != ":8080" || cfg.Env != EnvDev || cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("default salah: %+v", cfg)
	}
}

func TestLoadValues(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"GLORYPOS_DATABASE_URL": "postgres://x",
		"GLORYPOS_JWT_SECRET":   strings.Repeat("k", MinJWTSecretLen),
		"GLORYPOS_HTTP_ADDR":    "127.0.0.1:9000",
		"GLORYPOS_ENV":          "PROD",
		"GLORYPOS_LOG_LEVEL":    "debug",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.HTTPAddr != "127.0.0.1:9000" || cfg.Env != EnvProd || cfg.LogLevel != slog.LevelDebug {
		t.Fatalf("nilai salah: %+v", cfg)
	}
}

func TestLoadErrors(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"GLORYPOS_ENV":       "staging",
		"GLORYPOS_LOG_LEVEL": "verbose",
	}))
	if err == nil {
		t.Fatal("harus gagal")
	}
	for _, want := range []string{"GLORYPOS_DATABASE_URL", "GLORYPOS_JWT_SECRET", "GLORYPOS_ENV", "GLORYPOS_LOG_LEVEL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error tidak menyebut %s: %v", want, err)
		}
	}
}

func TestJWTSecretLengthInProd(t *testing.T) {
	short := strings.Repeat("k", MinJWTSecretLen-1)
	env := map[string]string{"GLORYPOS_DATABASE_URL": "postgres://x", "GLORYPOS_JWT_SECRET": short}

	// dev: secret pendek boleh (mesin developer).
	if _, err := Load(envMap(env)); err != nil {
		t.Fatalf("dev dengan secret pendek harus lolos: %v", err)
	}
	// prod: ditolak dengan pesan yang menyebut cara membuat secret.
	env["GLORYPOS_ENV"] = "prod"
	_, err := Load(envMap(env))
	if err == nil || !strings.Contains(err.Error(), "minimal 32 byte") {
		t.Fatalf("prod dengan secret %d byte harus ditolak, err = %v", len(short), err)
	}
	env["GLORYPOS_JWT_SECRET"] = short + "k"
	if _, err := Load(envMap(env)); err != nil {
		t.Fatalf("prod dengan secret 32 byte harus lolos: %v", err)
	}
}

func TestDatabaseURL(t *testing.T) {
	if _, err := DatabaseURL(envMap(nil)); err == nil {
		t.Fatal("URL kosong harus gagal")
	}
	u, err := DatabaseURL(envMap(map[string]string{"GLORYPOS_DATABASE_URL": " postgres://x "}))
	if err != nil || u != "postgres://x" {
		t.Fatalf("DatabaseURL = %q, %v", u, err)
	}
}

func TestLoadMode(t *testing.T) {
	base := map[string]string{"GLORYPOS_DATABASE_URL": "postgres://x", "GLORYPOS_JWT_SECRET": "rahasia"}
	cfg, err := Load(envMap(base))
	if err != nil || cfg.Mode != ModePrimary {
		t.Fatalf("default: %v %v", cfg.Mode, err)
	}
	base["GLORYPOS_MODE"] = "Replica"
	if cfg, err = Load(envMap(base)); err != nil || cfg.Mode != ModeReplica {
		t.Fatalf("replica: %v %v", cfg.Mode, err)
	}
	base["GLORYPOS_MODE"] = "standby"
	if _, err = Load(envMap(base)); err == nil || !strings.Contains(err.Error(), "GLORYPOS_MODE") {
		t.Fatalf("mode salah harus ditolak: %v", err)
	}
}
