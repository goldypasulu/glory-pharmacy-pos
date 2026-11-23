package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"glorypos/server/internal/auth"
	"glorypos/server/internal/testdb"
	"glorypos/shared/api"
)

func TestMain(m *testing.M) {
	auth.BcryptCost = bcrypt.MinCost
	os.Exit(m.Run())
}

type cliResult struct {
	code     int
	out, err string
}

func runCLI(stdin string, args ...string) cliResult {
	var out, errb bytes.Buffer
	code := run(args, stdio{in: strings.NewReader(stdin), out: &out, err: &errb})
	return cliResult{code, out.String(), errb.String()}
}

func (r cliResult) want(t *testing.T, code int, contains string) {
	t.Helper()
	if r.code != code || !strings.Contains(r.out+r.err, contains) {
		t.Fatalf("exit %d (harap %d), output harus memuat %q\nstdout: %s\nstderr: %s", r.code, code, contains, r.out, r.err)
	}
}

// Alur login pertama setelah migrasi iAbu, lewat CLI sungguhan terhadap PostgreSQL.
func TestAdminCommands(t *testing.T) {
	db := testdb.New(t)
	t.Setenv("GLORYPOS_DATABASE_URL", db.URL)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO outlets (id, code, name) VALUES ($1, 'UTM', 'Glory Farma')`, uuid.Must(uuid.NewV7())); err != nil {
		t.Fatal(err)
	}

	runCLI("", "user:create", "--username", "kasir1", "--full-name", "Kasir Satu", "--role", "cashier", "--outlet", "UTM").
		want(t, 0, "user:set-password --username kasir1")
	runCLI("", "user:create", "--username", "KASIR1", "--full-name", "X", "--role", "cashier").want(t, 1, "User sudah ada")
	runCLI("", "user:create", "--username", "k2", "--full-name", "X", "--role", "cashier", "--outlet", "XXX").want(t, 1, `outlet "XXX" tidak ditemukan`)
	runCLI("", "user:create", "--username", "k2", "--full-name", "X", "--role", "dewa").want(t, 1, "role: invalid_value")
	runCLI("", "user:create", "--username", "k2").want(t, 2, "wajib diisi: --full-name, --role")

	runCLI("", "device:create", "--outlet", "UTM", "--code", "k1", "--name", "Kasir depan").want(t, 0, "Stasiun K1")
	runCLI("", "device:create", "--outlet", "UTM", "--code", "K1", "--name", "Lagi").want(t, 1, "sudah dipakai")

	// Tanpa password, login gagal seperti password salah.
	svc := auth.NewService(db.Pool, auth.NewTokens("secret-tes-cli-yang-minimal-32-byte", nil), nil, nil)
	if _, err := svc.Login(ctx, api.LoginRequest{Username: "kasir1", Password: "rahasia-123"}, ""); err == nil {
		t.Fatal("user tanpa password tidak boleh bisa login")
	}

	runCLI("pendek\n", "user:set-password", "--username", "kasir1", "--password-stdin").want(t, 1, "minimal 8")
	runCLI("rahasia-123\n", "user:set-password", "--username", "tidak-ada", "--password-stdin").want(t, 1, "User tidak ditemukan")
	runCLI("", "user:set-password", "--username", "kasir1").want(t, 1, "stdin bukan terminal")
	runCLI("rahasia-123\r\n", "user:set-password", "--username", "kasir1", "--password-stdin").want(t, 0, "Password kasir1 disimpan")

	resp, err := svc.Login(ctx, api.LoginRequest{Username: "kasir1", Password: "rahasia-123"}, "")
	if err != nil {
		t.Fatalf("login setelah set-password: %v", err)
	}
	if resp.User.MustResetPassword || resp.User.Role != api.RoleCashier || len(resp.User.OutletIDs) != 1 {
		t.Fatalf("user salah: %+v", resp.User)
	}

	var audits int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_logs
		WHERE action = 'password_set' AND user_id IS NULL AND entity_id = $1 AND after->>'via' = 'cli'`, resp.User.ID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("audit password_set = %d", audits)
	}
}
