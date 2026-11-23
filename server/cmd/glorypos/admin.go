package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/term"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/config"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// newFlags membuat FlagSet perintah admin. Pemakaian dicetak ke stderr.
func newFlags(name, synopsis string, std stdio) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(std.err)
	fs.Usage = func() {
		fmt.Fprintf(std.err, "Pemakaian: glorypos %s %s\n\n", name, synopsis)
		fs.PrintDefaults()
	}
	return fs
}

// parseFlags: 0 = lanjut, selain itu exit code (help = 0 tapi berhenti).
func parseFlags(fs *flag.FlagSet, args []string) (exit int, stop bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, true
		}
		return 2, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "argumen tidak dikenal: %q\n", fs.Args())
		fs.Usage()
		return 2, true
	}
	return 0, false
}

func requireFlags(fs *flag.FlagSet, names ...string) bool {
	var missing []string
	for _, n := range names {
		if strings.TrimSpace(fs.Lookup(n).Value.String()) == "" {
			missing = append(missing, "--"+n)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(fs.Output(), "wajib diisi: %s\n", strings.Join(missing, ", "))
		fs.Usage()
		return false
	}
	return true
}

// withDB membuka pool dari GLORYPOS_DATABASE_URL lalu menjalankan fn.
func withDB(std stdio, fn func(ctx context.Context, pool *pgxpool.Pool) error) int {
	url, err := config.DatabaseURL(os.Getenv)
	if err != nil {
		fmt.Fprintln(std.err, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := store.NewPool(ctx, url)
	if err != nil {
		fmt.Fprintln(std.err, err)
		return 1
	}
	defer pool.Close()
	if err := fn(ctx, pool); err != nil {
		printError(std.err, err)
		return 1
	}
	return 0
}

// printError mencetak error aplikasi dengan detail field-nya; error lain apa adanya.
func printError(w io.Writer, err error) {
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		fmt.Fprintf(w, "gagal: %v\n", err)
		return
	}
	fmt.Fprintf(w, "gagal: %s\n", ae.Message)
	for _, d := range ae.Details {
		line := "  - " + d.Issue
		if d.Field != "" {
			line = "  - " + d.Field + ": " + d.Issue
		}
		if d.Expected != "" {
			line += " (harap " + d.Expected + ")"
		}
		fmt.Fprintln(w, line)
	}
}

func userSetPassword(args []string, std stdio) int {
	fs := newFlags("user:set-password", "--username <u> [--password-stdin]", std)
	username := fs.String("username", "", "username yang diberi password")
	fromStdin := fs.Bool("password-stdin", false, "baca password dari stdin (untuk script), bukan dari prompt")
	if code, stop := parseFlags(fs, args); stop {
		return code
	}
	if !requireFlags(fs, "username") {
		return 2
	}
	pw, err := readPassword(std, *fromStdin)
	if err != nil {
		fmt.Fprintln(std.err, err)
		return 1
	}
	code := withDB(std, func(ctx context.Context, pool *pgxpool.Pool) error {
		return auth.NewService(pool, nil, nil, nil).SetPasswordByUsername(ctx, *username, pw)
	})
	if code == 0 {
		fmt.Fprintf(std.out, "Password %s disimpan. Sesi lama dicabut; silakan login.\n", *username)
	}
	return code
}

// readPassword membaca password dari stdin (--password-stdin) atau dari prompt
// tanpa echo yang diminta dua kali.
func readPassword(std stdio, fromStdin bool) (string, error) {
	if fromStdin {
		line, err := bufio.NewReader(io.LimitReader(std.in, 4096)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("baca password dari stdin: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	f, ok := std.in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return "", errors.New("stdin bukan terminal; pakai --password-stdin untuk membaca password dari pipe")
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(std.err, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(std.err)
		if err != nil {
			return "", fmt.Errorf("baca password: %w", err)
		}
		return string(b), nil
	}
	pw, err := ask("Password baru: ")
	if err != nil {
		return "", err
	}
	again, err := ask("Ulangi password: ")
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", errors.New("password tidak sama")
	}
	return pw, nil
}

func userCreate(args []string, std stdio) int {
	fs := newFlags("user:create", "--username <u> --full-name <nama> --role <peran> [--outlet <KODE,...>]", std)
	username := fs.String("username", "", "username login")
	fullName := fs.String("full-name", "", "nama lengkap")
	role := fs.String("role", "", strings.Join(api.Roles, " | "))
	outlets := fs.String("outlet", "", "kode outlet, pisahkan dengan koma (mis. UTM)")
	if code, stop := parseFlags(fs, args); stop {
		return code
	}
	if !requireFlags(fs, "username", "full-name", "role") {
		return 2
	}
	var u api.User
	code := withDB(std, func(ctx context.Context, pool *pgxpool.Pool) error {
		ids, err := outletIDs(ctx, store.New(pool), *outlets)
		if err != nil {
			return err
		}
		u, err = auth.NewService(pool, nil, nil, nil).CreateUser(ctx, nil, api.UserCreateRequest{
			Username: *username, FullName: *fullName, Role: *role, OutletIDs: ids,
		})
		return err
	})
	if code == 0 {
		fmt.Fprintf(std.out, "User %s dibuat (id %s).\nBelum punya password: jalankan glorypos user:set-password --username %s\n",
			u.Username, u.ID, u.Username)
	}
	return code
}

func outletIDs(ctx context.Context, q *store.Queries, codes string) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	for c := range strings.SplitSeq(codes, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		o, err := q.GetOutletByCode(ctx, c)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("outlet %q tidak ditemukan", c)
		}
		if err != nil {
			return nil, fmt.Errorf("cari outlet %q: %w", c, err)
		}
		ids = append(ids, o.ID)
	}
	return ids, nil
}

func deviceCreate(args []string, std stdio) int {
	fs := newFlags("device:create", "--outlet <KODE> --code <K1> --name <nama>", std)
	outlet := fs.String("outlet", "", "kode outlet (mis. UTM)")
	code := fs.String("code", "", "kode stasiun di nomor nota (mis. K1)")
	name := fs.String("name", "", "nama stasiun (mis. Kasir depan)")
	if c, stop := parseFlags(fs, args); stop {
		return c
	}
	if !requireFlags(fs, "outlet", "code", "name") {
		return 2
	}
	var d store.InsertDeviceRow
	exit := withDB(std, func(ctx context.Context, pool *pgxpool.Pool) error {
		q := store.New(pool)
		ids, err := outletIDs(ctx, q, *outlet)
		if err != nil {
			return err
		}
		if len(ids) != 1 {
			return errors.New("--outlet harus tepat satu kode")
		}
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("uuid: %w", err)
		}
		d, err = q.InsertDevice(ctx, store.InsertDeviceParams{
			ID: id, OutletID: ids[0], Code: strings.ToUpper(strings.TrimSpace(*code)), Name: strings.TrimSpace(*name),
		})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return fmt.Errorf("kode stasiun %q sudah dipakai di outlet %s", *code, *outlet)
		}
		if err != nil {
			return fmt.Errorf("simpan stasiun: %w", err)
		}
		return nil
	})
	if exit == 0 {
		fmt.Fprintf(std.out, "Stasiun %s (%s) dibuat (id %s).\n", d.Code, d.Name, d.ID)
	}
	return exit
}
