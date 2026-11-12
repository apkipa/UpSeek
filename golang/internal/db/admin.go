package db

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"

	"golang.org/x/crypto/bcrypt"
)

// BootstrapAdmin creates the initial ADMIN when the user table is empty. When
// password is empty (the built-in production default), a random 16-character
// token is generated and logged once so deployments never ship a known default
// credential (DESIGN_v2 §2.4).
func (db *DB) BootstrapAdmin(ctx context.Context, username, password string) error {
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys_user").Scan(&n); err != nil {
		return fmt.Errorf("BootstrapAdmin: %w", err)
	}
	if n > 0 {
		return nil
	}

	generated := false
	if password == "" {
		var raw [12]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return fmt.Errorf("BootstrapAdmin random password: %w", err)
		}
		password = base64.RawURLEncoding.EncodeToString(raw[:])
		generated = true
	} else if len(password) < 8 {
		return fmt.Errorf("BootstrapAdmin: password must be at least 8 characters")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("BootstrapAdmin: %w", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO sys_user (username, password_hash, role, status) VALUES (?, ?, 'ADMIN', 'ACTIVE')",
		username, string(hash)); err != nil {
		return fmt.Errorf("bootstrap admin: %w", err)
	}
	if generated {
		slog.Warn("initial admin account created with generated password; sign in and change it immediately",
			"username", username,
			"password", password,
		)
	} else {
		slog.Info("initial admin account created", "username", username)
	}
	return nil
}
